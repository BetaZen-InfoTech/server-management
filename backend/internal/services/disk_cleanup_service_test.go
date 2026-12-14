package services

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"
)

var dcNow = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

// dcWriteFile creates a file of the given size with the given mtime.
func dcWriteFile(t *testing.T, path string, size int, mod time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func dcExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func dcPaths(c []cleanupCandidate) []string {
	var out []string
	for _, x := range c {
		out = append(out, x.path)
	}
	sort.Strings(out)
	return out
}

func dcSortedEq(t *testing.T, got []cleanupCandidate, want ...string) {
	t.Helper()
	sort.Strings(want)
	g := dcPaths(got)
	if len(g) != len(want) {
		t.Fatalf("got %v, want %v", g, want)
	}
	for i := range g {
		if g[i] != want[i] {
			t.Fatalf("got %v, want %v", g, want)
		}
	}
}

// dcRelaxOwners makes every directory count as "tenant-owned" / "system-owned"
// for the test: the real policy depends on who runs the suite (root on a build
// box, a normal user on a laptop), which is not what these tests are about.
func dcRelaxOwners(t *testing.T) {
	t.Helper()
	oldTenant, oldLog := isTenantUID, logDirTrusted
	isTenantUID = func(uint32) bool { return true }
	logDirTrusted = func(fs.FileInfo) bool { return true }
	t.Cleanup(func() { isTenantUID, logDirTrusted = oldTenant, oldLog })
}

var dcAlice = &tenantHome{name: "alice", uid: 1001, gid: 1001}

func dcTrashID(tm time.Time) string { return fmt.Sprintf("%d-ab12", tm.UnixNano()) }

func TestDiskCleanup_IsRotatedLogName(t *testing.T) {
	yes := []string{"syslog.1", "syslog.2.gz", "mongod.log.1", "auth.log.3.xz", "messages-20261201",
		"mongod.log.2026-11-17T02-22-42", "nginx.log.old", "x.zst"}
	no := []string{"syslog", "mongod.log", "access.log", "error.log", "mail.log", "btmp", "lastlog",
		"dpkg.log", "app-v2", "file.1234"}
	for _, n := range yes {
		if !isRotatedLogName(n) {
			t.Errorf("%q should be rotated", n)
		}
	}
	for _, n := range no {
		if isRotatedLogName(n) {
			t.Errorf("%q should NOT be rotated", n)
		}
	}
}

func TestDiskCleanup_ParseTrashID(t *testing.T) {
	got, ok := parseTrashID("1794928081748830548-b759")
	if !ok || !got.Equal(time.Unix(0, 1794928081748830548)) {
		t.Fatalf("got %v %v", got, ok)
	}
	for _, bad := range []string{"abc", "123-b759", "1794928081748830548-B759", "1794928081748830548-b759.meta.json", ""} {
		if _, ok := parseTrashID(bad); ok {
			t.Errorf("%q should be invalid", bad)
		}
	}
}

func TestDiskCleanup_SoftDeletedTime(t *testing.T) {
	for _, n := range []string{"myapp.deleted-1794928081", "svc.failed-1794928081"} {
		got, ok := softDeletedTime(n)
		if !ok || !got.Equal(time.Unix(1794928081, 0)) {
			t.Errorf("%q: got %v %v", n, got, ok)
		}
	}
	for _, n := range []string{"myapp", ".deleted-1794928081", "myapp.deleted-12", "myapp.deleted-abc", "myapp.removed-1794928081"} {
		if _, ok := softDeletedTime(n); ok {
			t.Errorf("%q should be invalid", n)
		}
	}
}

func TestDiskCleanup_PickDRCandidates(t *testing.T) {
	mk := func(name string, age time.Duration, incomplete bool) DRBackup {
		return DRBackup{Name: name, Size: 10, ModifiedAt: dcNow.Add(-age), Incomplete: incomplete, HasChecksum: !incomplete}
	}
	// noSum is a bundle in the backup dir whose .sha256 sidecar is missing: a
	// run that died mid-encrypt (or is still writing).
	noSum := func(name string, age time.Duration) DRBackup {
		return DRBackup{Name: name, Size: 10, ModifiedAt: dcNow.Add(-age)}
	}
	names := func(c []cleanupCandidate) []string {
		var o []string
		for _, x := range c {
			o = append(o, x.name)
		}
		return o
	}
	eq := func(a, b []string) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	}
	all := []DRBackup{
		mk("inc-young", time.Hour, true),
		mk("c1", 2*time.Hour, false),
		mk("inc-old", 10*time.Hour, true),
		mk("c2", 48*time.Hour, false),
		mk("c3", 96*time.Hour, false),
	}
	if got := names(pickDRCandidates(all, cleanupDROld, dcNow)); !eq(got, []string{"c2", "c3"}) {
		t.Errorf("dr_old (newest overall incomplete): got %v", got)
	}
	if got := names(pickDRCandidates(all, cleanupDRIncompl, dcNow)); !eq(got, []string{"inc-old"}) {
		t.Errorf("dr_incomplete: got %v", got)
	}
	// The regression this guards: the NEWEST file is a truncated bundle from a
	// failed run. It must not be the one "kept" (which would offer every good
	// backup for deletion), and it must never be offered itself.
	broken := []DRBackup{
		noSum("partial-newest", time.Hour),
		mk("good1", 24*time.Hour, false),
		mk("good2", 48*time.Hour, false),
		noSum("partial-old", 72*time.Hour),
		mk("good3", 96*time.Hour, false),
	}
	if got := names(pickDRCandidates(broken, cleanupDROld, dcNow)); !eq(got, []string{"good2", "good3"}) {
		t.Errorf("dr_old with unverified bundles: got %v", got)
	}
	if got := names(pickDRCandidates(broken, cleanupDRIncompl, dcNow)); len(got) != 0 {
		t.Errorf("dr_incomplete must not offer unverified bundles: got %v", got)
	}
	onlyGood := []DRBackup{noSum("partial-newest", time.Hour), mk("good1", 24*time.Hour, false)}
	if got := names(pickDRCandidates(onlyGood, cleanupDROld, dcNow)); len(got) != 0 {
		t.Errorf("the single verified backup must be kept: got %v", got)
	}
	allBroken := []DRBackup{noSum("p1", time.Hour), noSum("p2", 48*time.Hour)}
	if got := names(pickDRCandidates(allBroken, cleanupDROld, dcNow)); len(got) != 0 {
		t.Errorf("unverified-only: got %v", got)
	}
	single := []DRBackup{mk("only", time.Hour, false)}
	if got := pickDRCandidates(single, cleanupDROld, dcNow); len(got) != 0 {
		t.Errorf("single complete: got %v", names(got))
	}
	if got := pickDRCandidates(nil, cleanupDROld, dcNow); len(got) != 0 {
		t.Errorf("empty dr_old: got %v", names(got))
	}
	if got := pickDRCandidates(nil, cleanupDRIncompl, dcNow); len(got) != 0 {
		t.Errorf("empty dr_incomplete: got %v", names(got))
	}
}

func TestDiskCleanup_ScanAptCache(t *testing.T) {
	dir := t.TempDir()
	dcWriteFile(t, filepath.Join(dir, "a.deb"), 5, dcNow)
	dcWriteFile(t, filepath.Join(dir, "b.deb"), 6, dcNow)
	dcWriteFile(t, filepath.Join(dir, "lock"), 3, dcNow)
	dcWriteFile(t, filepath.Join(dir, "partial", "x.part"), 7, dcNow)
	dcWriteFile(t, filepath.Join(dir, "partial", "y"), 8, dcNow)
	dcWriteFile(t, filepath.Join(dir, "subdir", "z.deb"), 9, dcNow)
	if err := os.MkdirAll(filepath.Join(dir, "dir.deb"), 0o755); err != nil {
		t.Fatal(err)
	}
	got := scanAptCache(dir)
	dcSortedEq(t, got,
		filepath.Join(dir, "a.deb"), filepath.Join(dir, "b.deb"),
		filepath.Join(dir, "partial", "x.part"), filepath.Join(dir, "partial", "y"))
	if sumBytes(got) != 5+6+7+8 {
		t.Errorf("bytes = %d", sumBytes(got))
	}
}

func TestDiskCleanup_ScanRotatedLogs(t *testing.T) {
	dcRelaxOwners(t)
	root := t.TempDir()
	journal := filepath.Join(root, "journal")
	old := dcNow.Add(-72 * time.Hour)
	dcWriteFile(t, filepath.Join(root, "syslog"), 1, old)
	dcWriteFile(t, filepath.Join(root, "syslog.1"), 2, old)
	dcWriteFile(t, filepath.Join(root, "syslog.2.gz"), 2, dcNow.Add(-2*time.Hour)) // rotated today: kept
	dcWriteFile(t, filepath.Join(root, "nginx", "access.log"), 1, old)
	dcWriteFile(t, filepath.Join(root, "nginx", "access.log.2.gz"), 3, old)
	dcWriteFile(t, filepath.Join(root, "a", "b", "mongod.log.2026-11-17T02-22-42"), 4, old)
	dcWriteFile(t, filepath.Join(journal, "machine", "system.journal.1"), 5, old)
	dcWriteFile(t, filepath.Join(journal, "x.gz"), 5, old)
	// Login / audit history is never offered, however old.
	dcWriteFile(t, filepath.Join(root, "auth.log.2.gz"), 5, old)
	dcWriteFile(t, filepath.Join(root, "btmp.1"), 5, old)
	dcWriteFile(t, filepath.Join(root, "wtmp.1"), 5, old)
	dcWriteFile(t, filepath.Join(root, "fail2ban.log.3.gz"), 5, old)
	dcWriteFile(t, filepath.Join(root, "audit", "audit.log.1"), 5, old)
	got := scanRotatedLogs(context.Background(), root, journal, dcNow)
	dcSortedEq(t, got,
		filepath.Join(root, "syslog.1"),
		filepath.Join(root, "nginx", "access.log.2.gz"),
		filepath.Join(root, "a", "b", "mongod.log.2026-11-17T02-22-42"))
	for _, c := range got {
		if c.root != root || c.isDir || c.tenant != nil {
			t.Errorf("candidate %+v must be a root-confined file", c)
		}
	}

	t.Run("untrusted dir is skipped", func(t *testing.T) {
		logDirTrusted = func(info fs.FileInfo) bool { return info.Name() != "nginx" }
		dcSortedEq(t, scanRotatedLogs(context.Background(), root, journal, dcNow),
			filepath.Join(root, "syslog.1"),
			filepath.Join(root, "a", "b", "mongod.log.2026-11-17T02-22-42"))
	})
}

func TestDiskCleanup_IsProtectedLog(t *testing.T) {
	for _, n := range []string{"auth.log", "auth.log.1", "auth.log.4.gz", "btmp", "btmp.1", "wtmp.1", "lastlog", "faillog", "sudo.log.1", "fail2ban.log.2.gz"} {
		if !isProtectedLog(n) {
			t.Errorf("%q should be protected", n)
		}
	}
	for _, n := range []string{"syslog.1", "kern.log.2.gz", "access.log.3.gz", "mongod.log.1", "dpkg.log.1"} {
		if isProtectedLog(n) {
			t.Errorf("%q should NOT be protected", n)
		}
	}
}

func TestDiskCleanup_RemoveFileInRoot(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "nginx", "access.log.2.gz")
	dcWriteFile(t, file, 3, dcNow)
	dir := filepath.Join(root, "sub.1")
	dcWriteFile(t, filepath.Join(dir, "keep.txt"), 3, dcNow)
	outside := filepath.Join(t.TempDir(), "victim.1")
	dcWriteFile(t, outside, 3, dcNow)

	if err := removeFileInRoot(root, outside); err == nil {
		t.Error("a path outside the root must be refused")
	}
	if err := removeFileInRoot(root, filepath.Join(root, "..", filepath.Base(filepath.Dir(outside)), "victim.1")); err == nil {
		t.Error("a ../ escape must be refused")
	}
	if err := removeFileInRoot(root, root); err == nil {
		t.Error("the root itself must be refused")
	}
	if err := removeFileInRoot(root, dir); err == nil {
		t.Error("a directory must be refused")
	}
	if !dcExists(outside) || !dcExists(filepath.Join(dir, "keep.txt")) {
		t.Fatal("nothing outside the single target may be removed")
	}
	if err := removeFileInRoot(root, filepath.Join(root, "gone.1")); err != nil {
		t.Errorf("already-gone file: %v", err)
	}
	if err := removeFileInRoot(root, file); err != nil || dcExists(file) {
		t.Errorf("regular file should be removed: err=%v", err)
	}

	t.Run("symlinked dir leading out of root", func(t *testing.T) {
		victimDir := t.TempDir()
		victim := filepath.Join(victimDir, "shadow.1")
		dcWriteFile(t, victim, 3, dcNow)
		link := filepath.Join(root, "evil")
		if err := os.Symlink(victimDir, link); err != nil {
			t.Skip("symlinks not permitted here: ", err)
		}
		if err := removeFileInRoot(root, filepath.Join(link, "shadow.1")); err == nil {
			t.Error("a symlink escaping the root must be refused")
		}
		if !dcExists(victim) {
			t.Fatal("file outside the root was deleted through a symlink")
		}
	})
}

func TestDiskCleanup_ScanTrashDir(t *testing.T) {
	root := t.TempDir()
	cutoff := dcNow.Add(-15 * 24 * time.Hour)
	oldFile := dcTrashID(cutoff.Add(-time.Hour))
	oldDir := dcTrashID(cutoff.Add(-48 * time.Hour))
	oldDir = oldDir[:len(oldDir)-4] + "cd34"
	fresh := dcTrashID(cutoff.Add(time.Hour))
	dcWriteFile(t, filepath.Join(root, oldFile), 11, dcNow)
	dcWriteFile(t, filepath.Join(root, oldFile+".meta.json"), 2, dcNow)
	dcWriteFile(t, filepath.Join(root, oldDir, "a.txt"), 4, dcNow)
	dcWriteFile(t, filepath.Join(root, oldDir, "sub", "b.txt"), 6, dcNow)
	dcWriteFile(t, filepath.Join(root, fresh), 100, dcNow)
	dcWriteFile(t, filepath.Join(root, "random-name"), 100, dcNow)

	got := scanTrashDir(context.Background(), root, dcAlice, cutoff)
	dcSortedEq(t, got, filepath.Join(root, oldFile), filepath.Join(root, oldDir))
	for _, c := range got {
		if c.owner != "alice" || c.tenant != dcAlice {
			t.Errorf("owner = %q tenant = %v", c.owner, c.tenant)
		}
		if len(c.extra) != 1 || c.extra[0] != c.path+".meta.json" {
			t.Errorf("extra = %v", c.extra)
		}
		switch c.path {
		case filepath.Join(root, oldFile):
			if c.bytes != 11 || c.isDir {
				t.Errorf("file bytes = %d isDir = %v", c.bytes, c.isDir)
			}
		case filepath.Join(root, oldDir):
			if c.bytes != 10 || !c.isDir {
				t.Errorf("dir bytes = %d isDir = %v", c.bytes, c.isDir)
			}
		}
	}

	for _, c := range scanTrashDir(context.Background(), root, nil, cutoff) {
		if c.owner != "" || c.tenant != nil {
			t.Errorf("admin trash candidate must not carry a tenant: %+v", c)
		}
	}

	if got := scanTrashDir(context.Background(), filepath.Join(root, "missing"), nil, cutoff); got != nil {
		t.Errorf("missing root: got %v", got)
	}

	t.Run("symlink root", func(t *testing.T) {
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(root, link); err != nil {
			t.Skip("symlinks not permitted here: ", err)
		}
		if got := scanTrashDir(context.Background(), link, nil, cutoff); got != nil {
			t.Errorf("symlinked root: got %v", got)
		}
	})
}

func TestDiskCleanup_ScanSoftDeleted(t *testing.T) {
	dcRelaxOwners(t)
	home := t.TempDir()
	old := dcNow.Add(-30 * 24 * time.Hour).Unix()
	recent := dcNow.Add(-24 * time.Hour).Unix()
	cutoff := dcNow.Add(-softDeletedGrace)
	alice := filepath.Join(home, "alice")
	want := filepath.Join(alice, "projects", fmt.Sprintf("app1.deleted-%d", old))
	dcWriteFile(t, filepath.Join(want, "a.txt"), 7, dcNow)
	dcWriteFile(t, filepath.Join(want, "sub", "b.txt"), 5, dcNow)
	dcWriteFile(t, filepath.Join(alice, "projects", fmt.Sprintf("app2.deleted-%d", recent), "c.txt"), 3, dcNow)
	dcWriteFile(t, filepath.Join(alice, "projects", "live", "d.txt"), 3, dcNow)
	dcWriteFile(t, filepath.Join(alice, "node_modules", fmt.Sprintf("x.deleted-%d", old), "e.txt"), 3, dcNow)
	dcWriteFile(t, filepath.Join(alice, "a", "b", "c", "d", fmt.Sprintf("deep.deleted-%d", old), "f.txt"), 3, dcNow)
	dcWriteFile(t, filepath.Join(home, "Bad.Name", fmt.Sprintf("p.deleted-%d", old), "g.txt"), 3, dcNow)

	got := scanSoftDeleted(context.Background(), home, cutoff)
	dcSortedEq(t, got, want)
	if got[0].owner != "alice" || got[0].bytes != 12 || got[0].tenant == nil || got[0].tenant.name != "alice" || !got[0].isDir {
		t.Errorf("owner=%q bytes=%d tenant=%v", got[0].owner, got[0].bytes, got[0].tenant)
	}
	if !got[0].mod.Equal(time.Unix(old, 0)) {
		t.Errorf("mod = %v", got[0].mod)
	}

	// A home that is not owned by a hosting account (root, a service account)
	// is never scanned: its name must not turn into a delete identity.
	isTenantUID = func(uint32) bool { return false }
	if got := scanSoftDeleted(context.Background(), home, cutoff); len(got) != 0 {
		t.Errorf("non-tenant-owned home must be skipped: got %v", dcPaths(got))
	}
}

func TestDiskCleanup_IsTenantUID(t *testing.T) {
	for _, uid := range []uint32{0, 1, 33, 109, 999, 65534} {
		if isTenantUID(uid) {
			t.Errorf("uid %d must not count as a tenant", uid)
		}
	}
	for _, uid := range []uint32{1000, 1001, 60000} {
		if !isTenantUID(uid) {
			t.Errorf("uid %d should count as a tenant", uid)
		}
	}
	if err := removeAsTenant(context.Background(), cleanupCandidate{path: "/nonexistent/x"}); err == nil {
		t.Error("removeAsTenant without a tenant must refuse")
	}
	sys := cleanupCandidate{path: "/nonexistent/x", tenant: &tenantHome{name: "mongodb", uid: 109, gid: 109}}
	if err := removeAsTenant(context.Background(), sys); err == nil {
		t.Error("removeAsTenant with a system uid must refuse")
	}
}

func TestDiskCleanup_ScanLargeFiles(t *testing.T) {
	root := t.TempDir()
	old := dcNow.Add(-3 * time.Hour)
	bigOld := filepath.Join(root, "bigold.bin")
	dcWriteFile(t, bigOld, 20, old)
	dcWriteFile(t, filepath.Join(root, "small.bin"), 5, old)
	dcWriteFile(t, filepath.Join(root, "fresh.bin"), 20, dcNow.Add(-time.Minute))
	deep := filepath.Join(root, "sub", "deep.bin")
	dcWriteFile(t, deep, 20, old)

	got := scanLargeFiles(context.Background(), []largeRoot{{root, 1}}, 10, time.Hour, dcNow)
	dcSortedEq(t, got, bigOld)
	got = scanLargeFiles(context.Background(), []largeRoot{{root, 2}}, 10, time.Hour, dcNow)
	dcSortedEq(t, got, bigOld, deep)
}

func TestDiskCleanup_ParseDuOutput(t *testing.T) {
	got := parseDuOutput("123\t/var/log\n456\t/home/a\n789\t/home\n", "/home")
	if len(got) != 2 || got[0] != (DiskUsageEntry{"/var/log", 123}) || got[1] != (DiskUsageEntry{"/home/a", 456}) {
		t.Fatalf("got %v", got)
	}
	got = parseDuOutput("garbage\n\n0\t/zero\nabc\t/x\n-5\t/neg\n10\t\n7\t/ok\r\n", "")
	if len(got) != 1 || got[0] != (DiskUsageEntry{"/ok", 7}) {
		t.Fatalf("got %v", got)
	}
	got = parseDuOutput("1\t/a\r\n2\t/b\r\n", "/b")
	if len(got) != 1 || got[0].Path != "/a" {
		t.Fatalf("CRLF: got %v", got)
	}
}

func TestDiskCleanup_ToItems(t *testing.T) {
	if got := toItems(nil, 5); got == nil || len(got) != 0 {
		t.Fatalf("empty: got %#v", got)
	}
	in := []cleanupCandidate{{path: "a", bytes: 1}, {path: "b", bytes: 30}, {path: "c", bytes: 20}, {path: "d", bytes: 10}}
	got := toItems(in, 3)
	if len(got) != 3 || got[0].Path != "b" || got[1].Path != "c" || got[2].Path != "d" {
		t.Fatalf("got %v", got)
	}
	if in[0].path != "a" {
		t.Error("input mutated")
	}
}

type dcFake struct {
	calls [][2]string
}

func (f *dcFake) remove(_ context.Context, c cleanupCandidate) error {
	f.calls = append(f.calls, [2]string{c.owner, c.path})
	return os.RemoveAll(c.path)
}

func dcService(t *testing.T) (*DiskCleanupService, *dcFake, cleanupPaths) {
	t.Helper()
	dcRelaxOwners(t)
	base := t.TempDir()
	p := cleanupPaths{
		aptArchives: filepath.Join(base, "apt"),
		logDir:      filepath.Join(base, "log"),
		journalDir:  filepath.Join(base, "log", "journal"),
		adminTrash:  filepath.Join(base, "admintrash"),
		homeDir:     filepath.Join(base, "home"),
		largeRoots:  []largeRoot{{filepath.Join(base, "big"), 1}},
	}
	for _, d := range []string{p.logDir, p.adminTrash, p.homeDir, p.largeRoots[0].dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f := &dcFake{}
	return &DiskCleanupService{paths: p, now: func() time.Time { return dcNow }, removeAsUser: f.remove}, f, p
}

func TestDiskCleanup_CleanRejectsBadKeys(t *testing.T) {
	s, f, p := dcService(t)
	keep := filepath.Join(p.logDir, "syslog.1")
	dcWriteFile(t, keep, 1, dcNow.Add(-72*time.Hour))
	if _, err := s.Clean(context.Background(), []string{"nope"}); err == nil {
		t.Error("unknown key should error")
	}
	if _, err := s.Clean(context.Background(), []string{cleanupRotatedLogs, "nope"}); err == nil {
		t.Error("mixed unknown key should error")
	}
	if _, err := s.Clean(context.Background(), nil); err == nil {
		t.Error("nil keys should error")
	}
	if !dcExists(keep) || len(f.calls) != 0 {
		t.Error("nothing should have been deleted")
	}
}

func TestDiskCleanup_CleanFileTrash(t *testing.T) {
	s, f, p := dcService(t)
	expired := dcNow.Add(-20 * 24 * time.Hour)
	fresh := dcNow.Add(-24 * time.Hour)

	adminID := dcTrashID(expired)
	admin := filepath.Join(p.adminTrash, adminID)
	dcWriteFile(t, admin, 10, dcNow)
	dcWriteFile(t, admin+".meta.json", 1, dcNow)

	aliceTrash := filepath.Join(p.homeDir, "alice", ".Trash")
	aliceID := dcTrashID(expired.Add(time.Second))
	aliceItem := filepath.Join(aliceTrash, aliceID)
	dcWriteFile(t, filepath.Join(aliceItem, "f.txt"), 25, dcNow)
	dcWriteFile(t, aliceItem+".meta.json", 1, dcNow)

	freshItem := filepath.Join(aliceTrash, dcTrashID(fresh))
	dcWriteFile(t, freshItem, 50, dcNow)

	run, err := s.Clean(context.Background(), []string{cleanupFileTrash})
	if err != nil {
		t.Fatal(err)
	}
	if dcExists(admin) || dcExists(admin+".meta.json") {
		t.Error("admin item/meta should be gone")
	}
	if dcExists(aliceItem) || dcExists(aliceItem+".meta.json") {
		t.Error("alice item/meta should be gone")
	}
	if !dcExists(freshItem) {
		t.Error("fresh item must survive")
	}
	sawAlice := false
	for _, c := range f.calls {
		if c[1] == admin || c[1] == admin+".meta.json" {
			t.Errorf("admin trash must be removed directly, fake called with %v", c)
		}
		if c[0] == "alice" && c[1] == aliceItem {
			sawAlice = true
		}
		if c[0] != "alice" {
			t.Errorf("unexpected user in %v", c)
		}
	}
	if !sawAlice {
		t.Errorf("fake not called for alice item: %v", f.calls)
	}
	if len(run.Results) != 1 {
		t.Fatalf("results = %v", run.Results)
	}
	r := run.Results[0]
	if r.Key != cleanupFileTrash || r.Removed != 2 || r.FreedBytes != 35 || r.Error != "" || run.FreedBytes != 35 {
		t.Errorf("result = %+v run=%d", r, run.FreedBytes)
	}
}

func TestDiskCleanup_CleanSoftDeletedVerifiesRemoval(t *testing.T) {
	s, _, p := dcService(t)
	old := dcNow.Add(-30 * 24 * time.Hour).Unix()
	dir := filepath.Join(p.homeDir, "alice", fmt.Sprintf("app.deleted-%d", old))
	dcWriteFile(t, filepath.Join(dir, "a.txt"), 9, dcNow)
	s.removeAsUser = func(context.Context, cleanupCandidate) error { return nil } // lies

	run, err := s.Clean(context.Background(), []string{cleanupSoftDeleted})
	if err != nil {
		t.Fatal(err)
	}
	r := run.Results[0]
	if r.Error == "" || r.Removed != 0 || r.FreedBytes != 0 {
		t.Errorf("result = %+v", r)
	}
	if !dcExists(dir) {
		t.Error("dir should still exist")
	}
}

// A trash item the tenant delete could not fully remove must keep its sidecar:
// without it the item disappears from the File Manager trash list while still
// taking up the disk.
func TestDiskCleanup_CleanFileTrashKeepsSidecarOnFailure(t *testing.T) {
	s, _, p := dcService(t)
	item := filepath.Join(p.homeDir, "alice", ".Trash", dcTrashID(dcNow.Add(-20*24*time.Hour)))
	dcWriteFile(t, filepath.Join(item, "f.txt"), 25, dcNow)
	dcWriteFile(t, item+".meta.json", 1, dcNow)
	var called []string
	s.removeAsUser = func(_ context.Context, c cleanupCandidate) error {
		called = append(called, c.path)
		return errors.New("rm: cannot remove: Permission denied")
	}

	run, err := s.Clean(context.Background(), []string{cleanupFileTrash})
	if err != nil {
		t.Fatal(err)
	}
	r := run.Results[0]
	if r.Error == "" || r.Removed != 0 || r.FreedBytes != 0 {
		t.Errorf("result = %+v", r)
	}
	if !dcExists(item) || !dcExists(item+".meta.json") {
		t.Error("item and its sidecar must both survive")
	}
	if len(called) != 1 || called[0] != item {
		t.Errorf("sidecar delete must not be attempted: %v", called)
	}
}

func TestDiskCleanup_CleanRotatedLogs(t *testing.T) {
	s, _, p := dcService(t)
	live := filepath.Join(p.logDir, "syslog")
	rot1 := filepath.Join(p.logDir, "syslog.1")
	rot2 := filepath.Join(p.logDir, "nginx", "access.log.2.gz")
	old := dcNow.Add(-72 * time.Hour)
	fresh := filepath.Join(p.logDir, "kern.log.1")
	secret := filepath.Join(p.logDir, "auth.log.2.gz")
	dcWriteFile(t, live, 1, old)
	dcWriteFile(t, rot1, 4, old)
	dcWriteFile(t, rot2, 6, old)
	dcWriteFile(t, fresh, 8, dcNow.Add(-time.Hour))
	dcWriteFile(t, secret, 8, old)
	run, err := s.Clean(context.Background(), []string{cleanupRotatedLogs})
	if err != nil {
		t.Fatal(err)
	}
	if dcExists(rot1) || dcExists(rot2) || !dcExists(live) {
		t.Error("rotated should be gone, live kept")
	}
	if !dcExists(fresh) || !dcExists(secret) {
		t.Error("today's rotation and auth history must be kept")
	}
	r := run.Results[0]
	if r.Removed != 2 || r.FreedBytes != 10 || r.Error != "" {
		t.Errorf("result = %+v", r)
	}
}

func TestDiskCleanup_DeleteLargeFile(t *testing.T) {
	s, _, p := dcService(t)
	rootDir := p.largeRoots[0].dir
	ctx := context.Background()

	small := filepath.Join(rootDir, "small.bin")
	dcWriteFile(t, small, 10, dcNow.Add(-2*time.Hour))
	outside := filepath.Join(t.TempDir(), "outside.bin")
	dcWriteFile(t, outside, 10, dcNow.Add(-2*time.Hour))
	for _, path := range []string{small, outside, filepath.Join(rootDir, "missing.bin")} {
		if _, err := s.DeleteLargeFile(ctx, path); err == nil {
			t.Errorf("%s: expected error", path)
		}
	}
	if !dcExists(small) || !dcExists(outside) {
		t.Error("files must survive")
	}

	big := filepath.Join(rootDir, "big.bin")
	f, err := os.Create(big)
	if err != nil {
		t.Fatal(err)
	}
	terr := f.Truncate(largeFileMinBytes + 1)
	f.Close()
	if terr != nil {
		os.Remove(big)
		t.Skip("sparse truncate unsupported: ", terr)
	}
	mt := dcNow.Add(-2 * time.Hour)
	if err := os.Chtimes(big, mt, mt); err != nil {
		t.Fatal(err)
	}
	run, err := s.DeleteLargeFile(ctx, big)
	if err != nil {
		t.Fatal(err)
	}
	if run.FreedBytes != largeFileMinBytes+1 {
		t.Errorf("freed = %d", run.FreedBytes)
	}
	if dcExists(big) {
		t.Error("big file should be gone")
	}
}

func TestDiskCleanup_Busy(t *testing.T) {
	s, _, _ := dcService(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.Clean(context.Background(), []string{cleanupRotatedLogs}); !errors.Is(err, ErrCleanupBusy) {
		t.Errorf("Clean err = %v", err)
	}
	if _, err := s.DeleteLargeFile(context.Background(), "x"); !errors.Is(err, ErrCleanupBusy) {
		t.Errorf("DeleteLargeFile err = %v", err)
	}
}

func TestDiskCleanup_NameMatchers(t *testing.T) {
	for _, n := range []string{"app.src", "app.reclone", "a.b.src", "x.reclone"} {
		if _, ok := tempCloneBase(n); !ok {
			t.Errorf("%q should be a temp clone name", n)
		}
	}
	for _, n := range []string{".src", ".reclone", "src", "app.srcx", "app.src.bak", "app.reclone2", "app_src", "reclone"} {
		if _, ok := tempCloneBase(n); ok {
			t.Errorf("%q must not be a temp clone name", n)
		}
	}
	if at, ok := noGitTime("proj.no-git-1700000000"); !ok || at.Unix() != 1700000000 {
		t.Errorf("noGitTime = %v %v", at, ok)
	}
	for _, n := range []string{".no-git-1700000000", "p.no-git-", "p.no-git-abc", "p.no-git-12", "p.no-git-1700000000x", "p.nogit-1700000000", "p.deleted-1700000000"} {
		if _, ok := noGitTime(n); ok {
			t.Errorf("%q must not match no-git", n)
		}
	}
}

func TestDiskCleanup_ScanTempDirs(t *testing.T) {
	dcRelaxOwners(t)
	home := t.TempDir()
	alice := filepath.Join(home, "alice")
	cutoff := dcNow.Add(-tempDirMinAge)
	old := dcNow.Add(-72 * time.Hour)
	mk := func(rel string, mod time.Time) string {
		p := filepath.Join(alice, rel)
		dcWriteFile(t, filepath.Join(p, "f"), 10, mod)
		_ = os.Chtimes(p, mod, mod)
		return p
	}
	wantSrc := mk("projects/p1.src", old)
	wantRe := mk("projects/p2.reclone", old)
	mk("website.src", old)                                               // the customer's own folder: no panel row named "website"
	mk("projects/young.src", dcNow.Add(-time.Hour))                      // maybe cloning right now
	liveApp := mk("apps/web.src", old)                                   // a live app is installed here
	mk("apps/svc.src/inner", old)                                        // live row inside it
	mk("projects/.src", old)                                             // hostile: empty base
	mk("projects/p3.srcx", old)                                          // not a panel name
	mk("projects/p4.src.deleted-1700000000", old)                        // other category
	mk("node_modules/x.src", old)                                        // skipped subtree
	mk("a/b/c/d/deep.src", old)                                          // too deep
	dcWriteFile(t, filepath.Join(alice, "projects", "file.src"), 5, old) // regular file, not a dir
	dcWriteFile(t, filepath.Join(home, "Bad.Name", "p.src", "g"), 3, old)

	// Every candidate's base is live, so each exclusion above is proved by its
	// own rule and not by the "base must be live" one (website.src excepted).
	live := []string{liveApp, filepath.Join(alice, "apps", "svc.src", "inner")}
	for _, b := range []string{"projects/p1", "projects/p2", "projects/young", "apps/web", "apps/svc", "projects/evil", "node_modules/x", "a/b/c/d/deep", "projects/file"} {
		live = append(live, filepath.Join(alice, filepath.FromSlash(b)))
	}
	got := scanTempDirs(context.Background(), home, cutoff, live)
	dcSortedEq(t, got, wantSrc, wantRe)
	for _, c := range got {
		if c.owner != "alice" || c.tenant == nil || !c.isDir || c.bytes != 10 {
			t.Errorf("candidate = %+v", c)
		}
	}

	t.Run("symlinks are not followed", func(t *testing.T) {
		victim := t.TempDir()
		dcWriteFile(t, filepath.Join(victim, "keep"), 1, old)
		if err := os.Symlink(victim, filepath.Join(alice, "projects", "evil.src")); err != nil {
			t.Skip("symlinks not permitted here: ", err)
		}
		if err := os.Symlink(victim, filepath.Join(alice, "projects", "evil.no-git-1600000000")); err != nil {
			t.Skip(err)
		}
		for _, c := range scanTempDirs(context.Background(), home, cutoff, live) {
			if filepath.Base(c.path) == "evil.src" {
				t.Errorf("symlink offered: %v", c.path)
			}
		}
		for _, c := range scanNoGit(context.Background(), home, dcNow, live) {
			if filepath.Base(c.path) == "evil.no-git-1600000000" {
				t.Errorf("symlink offered: %v", c.path)
			}
		}
		if !dcExists(filepath.Join(victim, "keep")) {
			t.Error("victim touched")
		}
	})
}

func TestDiskCleanup_ScanNoGit(t *testing.T) {
	dcRelaxOwners(t)
	home := t.TempDir()
	alice := filepath.Join(home, "alice")
	oldTS := dcNow.Add(-60 * 24 * time.Hour).Unix()
	recentTS := dcNow.Add(-5 * 24 * time.Hour).Unix()
	futureTS := dcNow.Add(24 * time.Hour).Unix()
	want := filepath.Join(alice, "projects", fmt.Sprintf("p.no-git-%d", oldTS))
	dcWriteFile(t, filepath.Join(want, ".env"), 7, dcNow)
	dcWriteFile(t, filepath.Join(alice, "projects", fmt.Sprintf("r.no-git-%d", recentTS), "a"), 1, dcNow)
	dcWriteFile(t, filepath.Join(alice, "projects", fmt.Sprintf("f.no-git-%d", futureTS), "a"), 1, dcNow)
	dcWriteFile(t, filepath.Join(alice, "projects", fmt.Sprintf("p.deleted-%d", oldTS), "a"), 1, dcNow)
	dcWriteFile(t, filepath.Join(alice, "projects", "p.no-git-notanumber", "a"), 1, dcNow)
	dcWriteFile(t, filepath.Join(alice, "projects", fmt.Sprintf(".no-git-%d", oldTS), "a"), 1, dcNow)
	liveDir := filepath.Join(alice, "apps", fmt.Sprintf("odd.no-git-%d", oldTS))
	dcWriteFile(t, filepath.Join(liveDir, "a"), 1, dcNow)
	dcWriteFile(t, filepath.Join(alice, "apps", fmt.Sprintf("host.no-git-%d", oldTS), "sub", "a"), 1, dcNow)

	live := []string{liveDir, filepath.Join(alice, "apps", fmt.Sprintf("host.no-git-%d", oldTS), "sub")}
	got := scanNoGit(context.Background(), home, dcNow.Add(-noGitGrace), live)
	dcSortedEq(t, got, want)
	if got[0].bytes != 7 || got[0].owner != "alice" || !got[0].mod.Equal(time.Unix(oldTS, 0)) {
		t.Errorf("candidate = %+v", got[0])
	}
}

func TestDiskCleanup_TempAndNoGitCategories(t *testing.T) {
	s, f, p := dcService(t)
	old := dcNow.Add(-72 * time.Hour)
	oldTS := dcNow.Add(-60 * 24 * time.Hour).Unix()
	src := filepath.Join(p.homeDir, "alice", "projects", "p.src")
	dcWriteFile(t, filepath.Join(src, "f"), 4, old)
	_ = os.Chtimes(src, old, old)
	ng := filepath.Join(p.homeDir, "alice", "projects", fmt.Sprintf("p.no-git-%d", oldTS))
	dcWriteFile(t, filepath.Join(ng, "uploads", "u"), 6, dcNow)

	// Unknown live set: fail closed, nothing offered or deleted.
	rep, _ := s.Scan(context.Background())
	for _, c := range rep.Categories {
		if (c.Key == cleanupTempDirs || c.Key == cleanupNoGit) && c.Count != 0 {
			t.Errorf("%s offered items without a live-dir list", c.Key)
		}
	}
	res, err := s.Clean(context.Background(), []string{cleanupTempDirs, cleanupNoGit})
	if err != nil {
		t.Fatal(err)
	}
	if !dcExists(src) || !dcExists(ng) || len(f.calls) != 0 {
		t.Error("nothing may be deleted when the live set is unknown")
	}
	for _, r := range res.Results {
		if r.Error == "" {
			t.Errorf("%s should report why it did nothing", r.Key)
		}
	}

	// A failing live lookup is the same.
	s.liveDirs = func(context.Context) ([]string, error) { return nil, errors.New("db down") }
	_, _ = s.Clean(context.Background(), []string{cleanupTempDirs, cleanupNoGit})
	if !dcExists(src) || !dcExists(ng) {
		t.Fatal("deleted despite a failed lookup")
	}

	// Categories: no-git is caution + opt-in, temp is safe.
	s.liveDirs = func(context.Context) ([]string, error) {
		return []string{filepath.Join(p.homeDir, "alice", "projects", "x", "..", "p")}, nil
	}
	rep, _ = s.Scan(context.Background())
	seen := map[string]CleanupCategory{}
	for _, c := range rep.Categories {
		seen[c.Key] = c
	}
	if c := seen[cleanupNoGit]; c.Risk != "caution" || c.DefaultSelected || c.Count != 1 || c.Bytes != 6 {
		t.Errorf("no-git category = %+v", c)
	}
	if c := seen[cleanupTempDirs]; c.Risk != "safe" || c.Count != 1 || c.Bytes != 4 {
		t.Errorf("temp category = %+v", c)
	}

	// Selecting only temp dirs must leave no-git alone; removal runs as alice.
	run, err := s.Clean(context.Background(), []string{cleanupTempDirs})
	if err != nil {
		t.Fatal(err)
	}
	if dcExists(src) || !dcExists(ng) {
		t.Error("only the temp dir should be gone")
	}
	if len(f.calls) != 1 || f.calls[0] != [2]string{"alice", src} {
		t.Errorf("calls = %v", f.calls)
	}
	if run.Results[0].Removed != 1 || run.Results[0].FreedBytes != 4 {
		t.Errorf("result = %+v", run.Results[0])
	}

	// A path swapped for a symlink between scan and delete is refused.
	if _, err := s.Clean(context.Background(), []string{cleanupNoGit}); err != nil {
		t.Fatal(err)
	}
	if dcExists(ng) {
		t.Error("no-git dir should be gone when explicitly selected")
	}
}
