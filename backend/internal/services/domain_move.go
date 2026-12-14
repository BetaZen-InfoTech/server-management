package services

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/constants"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/validator"
	"go.mongodb.org/mongo-driver/bson"
)

// Moving a domain or subdomain to another account. DNS, SSL and mail belong to the
// domain name and need no change; the files, the PHP user, the nginx document root,
// the FTP logins and the panel rows follow the account.

// ErrDomainMoveBlocked marks a refusal the caller can resolve; nothing was changed.
var ErrDomainMoveBlocked = errors.New("domain cannot be moved")

const homeBase = "/home"

// domainMoveMu keeps two moves from working on the same folders at once.
var domainMoveMu sync.Mutex

func domainDir(base, user, domain string) string {
	return base + "/" + user + "/domains/" + domain
}

// MoveToAccount gives a domain to another account. It returns the updated domain
// and notes about things that stay with the old account. On an error the files,
// PHP pool and nginx config are put back.
func (s *DomainService) MoveToAccount(ctx context.Context, id, newUser string) (*models.Domain, []string, error) {
	if scope := GetCallerScope(ctx); scope != nil && constants.IsTenantScoped(scope.Role) {
		return nil, nil, fmt.Errorf("%w: only the platform owner can move a domain between accounts", ErrDomainMoveBlocked)
	}
	newUser = strings.TrimSpace(newUser)
	if newUser == "" || !validator.IsSafeDNSName(newUser) {
		return nil, nil, fmt.Errorf("%w: invalid account name %q", ErrDomainMoveBlocked, newUser)
	}
	domainMoveMu.Lock()
	defer domainMoveMu.Unlock()

	d, err := s.GetByID(ctx, id)
	if err != nil {
		return nil, nil, fmt.Errorf("domain not found: %w", err)
	}
	oldUser := d.User
	if !validator.IsSafeDNSName(oldUser) || !validator.IsSafeDNSName(d.Domain) {
		return nil, nil, fmt.Errorf("%w: the stored account or domain name is not valid", ErrDomainMoveBlocked)
	}
	if err := s.checkMove(ctx, d, newUser); err != nil {
		return nil, nil, err
	}
	if err := ensureUser(ctx, newUser); err != nil {
		return nil, nil, fmt.Errorf("prepare account %s: %w", newUser, err)
	}

	// Every step that succeeds adds its own undo, run in reverse on a failure.
	var undo []func()
	fail := func(step string, err error) (*models.Domain, []string, error) {
		for i := len(undo) - 1; i >= 0; i-- {
			undo[i]()
		}
		return nil, nil, fmt.Errorf("%s: %w (the domain stays under %s)", step, err, oldUser)
	}

	// 1. Files.
	notes, undoFiles, err := relocateDomainDir(homeBase, oldUser, newUser, d.Domain, time.Now())
	if err != nil {
		return fail("move the files", err)
	}
	undo = append(undo, func() {
		undoFiles()
		if _, err := os.Stat(domainDir(homeBase, oldUser, d.Domain)); err == nil {
			_ = agent.EnsureWebPerms(ctx, oldUser, d.Domain)
		}
	})
	if err := agent.CreateDomainDirectory(ctx, newUser, d.Domain); err != nil {
		return fail("set file ownership", err)
	}

	// 2. PHP runs as the account, so the pool must change with it.
	if d.PHPVersion != "" {
		if _, err := os.Stat(fmt.Sprintf("/etc/php/%s/fpm/pool.d/%s.conf", d.PHPVersion, d.Domain)); err == nil {
			undo = append(undo, func() { _ = agent.CreatePHPPool(ctx, d.Domain, oldUser, d.PHPVersion) })
			if err := agent.CreatePHPPool(ctx, d.Domain, newUser, d.PHPVersion); err != nil {
				return fail("switch the PHP user", err)
			}
		}
	}

	// 3. nginx: only the folder inside the existing config changes, so SSL,
	// maintenance mode, app proxies and hand-made edits are kept.
	vhost := "/etc/nginx/sites-available/" + d.Domain
	if old, err := os.ReadFile(vhost); err == nil {
		if next := retargetVhost(string(old), oldUser, newUser, d.Domain); next != string(old) {
			undo = append(undo, func() {
				_ = os.WriteFile(vhost, old, 0o644)
				_ = agent.ReloadNginx(ctx)
			})
			if err := os.WriteFile(vhost, []byte(next), 0o644); err != nil {
				return fail("update the nginx config", err)
			}
			if err := agent.ReloadNginx(ctx); err != nil {
				return fail("reload nginx", err)
			}
		}
	}

	// 4. The domain row decides who sees the domain, its DNS, SSL and mailboxes.
	newRoot := retargetPath(d.DocumentRoot, oldUser, newUser, d.Domain)
	res, err := s.db.Collection(database.ColDomains).UpdateOne(ctx,
		bson.M{"_id": d.ID, "user": oldUser},
		bson.M{"$set": bson.M{"user": newUser, "document_root": newRoot, "updated_at": time.Now()}})
	if err != nil {
		return fail("save the new account", err)
	}
	if res.MatchedCount == 0 {
		return fail("save the new account", fmt.Errorf("the domain was changed by someone else meanwhile"))
	}
	d.User, d.DocumentRoot = newUser, newRoot

	// 5. The domain has moved; what follows only adds notes when it fails.
	notes = append(notes, s.moveDomainExtras(ctx, d, oldUser, newUser)...)
	return d, notes, nil
}

// checkMove refuses a move that would break something or leave it half-owned.
func (s *DomainService) checkMove(ctx context.Context, d *models.Domain, newUser string) error {
	blocked := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", ErrDomainMoveBlocked, fmt.Sprintf(format, a...))
	}
	if d.User == newUser {
		return blocked("%s is already under %s", d.Domain, newUser)
	}
	n, err := s.db.Collection(database.ColUsers).CountDocuments(ctx, bson.M{"username": newUser})
	if err != nil {
		return err
	}
	if n == 0 {
		return blocked("account %q not found", newUser)
	}
	// A document root in another folder of the old account would keep serving the
	// old account's files.
	if r := d.DocumentRoot; r != "" && retargetPath(r, d.User, newUser, d.Domain) == r &&
		strings.HasPrefix(r+"/", homeBase+"/"+d.User+"/") {
		return blocked("its document root is %s, in another folder of %s. Reset the document root first", r, d.User)
	}

	// Apps and services run as their own account. They are fine when that is
	// already the new account, which is the usual reason for a move.
	cur, err := s.db.Collection(database.ColApps).Find(ctx, bson.M{"domain": d.Domain})
	if err != nil {
		return err
	}
	var apps []models.App
	if err := cur.All(ctx, &apps); err != nil {
		return err
	}
	for _, a := range apps {
		if a.User != newUser {
			return blocked("the app %q of %s runs on it. Remove the app or give it another domain first", a.Name, a.User)
		}
	}
	or := bson.A{bson.M{"primary_domain": d.Domain}, bson.M{"alias_domains": d.Domain}}
	if d.ProxyServiceID != nil && !d.ProxyServiceID.IsZero() {
		or = append(or, bson.M{"_id": *d.ProxyServiceID})
	}
	cur, err = s.db.Collection(database.ColProjectServices).Find(ctx, bson.M{"$or": or})
	if err != nil {
		return err
	}
	var svcs []models.ProjectService
	if err := cur.All(ctx, &svcs); err != nil {
		return err
	}
	for _, sv := range svcs {
		if sv.User != newUser {
			return blocked("the project service %q of %s uses it. Unlink it there first", sv.Name, sv.User)
		}
	}
	return nil
}

// moveDomainExtras updates the FTP logins and WordPress rows and reports what
// stays behind.
func (s *DomainService) moveDomainExtras(ctx context.Context, d *models.Domain, oldUser, newUser string) []string {
	var notes []string
	now := time.Now()

	var ftps []models.FTPAccount
	cur, err := s.db.Collection(database.ColFTPAccounts).Find(ctx, bson.M{"domain": d.Domain})
	if err == nil {
		err = cur.All(ctx, &ftps)
	}
	if err != nil {
		notes = append(notes, "The FTP logins could not be read and may still belong to "+oldUser+": "+err.Error())
	}
	moved := 0
	for _, f := range ftps {
		home := retargetPath(f.HomeDir, oldUser, newUser, d.Domain)
		// The old account knows the old password, so it must stop working.
		err := agent.UpdateFTPPassword(ctx, f.Username, generateRandomPassword(20))
		if err == nil {
			err = agent.SetFTPHome(ctx, f.Username, home)
		}
		if err != nil {
			notes = append(notes, fmt.Sprintf("FTP login %s was not updated; reset or delete it: %v", f.Username, err))
			continue
		}
		moved++
		_, _ = s.db.Collection(database.ColFTPAccounts).UpdateByID(ctx, f.ID,
			bson.M{"$set": bson.M{"user": newUser, "home_dir": home, "updated_at": now}})
	}
	if moved > 0 {
		notes = append(notes, fmt.Sprintf("%d FTP login(s) moved with a new password; set your own under FTP Accounts", moved))
	}

	if _, err := s.db.Collection(database.ColWordPress).UpdateMany(ctx, bson.M{"domain": d.Domain},
		bson.M{"$set": bson.M{"user": newUser, "updated_at": now}}); err != nil {
		notes = append(notes, "The WordPress entry still shows "+oldUser+": "+err.Error())
	}
	// Open guest links were made by the old account and still reach the mailboxes.
	if _, err := s.db.Collection(database.ColGuestLinks).UpdateMany(ctx,
		bson.M{"domain": d.Domain, "status": bson.M{"$in": bson.A{models.GuestLinkStatusPending, models.GuestLinkStatusActive}}},
		bson.M{"$set": bson.M{"status": models.GuestLinkStatusRevoked}}); err != nil {
		notes = append(notes, "Open guest links could not be closed: "+err.Error())
	}
	if n, _ := s.db.Collection(database.ColCronJobs).CountDocuments(ctx, bson.M{"domain": d.Domain, "user": oldUser}); n > 0 {
		notes = append(notes, fmt.Sprintf("%d cron job(s) still run as %s with the old folder; update them under Cron Jobs", n, oldUser))
	}
	if n, _ := s.db.Collection(database.ColDatabases).CountDocuments(ctx, bson.M{"domain": d.Domain, "owner": oldUser}); n > 0 {
		notes = append(notes, fmt.Sprintf("%d database(s) of this domain keep working and stay visible to %s as well", n, oldUser))
	}
	if n, _ := s.db.Collection(database.ColMailboxes).CountDocuments(ctx, bson.M{"domain": d.Domain}); n > 0 {
		notes = append(notes, fmt.Sprintf("%d mailbox(es) moved too; their passwords are unchanged", n))
	}
	return notes
}

// retargetPath changes a path inside the domain's folder from the old account to
// the new one. Any other path is returned unchanged.
func retargetPath(p, oldUser, newUser, domain string) string {
	from, to := domainDir(homeBase, oldUser, domain), domainDir(homeBase, newUser, domain)
	if p == from || strings.HasPrefix(p, from+"/") {
		return to + strings.TrimPrefix(p, from)
	}
	return p
}

// retargetVhost does the same for every mention in an nginx config. The character
// after the folder is checked so "shop.com" does not match "shop.com.au".
func retargetVhost(conf, oldUser, newUser, domain string) string {
	re := regexp.MustCompile(regexp.QuoteMeta(domainDir(homeBase, oldUser, domain)) + `([/;"'\s]|$)`)
	return re.ReplaceAllString(conf, strings.ReplaceAll(domainDir(homeBase, newUser, domain), "$", "$$")+"${1}")
}

// relocateDomainDir moves <base>/<old>/domains/<domain> to the new account. A
// folder already there is never overwritten: it is renamed and kept, or, when the
// old account only has the default Welcome page, it is used as it is (the site was
// uploaded there before). The returned function undoes the change.
func relocateDomainDir(base, oldUser, newUser, domain string, now time.Time) ([]string, func(), error) {
	none := func() {}
	src, dst := domainDir(base, oldUser, domain), domainDir(base, newUser, domain)
	for _, dir := range []string{filepath.Dir(src), filepath.Dir(dst), src, dst} {
		// The accounts own these folders; a link could point root's move anywhere.
		if fi, err := os.Lstat(dir); err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir()) {
			return nil, none, fmt.Errorf("%s is not a normal folder", dir)
		} else if err != nil && !os.IsNotExist(err) {
			return nil, none, err
		}
	}
	if _, err := os.Lstat(src); os.IsNotExist(err) {
		return []string{"The old account had no files for this domain"}, none, nil
	}
	dstExists := false
	if _, err := os.Lstat(dst); err == nil {
		dstExists = true
	}
	if dstExists && onlyWelcomePage(src) && !onlyWelcomePage(dst) {
		return []string{fmt.Sprintf("%s already had files for this domain, so those are used now", newUser)}, none, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return nil, none, err
	}
	var notes []string
	aside := ""
	if dstExists {
		aside = filepath.Join(filepath.Dir(dst), fmt.Sprintf(".%s.before-move-%d", domain, now.Unix()))
		if err := os.Rename(dst, aside); err != nil {
			return nil, none, err
		}
		if !onlyWelcomePage(aside) {
			notes = append(notes, fmt.Sprintf("%s already had a folder for this domain; it is kept as %s", newUser, filepath.ToSlash(aside)))
		}
	}
	undo := func() {
		if aside != "" {
			_ = os.Rename(aside, dst)
		}
	}
	if err := os.Rename(src, dst); err != nil {
		undo()
		return nil, none, err
	}
	return notes, func() { _ = os.Rename(dst, src); undo() }, nil
}

var errHasContent = errors.New("has content")

// onlyWelcomePage reports whether a domain folder holds nothing but the panel's
// default page. When in doubt (unreadable) it says no.
func onlyWelcomePage(dir string) bool {
	err := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return nil
		}
		if rel, _ := filepath.Rel(dir, p); filepath.ToSlash(rel) == "public_html/index.html" && e.Type().IsRegular() {
			if fi, err := e.Info(); err == nil && fi.Size() < 256<<10 {
				if b, err := os.ReadFile(p); err == nil && strings.Contains(string(b), "Welcome to your new website") {
					return nil
				}
			}
		}
		return errHasContent
	})
	return err == nil
}
