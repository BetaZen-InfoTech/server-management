package services

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
)

func TestSelectAppDomains(t *testing.T) {
	got := selectAppDomains([]models.ProjectService{
		{Name: "api", Role: "backend", PrimaryDomain: "both.com", Port: 3001},
		{Name: "web", Role: "frontend", PrimaryDomain: "both.com"},
		{Name: "site", Role: "static", PrimaryDomain: "static.com"},
		{Name: "app", Role: "backend", PrimaryDomain: "app.com", Port: 3002},
		{Name: "noport", Role: "backend", PrimaryDomain: "noport.com"},
		{Name: "worker", Role: "worker", PrimaryDomain: "worker.com", Port: 3003},
		{Name: "nodomain", Role: "frontend"},
	})
	want := map[string]string{"both.com": "web", "static.com": "site", "app.com": "app"}
	if len(got) != len(want) {
		t.Errorf("got %d domains, want %d: %v", len(got), len(want), got)
	}
	for d, n := range want {
		if got[d].Name != n {
			t.Errorf("%s -> %q, want %q", d, got[d].Name, n)
		}
	}
}

// Only the plain public_html config a transfer writes is replaced.
func TestServiceVhostNeedsHeal(t *testing.T) {
	avail, enabled := t.TempDir(), t.TempDir()
	const php = "    location ~ \\.php$ { fastcgi_pass unix:/run/php/x.sock; }\n"
	for _, c := range []struct {
		name, body, buildDir string
		enabled, want        bool
	}{
		{"default-static", "root /home/u/domains/d/public_html;\n" + php, "/home/u/p/dist", true, true},
		{"default-backend", "root /home/u/domains/d/public_html;\n" + php, "", true, true},
		{"proxied", "location / { proxy_pass http://127.0.0.1:3000; }", "", true, false},
		{"built", "location / { root /home/u/p/dist; }", "/home/u/p/dist", true, false},
		{"docroot-set-by-hand", "root /home/u/p/dist;\n" + php, "/home/u/p/dist", true, false},
		{"maintenance", "# MAINTENANCE MODE START\n" + php, "", true, false},
		{"suspended", "root /var/www/sp-suspended;", "", true, false},
		{"switched-off", "root /home/u/domains/d/public_html;\n" + php, "", false, false},
	} {
		if err := os.WriteFile(filepath.Join(avail, c.name), []byte(c.body), 0o644); err != nil {
			t.Fatal(err)
		}
		if c.enabled {
			if err := os.WriteFile(filepath.Join(enabled, c.name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if got := serviceVhostNeedsHeal(avail, enabled, c.name, c.buildDir, true); got != c.want {
			t.Errorf("%s = %v, want %v", c.name, got, c.want)
		}
	}
	if !serviceVhostNeedsHeal(avail, enabled, "gone", "", true) || serviceVhostNeedsHeal(avail, enabled, "gone", "", false) {
		t.Error("a domain without any config is repaired only when asked for")
	}
}

// TestStaticServeMissingIndex locks the v3.1.284 guard: a pure static serve
// (root set, nothing proxied) whose build_dir has no index.html must be flagged
// as missing-build (so the reconcile skips it instead of building a 500-ing
// vhost), while a present index.html or any proxy clears the flag.
func TestStaticServeMissingIndex(t *testing.T) {
	// Case 1: build_dir exists but has no index.html → needs build.
	empty := t.TempDir()
	if !staticServeMissingIndex(empty, false) {
		t.Errorf("empty build_dir (no index.html) should be reported as missing-build")
	}

	// Case 2: build_dir with an index.html → ready to serve.
	built := t.TempDir()
	if err := os.WriteFile(filepath.Join(built, "index.html"), []byte("<!doctype html>"), 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}
	if staticServeMissingIndex(built, false) {
		t.Errorf("build_dir WITH index.html must not be flagged as missing-build")
	}

	// Case 3: no root at all → not a static serve, not flagged.
	if staticServeMissingIndex("", false) {
		t.Errorf("empty root must not be flagged (nothing to static-serve)")
	}

	// Case 4: anything proxied → the site works via proxy, so even a missing
	// index must not be flagged (don't block a mixed static+proxy vhost).
	if staticServeMissingIndex(empty, true) {
		t.Errorf("a proxied spec must not be flagged as missing static build")
	}
}
