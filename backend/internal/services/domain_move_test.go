package services

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestRetargetVhost(t *testing.T) {
	conf := `server_name shop.com;
root /home/old/domains/shop.com/public_html;
root "/home/old/domains/shop.com";
alias /home/old/domains/shop.com.au/public_html;
alias /home/old/projects/shop.com/dist;
fastcgi_pass unix:/run/php/php8.2-fpm-shop.com.sock;
ssl_certificate /etc/letsencrypt/live/shop.com/fullchain.pem;`
	want := strings.NewReplacer(
		"root /home/old/domains/shop.com/public_html", "root /home/new/domains/shop.com/public_html",
		`"/home/old/domains/shop.com"`, `"/home/new/domains/shop.com"`).Replace(conf)
	if got := retargetVhost(conf, "old", "new", "shop.com"); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	for in, want := range map[string]string{
		"/home/old/domains/shop.com/public_html/public": "/home/new/domains/shop.com/public_html/public",
		"/home/old/domains/shop.com.au/x":               "/home/old/domains/shop.com.au/x",
		"/srv/site":                                     "/srv/site", "": "",
	} {
		if got := retargetPath(in, "old", "new", "shop.com"); got != want {
			t.Errorf("retargetPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRelocateDomainDir(t *testing.T) {
	const welcome, site = "<h1>Welcome to your new website!</h1>", "<h1>my shop</h1>"
	put := func(base, user, body string) {
		t.Helper()
		dir := filepath.Join(base, user, "domains", "shop.com", "public_html")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	get := func(base, user string) string {
		b, _ := os.ReadFile(filepath.Join(base, user, "domains", "shop.com", "public_html", "index.html"))
		return string(b)
	}
	now := time.Unix(1700000000, 0)
	for _, c := range []struct {
		name, old, new string // page content, "" = no folder
		wantNew        string
		wantOld        string
		wantAside      string
	}{
		{"nothing at the target", site, "", site, "", ""},
		{"welcome page at the target", site, welcome, site, "", welcome},
		{"a real site at the target is kept aside", site, "other", site, "", "other"},
		{"only the target has the real site", welcome, site, site, welcome, ""},
		{"both only have the welcome page", welcome, welcome, welcome, "", welcome},
		{"no source folder", "", site, site, "", ""},
	} {
		base := filepath.ToSlash(t.TempDir())
		if c.old != "" {
			put(base, "old", c.old)
		}
		if c.new != "" {
			put(base, "new", c.new)
		}
		_, undo, err := relocateDomainDir(base, "old", "new", "shop.com", now)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if get(base, "new") != c.wantNew || get(base, "old") != c.wantOld {
			t.Errorf("%s: new=%q old=%q", c.name, get(base, "new"), get(base, "old"))
		}
		aside, _ := os.ReadFile(filepath.Join(base, "new", "domains", ".shop.com.before-move-1700000000", "public_html", "index.html"))
		if string(aside) != c.wantAside {
			t.Errorf("%s: kept aside %q, want %q", c.name, aside, c.wantAside)
		}
		undo()
		if get(base, "new") != c.new || get(base, "old") != c.old {
			t.Errorf("%s: undo left new=%q old=%q", c.name, get(base, "new"), get(base, "old"))
		}
	}
}

func TestRelocateDomainDir_RefusesLinks(t *testing.T) {
	base := filepath.ToSlash(t.TempDir())
	if err := os.MkdirAll(filepath.Join(base, "old", "domains", "shop.com"), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.MkdirAll(filepath.Join(base, "new"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(base, "new", "domains")); err != nil {
		t.Skip("symlinks not allowed here")
	}
	if _, _, err := relocateDomainDir(base, "old", "new", "shop.com", time.Now()); err == nil {
		t.Error("a linked domains folder was accepted")
	}
}

func TestCheckMove(t *testing.T) {
	db, cleanup := mongoTestDB(t)
	defer cleanup()
	ctx := context.Background()
	s := &DomainService{db: db}
	ins := func(col string, doc bson.M) {
		t.Helper()
		if _, err := db.Collection(col).InsertOne(ctx, doc); err != nil {
			t.Skipf("local mongo not writable: %v", err)
		}
	}
	ins(database.ColUsers, bson.M{"username": "new"})
	svcOld, svcNew := primitive.NewObjectID(), primitive.NewObjectID()
	ins(database.ColProjectServices, bson.M{"_id": svcOld, "name": "web", "user": "old", "primary_domain": "used.com", "alias_domains": bson.A{"alias.com"}})
	ins(database.ColProjectServices, bson.M{"_id": svcNew, "name": "web2", "user": "new", "primary_domain": "ready.com"})
	ins(database.ColApps, bson.M{"name": "api", "user": "old", "domain": "app.com"})

	for _, c := range []struct {
		d    models.Domain
		to   string
		want string // "" = allowed
	}{
		{models.Domain{Domain: "sub.free.com", User: "old"}, "new", ""},
		{models.Domain{Domain: "ready.com", User: "old"}, "new", ""},
		{models.Domain{Domain: "x.com", User: "old", ProxyServiceID: &svcNew}, "new", ""},
		{models.Domain{Domain: "x.com", User: "old", ProxyServiceID: &svcOld}, "new", "project service"},
		{models.Domain{Domain: "used.com", User: "old"}, "new", "project service"},
		{models.Domain{Domain: "alias.com", User: "old"}, "new", "project service"},
		{models.Domain{Domain: "app.com", User: "old"}, "new", "the app"},
		{models.Domain{Domain: "x.com", User: "new"}, "new", "already under"},
		{models.Domain{Domain: "x.com", User: "old"}, "ghost", "not found"},
		{models.Domain{Domain: "x.com", User: "old", DocumentRoot: "/home/old/laravel/public"}, "new", "document root"},
		{models.Domain{Domain: "x.com", User: "old", DocumentRoot: "/home/old/domains/x.com/public_html/public"}, "new", ""},
	} {
		d := c.d
		err := s.checkMove(ctx, &d, c.to)
		if c.want == "" && err != nil {
			t.Errorf("%s → %s refused: %v", d.Domain, c.to, err)
		}
		if c.want != "" && (!errors.Is(err, ErrDomainMoveBlocked) || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%s → %s: %v, want %q", d.Domain, c.to, err, c.want)
		}
	}

	vendor := WithCallerScope(ctx, &CallerScope{Role: "vendor_admin"})
	if _, _, err := s.MoveToAccount(vendor, primitive.NewObjectID().Hex(), "new"); !errors.Is(err, ErrDomainMoveBlocked) {
		t.Errorf("a vendor could start a move: %v", err)
	}
}
