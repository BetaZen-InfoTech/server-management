package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Disk Cleanup — the operator-driven sweep that softDeleteDir's comment
// promises ("a future cleanup job ... can sweep stale .deleted-* dirs").
//
// Rules this file keeps:
//   - NOTHING is deleted automatically. Scan only reports; Clean / DeleteLargeFile
//     run when the owner clicks, and re-scan server-side first — a path sent by
//     the client is never trusted, only matched against a fresh scan.
//   - Anything inside a tenant's home is removed WITH THAT TENANT'S uid/gid
//     (setpriv), never as root: a tenant controls those directories and could
//     swap one for a symlink between scan and delete. With dropped privileges
//     the kernel confines the damage to files the tenant could have deleted
//     anyway. The uid comes from the home directory's OWNER, not its name, and
//     must be a tenant uid — a directory called /home/root or /home/mongodb
//     never turns into a privileged delete.
//   - Root-side deletes are confined: rotated logs go through os.Root on
//     /var/log (a swapped-in symlink cannot lead outside it) and only ever
//     unlink a regular file; a directory is only removed recursively in the
//     root-only admin trash; a large file is a plain unlink of a direct child
//     of a sticky/root-owned directory.
//   - A DR bundle only counts as a backup once its .sha256 sidecar exists. The
//     backup script writes that last, so a bundle without it is a run that died
//     (or is still writing) — it is never "the newest backup we keep".

const (
	cleanupAptCache    = "apt_cache"
	cleanupRotatedLogs = "rotated_logs"
	cleanupJournal     = "journal"
	cleanupFileTrash   = "file_trash"
	cleanupSoftDeleted = "soft_deleted_dirs"
	cleanupTempDirs    = "deploy_temp_dirs"
	cleanupNoGit       = "no_git_dirs"
	cleanupDRIncompl   = "dr_incomplete"
	cleanupDROld       = "dr_old"

	// fileTrashRetention mirrors the 15-day trash window used for soft-deleted
	// users: a File Manager trash item older than this is offered for purge.
	fileTrashRetention = 15 * 24 * time.Hour
	// softDeletedGrace keeps a just-removed project recoverable for a week.
	softDeletedGrace = 7 * 24 * time.Hour
	// tempDirMinAge: a <dir>.src / <dir>.reclone clone target is transient (the
	// clone has a 5-minute timeout inside a 15-minute deploy). Anything younger
	// than this might be a clone running right now and is never offered.
	tempDirMinAge = 24 * time.Hour
	// noGitGrace: <dir>.no-git-<ts> holds the user's own files, kept so they
	// can be recovered by hand — give them a month before offering it.
	noGitGrace = 30 * 24 * time.Hour
	// drIncompleteGrace: a bundle in work/ younger than this may be a backup
	// that is running right now — never offer it.
	drIncompleteGrace = 6 * time.Hour
	// rotatedLogMinAge keeps yesterday's rotation: a "-YYYYMMDD" file may still
	// be the one an app writes today, and ".1" is the previous day's evidence.
	rotatedLogMinAge = 24 * time.Hour
	// journalKeepBytes is what `journalctl --vacuum-size` leaves behind.
	journalKeepBytes = 200 << 20
	// largeFileMinBytes / largeFileMinAge define a "stray large file": big, and
	// untouched long enough that it is not an upload or backup in progress.
	largeFileMinBytes = 500 << 20
	largeFileMinAge   = time.Hour

	cleanupMaxItems = 25
	usageCacheTTL   = 10 * time.Minute
	// maxDirEntries bounds how much of ONE directory a scan reads, so a tenant
	// cannot balloon the panel's memory by filling /tmp or ~ with entries.
	maxDirEntries = 200_000
	// cleanTimeout stays under the UI's 10-minute request timeout so the page
	// always gets the real result; a longer job is finished by running it again.
	cleanTimeout = 9 * time.Minute
)

// ErrCleanupBusy is returned when a cleanup is already in flight.
var ErrCleanupBusy = errors.New("another cleanup is already running")

// CleanupItem is one deletable thing shown to the operator.
type CleanupItem struct {
	Path       string    `json:"path"`
	Bytes      int64     `json:"bytes"`
	ModifiedAt time.Time `json:"modified_at"`
}

// CleanupCategory groups candidates the operator can clean with one checkbox.
type CleanupCategory struct {
	Key             string        `json:"key"`
	Label           string        `json:"label"`
	Description     string        `json:"description"`
	Risk            string        `json:"risk"` // "safe" | "caution"
	DefaultSelected bool          `json:"default_selected"`
	Bytes           int64         `json:"bytes"`
	Count           int           `json:"count"`
	Items           []CleanupItem `json:"items"`
	Note            string        `json:"note,omitempty"`
}

type CleanupDiskInfo struct {
	Total       uint64  `json:"total"`
	Used        uint64  `json:"used"`
	Free        uint64  `json:"free"`
	UsedPercent float64 `json:"used_percent"`
}

type DiskCleanupReport struct {
	Disk       CleanupDiskInfo   `json:"disk"`
	Categories []CleanupCategory `json:"categories"`
	LargeFiles []CleanupItem     `json:"large_files"`
	ScannedAt  time.Time         `json:"scanned_at"`
	// Partial is true when the scan ran out of time: sizes are a lower bound.
	Partial bool `json:"partial"`
}

type CleanupResult struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	FreedBytes int64  `json:"freed_bytes"`
	Removed    int    `json:"removed"`
	Error      string `json:"error,omitempty"`
}

type CleanupRun struct {
	Results    []CleanupResult `json:"results"`
	FreedBytes int64           `json:"freed_bytes"`
	Disk       CleanupDiskInfo `json:"disk"`
}

type DiskUsageEntry struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
}

type DiskUsageReport struct {
	Entries    []DiskUsageEntry `json:"entries"`
	ComputedAt time.Time        `json:"computed_at"`
	Partial    bool             `json:"partial"`
}

// tenantHome is an account home the cleanup may act in, with the uid/gid its
// deletes are performed as.
type tenantHome struct {
	name     string
	uid, gid uint32
}

// cleanupCandidate is a scan hit.
type cleanupCandidate struct {
	path  string
	bytes int64
	mod   time.Time
	isDir bool // what the SCAN saw; the delete refuses anything else
	// tenant is set for paths inside an account home: removed with that
	// account's privileges. owner mirrors tenant.name ("" = root-owned).
	tenant *tenantHome
	owner  string
	// root, when set, confines a root-side delete to that directory (os.Root).
	root  string
	extra []string // sidecar files removed together with path
	name  string   // DR bundle name (DR categories only)
}

type largeRoot struct {
	dir      string
	maxDepth int // 1 = direct children only
}

// cleanupPaths is every filesystem location the service touches, so tests can
// point the whole thing at a temp dir.
type cleanupPaths struct {
	aptArchives string
	logDir      string
	journalDir  string
	adminTrash  string
	homeDir     string
	largeRoots  []largeRoot
	usageDirs   []string
}

// liveDirsFunc returns every directory a live app / project / service row
// points at. The temp-dir and no-git categories fail CLOSED without it.
type liveDirsFunc func(ctx context.Context) ([]string, error)

func defaultCleanupPaths() cleanupPaths {
	return cleanupPaths{
		aptArchives: "/var/cache/apt/archives",
		logDir:      "/var/log",
		journalDir:  "/var/log/journal",
		adminTrash:  "/var/lib/serverpanel/trash/.admin",
		homeDir:     "/home",
		// Depth 1 for /home, /tmp and /var/tmp on purpose: a direct child of a
		// root-owned or sticky directory can be unlinked safely as root, a path
		// through a tenant-writable subdirectory cannot.
		largeRoots: []largeRoot{{"/home", 1}, {"/root", 2}, {"/tmp", 1}, {"/var/tmp", 1}},
		usageDirs: []string{
			"/var/backups", "/var/lib/mongodb", "/var/lib/mysql", "/var/lib/serverpanel",
			"/var/log", "/var/vmail", "/var/www", "/var/cache", "/opt", "/root", "/usr", "/tmp",
		},
	}
}

type DiskCleanupService struct {
	backup *BackupService
	paths  cleanupPaths
	now    func() time.Time
	// liveDirs lists directories in use by app/project/service rows (nil =
	// unknown, so the deploy-leftover categories offer nothing).
	liveDirs liveDirsFunc

	// removeAsUser deletes a candidate inside a tenant home with the tenant's
	// own privileges. Swappable so the scan/clean flow is testable off-box.
	removeAsUser func(ctx context.Context, c cleanupCandidate) error

	mu sync.Mutex // one destructive run at a time

	usageRun   sync.Mutex // one `du` at a time (held for the whole run)
	usageMu    sync.Mutex // guards the two fields below (never held across du)
	usageCache *DiskUsageReport
	usageGen   int
}

func NewDiskCleanupService(backup *BackupService, db *mongo.Database) *DiskCleanupService {
	return &DiskCleanupService{
		backup:       backup,
		liveDirs:     mongoLiveDirs(db),
		paths:        defaultCleanupPaths(),
		now:          time.Now,
		removeAsUser: removeAsTenant,
	}
}

// ---------------------------------------------------------------- scanning

func (s *DiskCleanupService) diskInfo() CleanupDiskInfo {
	total, free, used := readDiskUsage("/")
	d := CleanupDiskInfo{Total: total, Used: used, Free: free}
	if total > 0 {
		d.UsedPercent = float64(used) * 100 / float64(total)
	}
	return d
}

// Scan reports what could be cleaned. It never modifies anything.
func (s *DiskCleanupService) Scan(ctx context.Context) (*DiskCleanupReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	rep := &DiskCleanupReport{Disk: s.diskInfo(), ScannedAt: s.now()}
	for _, key := range cleanupOrder {
		cands, _ := s.candidates(ctx, key)
		rep.Categories = append(rep.Categories, s.describe(key, cands))
	}
	rep.LargeFiles = toItems(scanLargeFiles(ctx, s.paths.largeRoots, largeFileMinBytes, largeFileMinAge, s.now()), 100)
	rep.Partial = ctx.Err() != nil
	return rep, nil
}

var cleanupOrder = []string{
	cleanupSoftDeleted, cleanupTempDirs, cleanupNoGit, cleanupFileTrash, cleanupRotatedLogs, cleanupAptCache,
	cleanupDRIncompl, cleanupDROld, cleanupJournal,
}

func validCleanupKey(key string) bool {
	for _, k := range cleanupOrder {
		if k == key {
			return true
		}
	}
	return false
}

// candidates runs the fresh scan for one category.
func (s *DiskCleanupService) candidates(ctx context.Context, key string) ([]cleanupCandidate, error) {
	now := s.now()
	switch key {
	case cleanupAptCache:
		return scanAptCache(s.paths.aptArchives), nil
	case cleanupRotatedLogs:
		return scanRotatedLogs(ctx, s.paths.logDir, s.paths.journalDir, now), nil
	case cleanupJournal:
		size := dirSize(ctx, s.paths.journalDir)
		if size <= journalKeepBytes {
			return nil, nil
		}
		return []cleanupCandidate{{path: s.paths.journalDir, bytes: size - journalKeepBytes, mod: now, isDir: true}}, nil
	case cleanupFileTrash:
		cutoff := now.Add(-fileTrashRetention)
		out := scanTrashDir(ctx, s.paths.adminTrash, nil, cutoff)
		for _, t := range tenantHomes(s.paths.homeDir) {
			t := t
			out = append(out, scanTrashDir(ctx, filepath.Join(s.paths.homeDir, t.name, ".Trash"), &t, cutoff)...)
		}
		return out, nil
	case cleanupSoftDeleted:
		return scanSoftDeleted(ctx, s.paths.homeDir, now.Add(-softDeletedGrace)), nil
	case cleanupTempDirs, cleanupNoGit:
		live, err := s.liveDirSet(ctx)
		if err != nil {
			return nil, err
		}
		if key == cleanupTempDirs {
			return scanTempDirs(ctx, s.paths.homeDir, now.Add(-tempDirMinAge), live), nil
		}
		return scanNoGit(ctx, s.paths.homeDir, now.Add(-noGitGrace), live), nil
	case cleanupDRIncompl, cleanupDROld:
		if s.backup == nil {
			return nil, nil
		}
		all, err := s.backup.ListDRBackups()
		if err != nil {
			return nil, err
		}
		return pickDRCandidates(all, key, now), nil
	}
	return nil, fmt.Errorf("unknown cleanup category %q", key)
}

// pickDRCandidates selects DR bundles for a category. all is expected
// newest-first, as ListDRBackups returns it.
//
//   - dr_old: every VERIFIED bundle (checksum sidecar present) except the
//     newest verified one. The last real recovery point is never offered.
//   - dr_incomplete: work/ leftovers old enough not to be a running backup.
//
// A bundle sitting in the backup dir WITHOUT its checksum is neither: the
// backup script writes the sidecar last, so it is a run that died mid-encrypt
// (often the NEWEST file by mtime — exactly the one a naive "keep the newest"
// would keep while deleting every good backup) or one still being written.
// It could also be a bundle an operator copied in by hand for a restore, so it
// is left for an explicit decision on the Backups page, which flags it.
func pickDRCandidates(all []DRBackup, key string, now time.Time) []cleanupCandidate {
	var out []cleanupCandidate
	keptNewest := false
	for _, b := range all {
		c := cleanupCandidate{path: b.Name, name: b.Name, bytes: b.Size, mod: b.ModifiedAt}
		if b.Incomplete {
			if key == cleanupDRIncompl && now.Sub(b.ModifiedAt) > drIncompleteGrace {
				out = append(out, c)
			}
			continue
		}
		if !b.HasChecksum {
			continue
		}
		if !keptNewest {
			keptNewest = true
			continue
		}
		if key == cleanupDROld {
			out = append(out, c)
		}
	}
	return out
}

func (s *DiskCleanupService) describe(key string, cands []cleanupCandidate) CleanupCategory {
	cat := CleanupCategory{Key: key, Risk: "safe", DefaultSelected: true, Items: []CleanupItem{}}
	switch key {
	case cleanupAptCache:
		cat.Label = "Package download cache"
		cat.Description = "Downloaded .deb installers apt keeps after installing. Re-downloaded automatically if ever needed."
	case cleanupRotatedLogs:
		cat.Label = "Old rotated logs"
		cat.Description = "Rotated and compressed log files under /var/log older than a day (e.g. syslog.2.gz). The live log files are not touched."
		cat.Note = "Login and audit history (auth.log, wtmp, btmp, audit, sudo, fail2ban) is always kept."
	case cleanupJournal:
		cat.Label = "System journal"
		cat.Description = "systemd journal, including the service logs the panel shows for deployed apps."
		cat.Note = "Keeps the newest 200 MB. Older app/service log history is lost."
		cat.Risk, cat.DefaultSelected = "caution", false
	case cleanupFileTrash:
		cat.Label = "File Manager trash (older than 15 days)"
		cat.Description = "Items deleted through the File Manager more than 15 days ago, in the admin trash and every account's trash."
	case cleanupSoftDeleted:
		cat.Label = "Removed / failed deployments (older than 7 days)"
		cat.Description = "Project folders the panel renamed to *.deleted-<time> or *.failed-<time> when a project or service was removed or a deploy failed."
		cat.Note = "The code of a removed project cannot be recovered from the server afterwards."
	case cleanupTempDirs:
		cat.Label = "Leftover deploy clone folders (older than 1 day)"
		cat.Description = "Temporary <folder>.src and <folder>.reclone checkouts a deploy or re-clone leaves behind when it is interrupted. Only checkouts that sit next to an app, project or service the panel manages."
		cat.Note = "These are throwaway git checkouts; the real code is in the project folder itself."
	case cleanupNoGit:
		cat.Label = "Replaced project folders kept for recovery (older than 30 days)"
		cat.Description = "When a project's git data was missing or corrupt the panel re-cloned it and kept the previous folder as <folder>.no-git-<time>. It may hold files uploaded by hand (uploads, .env, local edits) that are NOT in git."
		cat.Note = "Check each folder for files you still need before cleaning: whatever is not in the repository cannot be recovered afterwards."
		cat.Risk, cat.DefaultSelected = "caution", false
	case cleanupDRIncompl:
		cat.Label = "Incomplete server backups"
		cat.Description = "Raw bundles left in the backup work folder by a backup run that failed. Not restorable."
	case cleanupDROld:
		cat.Label = "Older server backups"
		cat.Description = "Whole-server disaster-recovery bundles on this disk, except the newest verified one."
		cat.Note = "Only bundles with a checksum count as backups; the newest of those is always kept. A bundle without a checksum is never touched here — review it on the Backups page."
		cat.Risk, cat.DefaultSelected = "caution", false
	}
	for _, c := range cands {
		cat.Bytes += c.bytes
	}
	cat.Count = len(cands)
	cat.Items = toItems(cands, cleanupMaxItems)
	return cat
}

// toItems returns the largest max candidates as API items (never nil).
func toItems(cands []cleanupCandidate, max int) []CleanupItem {
	sorted := append([]cleanupCandidate(nil), cands...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].bytes > sorted[j].bytes })
	if len(sorted) > max {
		sorted = sorted[:max]
	}
	out := make([]CleanupItem, 0, len(sorted))
	for _, c := range sorted {
		out = append(out, CleanupItem{Path: c.path, Bytes: c.bytes, ModifiedAt: c.mod})
	}
	return out
}

// forEachDirEntry reads dir in batches (bounded memory, ctx-aware) and calls
// fn per entry. Entry types come from the directory itself (lstat semantics).
func forEachDirEntry(ctx context.Context, dir string, fn func(fs.DirEntry)) {
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	for seen := 0; seen < maxDirEntries; {
		if ctx.Err() != nil {
			return
		}
		batch, err := f.ReadDir(1024)
		for _, e := range batch {
			fn(e)
		}
		seen += len(batch)
		if err != nil || len(batch) == 0 {
			return
		}
	}
}

func scanAptCache(dir string) []cleanupCandidate {
	var out []cleanupCandidate
	add := func(d string, debOnly bool) {
		entries, err := os.ReadDir(d)
		if err != nil {
			return
		}
		for _, e := range entries {
			if debOnly && !strings.HasSuffix(e.Name(), ".deb") {
				continue
			}
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			out = append(out, cleanupCandidate{path: filepath.Join(d, e.Name()), bytes: info.Size(), mod: info.ModTime()})
		}
	}
	add(dir, true)
	add(filepath.Join(dir, "partial"), false)
	return out
}

var (
	rotatedCompressedRe = regexp.MustCompile(`\.(gz|xz|bz2|zst|old)$`)
	rotatedNumberedRe   = regexp.MustCompile(`\.[0-9]{1,3}$`)
	rotatedDateExtRe    = regexp.MustCompile(`-[0-9]{8}$`)
	// mongod's own rotation: mongod.log.2026-11-17T02-22-42
	rotatedMongoRe = regexp.MustCompile(`\.log\.[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9-]+$`)
)

// isRotatedLogName reports whether a /var/log file name is a ROTATED copy
// (never the live file a daemon is still writing).
func isRotatedLogName(name string) bool {
	return rotatedCompressedRe.MatchString(name) ||
		rotatedNumberedRe.MatchString(name) ||
		rotatedDateExtRe.MatchString(name) ||
		rotatedMongoRe.MatchString(name)
}

// protectedLogPrefixes are login / privilege / ban records. They are the
// evidence trail after a compromise and are tiny — never offered.
var protectedLogPrefixes = []string{"auth.log", "btmp", "wtmp", "lastlog", "faillog", "sudo", "fail2ban.log"}

// isProtectedLog reports whether a log (by base name) is security history
// that Disk Cleanup must keep.
func isProtectedLog(name string) bool {
	for _, p := range protectedLogPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// logDirTrusted decides whether a directory under /var/log is the system's
// (root / a service account) rather than a hosting account's. A var so tests
// do not depend on which user runs the suite.
var logDirTrusted = systemOwned

func scanRotatedLogs(ctx context.Context, logDir, journalDir string, now time.Time) []cleanupCandidate {
	var out []cleanupCandidate
	n := 0
	_ = filepath.WalkDir(logDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if n++; n%512 == 0 && ctx.Err() != nil {
			return fs.SkipAll
		}
		if d.IsDir() {
			if p == journalDir || (p != logDir && d.Name() == "audit") {
				return fs.SkipDir
			}
			// A log directory owned by a tenant account is that tenant's to
			// manage — not something a root sweep should reach into.
			if info, ierr := d.Info(); ierr != nil || !logDirTrusted(info) {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !isRotatedLogName(d.Name()) || isProtectedLog(d.Name()) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || now.Sub(info.ModTime()) < rotatedLogMinAge {
			return nil
		}
		out = append(out, cleanupCandidate{path: p, bytes: info.Size(), mod: info.ModTime(), root: logDir})
		return nil
	})
	return out
}

// dirSize sums regular-file sizes under root without following symlinks.
// Returns what it has so far when ctx expires.
func dirSize(ctx context.Context, root string) int64 {
	var total int64
	n := 0
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if n++; n%512 == 0 && ctx.Err() != nil {
			return fs.SkipAll
		}
		if d.Type().IsRegular() {
			if info, ierr := d.Info(); ierr == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}

var tenantNameRe = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)

// isTenantUID is the policy for "this uid is a hosting account": never root or
// a system/service account, never nobody. A var so tests can relax it when the
// suite itself runs as root.
var isTenantUID = func(uid uint32) bool { return uid >= 1000 && uid != 65534 }

// tenantHomes lists the accounts with a REAL directory (not a symlink)
// directly under homeDir that is OWNED by a tenant uid. The delete identity is
// taken from that ownership, so the directory's name grants nothing.
func tenantHomes(homeDir string) []tenantHome {
	entries, err := os.ReadDir(homeDir)
	if err != nil {
		return nil
	}
	var out []tenantHome
	for _, e := range entries {
		if e.Type()&fs.ModeSymlink != 0 || !e.IsDir() || !tenantNameRe.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		uid, gid, ok := ownerIDs(info)
		if !ok || !isTenantUID(uid) {
			continue
		}
		out = append(out, tenantHome{name: e.Name(), uid: uid, gid: gid})
	}
	return out
}

var trashIDRe = regexp.MustCompile(`^([0-9]{16,20})-[0-9a-f]{4}$`)

// parseTrashID extracts the deletion time from a File Manager trash id
// ("<unix-nanos>-<hex4>", see newTrashID).
func parseTrashID(name string) (time.Time, bool) {
	m := trashIDRe.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	ns, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(0, ns), true
}

// scanTrashDir returns trash items in root that were deleted before cutoff.
// tenant is nil for the root-only admin trash. Only entries named like a trash
// id count, and root itself must be a real directory: a tenant could otherwise
// point ~/.Trash at somewhere else.
func scanTrashDir(ctx context.Context, root string, tenant *tenantHome, cutoff time.Time) []cleanupCandidate {
	if info, err := os.Lstat(root); err != nil || !info.IsDir() {
		return nil
	}
	var out []cleanupCandidate
	forEachDirEntry(ctx, root, func(e fs.DirEntry) {
		deletedAt, ok := parseTrashID(e.Name())
		if !ok || !deletedAt.Before(cutoff) || e.Type()&fs.ModeSymlink != 0 {
			return
		}
		p := filepath.Join(root, e.Name())
		var size int64
		if e.IsDir() {
			size = dirSize(ctx, p)
		} else if info, ierr := e.Info(); ierr == nil {
			size = info.Size()
		}
		c := cleanupCandidate{path: p, bytes: size, mod: deletedAt, isDir: e.IsDir(), tenant: tenant, extra: []string{p + ".meta.json"}}
		if tenant != nil {
			c.owner = tenant.name
		}
		out = append(out, c)
	})
	return out
}

var softDeletedRe = regexp.MustCompile(`^.+\.(deleted|failed)-([0-9]{9,11})$`)

// softDeletedTime extracts when softDeleteDir renamed a directory
// ("<dir>.deleted-<unix>" / "<dir>.failed-<unix>").
func softDeletedTime(name string) (time.Time, bool) {
	m := softDeletedRe.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(m[2], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, 0), true
}

// softDeletedSkip are directories never worth descending into while looking
// for soft-deleted project dirs (huge, and projects never live inside them).
var softDeletedSkip = map[string]bool{
	"node_modules": true, ".git": true, "vendor": true, "dist": true, "build": true,
	".next": true, ".cache": true, ".npm": true, ".Trash": true, "public_html": true,
	"mail": true, "logs": true, "tmp": true,
}

// walkTenantDirs visits directories up to three levels below each tenant home.
// visit returns true when it consumed the directory (it is not descended into).
// Entry types come from the directory itself, so a symlinked directory is never
// visited or followed.
func walkTenantDirs(ctx context.Context, homeDir string, visit func(name, path string, t *tenantHome) bool) {
	var walk func(dir string, t *tenantHome, depth int)
	walk = func(dir string, t *tenantHome, depth int) {
		forEachDirEntry(ctx, dir, func(e fs.DirEntry) {
			if !e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
				return
			}
			p := filepath.Join(dir, e.Name())
			if visit(e.Name(), p, t) {
				return
			}
			if depth < 3 && !softDeletedSkip[e.Name()] {
				walk(p, t, depth+1)
			}
		})
	}
	for _, t := range tenantHomes(homeDir) {
		t := t
		walk(filepath.Join(homeDir, t.name), &t, 1)
	}
}

// scanSoftDeleted finds *.deleted-<ts> / *.failed-<ts> directories up to three
// levels below each tenant home, renamed before cutoff.
func scanSoftDeleted(ctx context.Context, homeDir string, cutoff time.Time) []cleanupCandidate {
	var out []cleanupCandidate
	walkTenantDirs(ctx, homeDir, func(name, p string, t *tenantHome) bool {
		at, ok := softDeletedTime(name)
		if !ok {
			return false
		}
		if at.Before(cutoff) {
			out = append(out, cleanupCandidate{path: p, bytes: dirSize(ctx, p), mod: at, isDir: true, tenant: t, owner: t.name})
		}
		return true
	})
	return out
}

var noGitRe = regexp.MustCompile(`^.+\.no-git-([0-9]{9,11})$`)

// noGitTime extracts when recloneInPlace renamed a folder aside
// ("<dir>.no-git-<unix>", written by softDeleteDir).
func noGitTime(name string) (time.Time, bool) {
	m := noGitRe.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	sec, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(sec, 0), true
}

// tempCloneBase returns <dir> for the transient clone targets the panel
// creates: "<dir>.src" (project_service / app_service) and "<dir>.reclone"
// (recloneInPlace), with a non-empty <dir>. Accepts a name or a full path.
func tempCloneBase(p string) (string, bool) {
	for _, suf := range []string{".src", ".reclone"} {
		if strings.HasSuffix(p, suf) && filepath.Base(p) != suf {
			return strings.TrimSuffix(p, suf), true
		}
	}
	return "", false
}

// usedByLive reports whether p is a live directory, lies inside one, or
// contains one — any of which makes deleting it unsafe.
func usedByLive(p string, live []string) bool {
	p = filepath.Clean(p)
	for _, l := range live {
		if l == p || strings.HasPrefix(l, p+string(filepath.Separator)) || strings.HasPrefix(p, l+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// scanTempDirs finds <dir>.src / <dir>.reclone clone leftovers last modified
// before cutoff. <dir> must itself be an app / project / service folder: that is
// the only place the panel creates them, and the name alone does not prove it —
// a customer may keep their own "website.src" folder.
func scanTempDirs(ctx context.Context, homeDir string, cutoff time.Time, live []string) []cleanupCandidate {
	var out []cleanupCandidate
	walkTenantDirs(ctx, homeDir, func(name, p string, t *tenantHome) bool {
		base, ok := tempCloneBase(p)
		if !ok {
			return false
		}
		if !slices.Contains(live, base) {
			return false
		}
		if info, err := os.Lstat(p); err == nil && info.IsDir() && info.ModTime().Before(cutoff) && !usedByLive(p, live) {
			out = append(out, cleanupCandidate{path: p, bytes: dirSize(ctx, p), mod: info.ModTime(), isDir: true, tenant: t, owner: t.name})
		}
		return true
	})
	return out
}

// scanNoGit finds <dir>.no-git-<ts> folders renamed before cutoff that no live
// row uses. They hold user files, hence the separate category and long grace.
func scanNoGit(ctx context.Context, homeDir string, cutoff time.Time, live []string) []cleanupCandidate {
	var out []cleanupCandidate
	walkTenantDirs(ctx, homeDir, func(name, p string, t *tenantHome) bool {
		at, ok := noGitTime(name)
		if !ok {
			return false
		}
		if at.Before(cutoff) && !usedByLive(p, live) {
			out = append(out, cleanupCandidate{path: p, bytes: dirSize(ctx, p), mod: at, isDir: true, tenant: t, owner: t.name})
		}
		return true
	})
	return out
}

// liveDirSet returns the cleaned directories in use by live rows. Any failure
// is an error so the deploy-leftover categories offer nothing rather than guess.
func (s *DiskCleanupService) liveDirSet(ctx context.Context) ([]string, error) {
	if s.liveDirs == nil {
		return nil, fmt.Errorf("cannot tell which folders are in use")
	}
	dirs, err := s.liveDirs(ctx)
	if err != nil {
		return nil, fmt.Errorf("cannot tell which folders are in use: %w", err)
	}
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if d = strings.TrimSpace(d); d != "" {
			out = append(out, filepath.Clean(d))
		}
	}
	return out, nil
}

// mongoLiveDirs reads every app install dir, project dir and service install
// dir. Rows of any state count: a failed/removed row's folder may still be
// referenced by a retry.
func mongoLiveDirs(db *mongo.Database) liveDirsFunc {
	if db == nil {
		return nil
	}
	return func(ctx context.Context) ([]string, error) {
		var out []string
		collect := func(col string, proj bson.M, each func(cur *mongo.Cursor) error) error {
			cur, err := db.Collection(col).Find(ctx, bson.M{}, options.Find().SetProjection(proj))
			if err != nil {
				return err
			}
			defer cur.Close(ctx)
			for cur.Next(ctx) {
				if err := each(cur); err != nil {
					return err
				}
			}
			return cur.Err()
		}
		if err := collect(database.ColApps, bson.M{"name": 1, "user": 1, "install_path": 1}, func(cur *mongo.Cursor) error {
			var a models.App
			if err := cur.Decode(&a); err != nil {
				return err
			}
			out = append(out, appInstallDir(&a))
			return nil
		}); err != nil {
			return nil, err
		}
		if err := collect(database.ColProjects, bson.M{"project_dir": 1}, func(cur *mongo.Cursor) error {
			var p models.Project
			if err := cur.Decode(&p); err != nil {
				return err
			}
			out = append(out, p.ProjectDir)
			return nil
		}); err != nil {
			return nil, err
		}
		if err := collect(database.ColProjectServices, bson.M{"install_dir": 1}, func(cur *mongo.Cursor) error {
			var sv models.ProjectService
			if err := cur.Decode(&sv); err != nil {
				return err
			}
			out = append(out, sv.InstallDir)
			return nil
		}); err != nil {
			return nil, err
		}
		return out, nil
	}
}

// scanLargeFiles lists big, idle regular files in the given roots. These are
// only ever REVIEWED one by one — never part of a bulk clean.
func scanLargeFiles(ctx context.Context, roots []largeRoot, minBytes int64, minAge time.Duration, now time.Time) []cleanupCandidate {
	var out []cleanupCandidate
	var walk func(dir string, depth, maxDepth int)
	walk = func(dir string, depth, maxDepth int) {
		forEachDirEntry(ctx, dir, func(e fs.DirEntry) {
			p := filepath.Join(dir, e.Name())
			if e.IsDir() {
				if depth < maxDepth && e.Type()&fs.ModeSymlink == 0 {
					walk(p, depth+1, maxDepth)
				}
				return
			}
			if !e.Type().IsRegular() {
				return
			}
			info, ierr := e.Info()
			if ierr != nil || info.Size() < minBytes || now.Sub(info.ModTime()) < minAge {
				return
			}
			out = append(out, cleanupCandidate{path: p, bytes: info.Size(), mod: info.ModTime()})
		})
	}
	for _, r := range roots {
		walk(r.dir, 1, r.maxDepth)
	}
	return out
}

// ---------------------------------------------------------------- cleaning

// cappedBuffer keeps the first max bytes written to it and drops the rest, so
// `rm` printing a line per undeletable file cannot grow the panel's memory.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

// removeAsTenant deletes the candidate with the owning account's uid/gid.
// setpriv execs straight into rm (no shell, no sudo in between), so a ctx
// timeout kills rm itself and the run really stops.
func removeAsTenant(ctx context.Context, c cleanupCandidate) error {
	if c.tenant == nil || !isTenantUID(c.tenant.uid) {
		return fmt.Errorf("not a tenant-owned path")
	}
	cmd := exec.CommandContext(ctx, "setpriv",
		"--reuid="+strconv.FormatUint(uint64(c.tenant.uid), 10),
		"--regid="+strconv.FormatUint(uint64(c.tenant.gid), 10),
		"--clear-groups", "--",
		"rm", "-rf", "--one-file-system", "--", c.path)
	stderr := &cappedBuffer{max: 2048}
	cmd.Stderr = stderr
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(stderr.buf.String()))
	}
	return nil
}

// remove deletes one candidate and reports whether it is really gone.
func (s *DiskCleanupService) remove(ctx context.Context, c cleanupCandidate) error {
	if c.tenant != nil {
		err := s.removeAsUser(ctx, c)
		if _, statErr := os.Lstat(c.path); statErr == nil {
			// Still there: keep its sidecar, or the item would vanish from the
			// File Manager trash list while still occupying the disk.
			if err != nil {
				return fmt.Errorf("could not fully remove (some files are not owned by %s): %v", c.owner, err)
			}
			return fmt.Errorf("could not fully remove (some files are not owned by %s)", c.owner)
		}
		for _, x := range c.extra {
			xc := c
			xc.path, xc.isDir, xc.extra = x, false, nil
			_ = s.removeAsUser(ctx, xc)
		}
		return nil
	}
	if c.root != "" {
		return removeFileInRoot(c.root, c.path)
	}
	info, err := os.Lstat(c.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("refusing to remove a symlink")
	}
	if info.IsDir() != c.isDir {
		return fmt.Errorf("changed since the scan — rescan and try again")
	}
	if c.isDir {
		err = os.RemoveAll(c.path)
	} else {
		err = os.Remove(c.path)
	}
	if err != nil {
		return err
	}
	for _, x := range c.extra {
		_ = os.Remove(x)
	}
	return nil
}

// removeFileInRoot unlinks ONE regular file that lives under root, resolving
// the path inside an os.Root: if any component was swapped for a symlink that
// leads out of root, the operation fails instead of following it. It never
// removes a directory.
func removeFileInRoot(root, path string) error {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || !filepath.IsLocal(rel) {
		return fmt.Errorf("path is outside %s", root)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer r.Close()
	info, err := r.Lstat(rel)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("changed since the scan — not a regular file")
	}
	return r.Remove(rel)
}

// Clean runs the selected categories. Every category is re-scanned here; the
// request only names WHICH categories, never which paths.
func (s *DiskCleanupService) Clean(ctx context.Context, keys []string) (*CleanupRun, error) {
	selected := map[string]bool{}
	for _, k := range keys {
		if !validCleanupKey(k) {
			return nil, fmt.Errorf("unknown cleanup category %q", k)
		}
		selected[k] = true
	}
	if len(selected) == 0 {
		return nil, fmt.Errorf("no cleanup category selected")
	}
	if !s.mu.TryLock() {
		return nil, ErrCleanupBusy
	}
	defer s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, cleanTimeout)
	defer cancel()

	run := &CleanupRun{Results: []CleanupResult{}}
	for _, key := range cleanupOrder {
		if !selected[key] {
			continue
		}
		res := s.cleanCategory(ctx, key)
		run.FreedBytes += res.FreedBytes
		run.Results = append(run.Results, res)
	}
	s.invalidateUsage()
	run.Disk = s.diskInfo()
	return run, nil
}

func (s *DiskCleanupService) cleanCategory(ctx context.Context, key string) CleanupResult {
	res := CleanupResult{Key: key, Label: s.describe(key, nil).Label}
	if ctx.Err() != nil {
		res.Error = "not started — the cleanup ran out of time; run it again"
		return res
	}
	cands, err := s.candidates(ctx, key)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	if len(cands) == 0 {
		return res
	}
	switch key {
	case cleanupAptCache:
		// apt-get clean takes apt's lock, so it cannot pull a .deb out from
		// under an install that is running right now.
		before := scanAptCache(s.paths.aptArchives)
		if _, err := agent.RunCommand(ctx, "apt-get", "clean"); err != nil {
			res.Error = trimErr(err)
		}
		after := scanAptCache(s.paths.aptArchives)
		res.FreedBytes = positive(sumBytes(before) - sumBytes(after))
		res.Removed = len(before) - len(after)
		if res.Removed < 0 {
			res.Removed = 0
		}
		return res
	case cleanupJournal:
		before := dirSize(ctx, s.paths.journalDir)
		// --rotate first: vacuum only removes ARCHIVED journal files, and on a
		// box with many accounts most of the space sits in active per-user ones.
		_, _ = agent.RunCommand(ctx, "journalctl", "--rotate")
		if _, err := agent.RunCommand(ctx, "journalctl", "--vacuum-size=200M"); err != nil {
			res.Error = trimErr(err)
		}
		res.FreedBytes = positive(before - dirSize(ctx, s.paths.journalDir))
		if res.FreedBytes > 0 {
			res.Removed = 1
		}
		return res
	case cleanupDRIncompl, cleanupDROld:
		for _, c := range cands {
			if err := s.backup.DeleteDRBackup(c.name); err != nil {
				res.Error = trimErr(err)
				continue
			}
			res.FreedBytes += c.bytes
			res.Removed++
		}
		return res
	}
	failed, firstErr, timedOut := 0, "", false
	for _, c := range cands {
		if ctx.Err() != nil {
			timedOut = true
			break
		}
		if err := s.remove(ctx, c); err != nil {
			failed++
			if firstErr == "" {
				firstErr = fmt.Sprintf("%s: %s", c.path, trimErr(err))
			}
			continue
		}
		res.FreedBytes += c.bytes
		res.Removed++
	}
	switch {
	case failed > 1:
		res.Error = fmt.Sprintf("%d items could not be removed. First: %s", failed, firstErr)
	case failed == 1:
		res.Error = firstErr
	}
	if timedOut {
		res.Error = strings.TrimSpace("ran out of time — run the cleanup again to finish. " + res.Error)
	}
	return res
}

// DeleteLargeFile removes one stray large file. The path must be one a fresh
// scan reports — the client cannot name an arbitrary file.
func (s *DiskCleanupService) DeleteLargeFile(ctx context.Context, path string) (*CleanupRun, error) {
	if !s.mu.TryLock() {
		return nil, ErrCleanupBusy
	}
	defer s.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	for _, c := range scanLargeFiles(ctx, s.paths.largeRoots, largeFileMinBytes, largeFileMinAge, s.now()) {
		if c.path != path {
			continue
		}
		info, err := os.Lstat(c.path)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("not a regular file")
		}
		if err := os.Remove(c.path); err != nil {
			return nil, err
		}
		s.invalidateUsage()
		return &CleanupRun{Results: []CleanupResult{}, FreedBytes: info.Size(), Disk: s.diskInfo()}, nil
	}
	return nil, fmt.Errorf("file is not in the large-file list — rescan and try again")
}

func sumBytes(cands []cleanupCandidate) int64 {
	var n int64
	for _, c := range cands {
		n += c.bytes
	}
	return n
}

func positive(n int64) int64 {
	if n < 0 {
		return 0
	}
	return n
}

func trimErr(err error) string {
	msg := strings.TrimSpace(err.Error())
	if len(msg) > 300 {
		msg = msg[:300] + "…"
	}
	return msg
}

// ---------------------------------------------------------------- usage

// invalidateUsage drops the cached breakdown. It never waits for a running
// `du` (that would stall a cleanup's response for minutes): bumping the
// generation makes that run's result be discarded instead.
func (s *DiskCleanupService) invalidateUsage() {
	s.usageMu.Lock()
	s.usageCache = nil
	s.usageGen++
	s.usageMu.Unlock()
}

func (s *DiskCleanupService) cachedUsage() (*DiskUsageReport, int) {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	if s.usageCache != nil && s.now().Sub(s.usageCache.ComputedAt) < usageCacheTTL {
		return s.usageCache, s.usageGen
	}
	return nil, s.usageGen
}

// Usage answers "what is using the disk": the size of the main system
// directories plus every account home. It runs `du` (slow on a big /home), so
// the result is cached and concurrent callers share one run.
func (s *DiskCleanupService) Usage(ctx context.Context, refresh bool) (*DiskUsageReport, error) {
	if !refresh {
		if rep, _ := s.cachedUsage(); rep != nil {
			return rep, nil
		}
	}
	s.usageRun.Lock()
	defer s.usageRun.Unlock()
	// Someone else may have finished a run while we waited for the lock.
	rep, gen := s.cachedUsage()
	if rep != nil && !refresh {
		return rep, nil
	}

	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()

	rep = &DiskUsageReport{Entries: []DiskUsageEntry{}}
	// -x: stay on one filesystem; nice: this is a background-priority read.
	// nice execs into du, so cancelling the context kills du itself.
	args := append([]string{"-n", "19", "du", "-x", "-B1", "-s", "--"}, s.paths.usageDirs...)
	out, _ := exec.CommandContext(ctx, "nice", args...).Output() // non-zero exit when a dir is absent — the rest is still valid
	rep.Entries = append(rep.Entries, parseDuOutput(string(out), "")...)

	out, _ = exec.CommandContext(ctx, "nice", "-n", "19", "du", "-x", "-B1", "--max-depth=1", "--", s.paths.homeDir).Output()
	rep.Entries = append(rep.Entries, parseDuOutput(string(out), s.paths.homeDir)...)

	rep.Partial = ctx.Err() != nil
	sort.SliceStable(rep.Entries, func(i, j int) bool { return rep.Entries[i].Bytes > rep.Entries[j].Bytes })
	rep.ComputedAt = s.now()

	s.usageMu.Lock()
	if !rep.Partial && s.usageGen == gen {
		s.usageCache = rep
	}
	s.usageMu.Unlock()
	return rep, nil
}

// parseDuOutput parses `du -B1` lines ("<bytes>\t<path>"). skip drops the
// summary line for that exact path (the parent of a --max-depth=1 listing).
func parseDuOutput(out, skip string) []DiskUsageEntry {
	var entries []DiskUsageEntry
	for _, line := range strings.Split(out, "\n") {
		size, path, ok := strings.Cut(strings.TrimRight(line, "\r"), "\t")
		if !ok || path == "" || path == skip {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(size), 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		entries = append(entries, DiskUsageEntry{Path: path, Bytes: n})
	}
	return entries
}
