package services

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
)

func TestSystemdUnitMissing(t *testing.T) {
	old := systemdUnitDir
	systemdUnitDir = t.TempDir()
	defer func() { systemdUnitDir = old }()

	if !systemdUnitMissing("sp-proj-bizenly-platform-web-storefront") {
		t.Fatal("unit without a .service file must be reported missing")
	}
	if err := os.WriteFile(filepath.Join(systemdUnitDir, "sp-proj-a-b.service"), []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if systemdUnitMissing("sp-proj-a-b") {
		t.Fatal("installed unit reported missing")
	}
	if systemdUnitMissing("") {
		t.Fatal("a service without a unit name has nothing to be missing")
	}
}

// The reported bug: a project migrated while service #84 was at "Build".
func TestCloseMigratedDeployment_InFlight(t *testing.T) {
	now := time.Now()
	// Built through normaliseDoc's unwrapEJSON so the test sees the same
	// container types (bson.M inside []any) a real mongoexport row produces.
	doc := unwrapEJSON(map[string]any{
		"status": "running", "finished_at": nil, "progress": 40.0,
		"steps": []any{
			map[string]any{"name": "Install dependencies", "status": "completed"},
			map[string]any{"name": "Build", "status": "in_progress"},
			map[string]any{"name": "Restart service", "status": "pending"},
		},
	}).(bson.M)
	if !closeMigratedDeployment(doc, now) {
		t.Fatal("in-flight deployment was not closed")
	}
	if doc["status"] != "error" || doc["finished_at"] != now || doc["error_msg"] == "" {
		t.Fatalf("row still looks live: %v", doc)
	}
	var got []string
	for _, s := range doc["steps"].([]any) {
		got = append(got, s.(bson.M)["status"].(string))
	}
	if got[0] != "completed" || got[1] != "failed" || got[2] != "pending" {
		t.Fatalf("step statuses = %v", got)
	}
}

func TestCloseMigratedDeployment_LeavesFinishedRows(t *testing.T) {
	for name, doc := range map[string]bson.M{
		"success":            {"status": "success", "finished_at": time.Now()},
		"error":              {"status": "error", "finished_at": time.Now()},
		"old-format success": {"status": "running", "finished_at": time.Now()},
	} {
		before := doc["status"]
		if closeMigratedDeployment(doc, time.Now()) || doc["status"] != before {
			t.Errorf("%s: finished row was rewritten to %v", name, doc["status"])
		}
	}
	if !closeMigratedDeployment(bson.M{"status": "running"}, time.Now()) {
		t.Error("row without steps / finished_at must be closed too")
	}
}

func TestCloseMigratedServiceStatus(t *testing.T) {
	for _, st := range []string{"deploying", "pending", "queue-full", "restarting"} {
		doc := bson.M{"status": st}
		if !closeMigratedServiceStatus(doc) || doc["status"] != "error" {
			t.Errorf("%s → %v, want error", st, doc["status"])
		}
	}
	// "stopped" is operator intent and makes recovery skip the service;
	// "needs_env_vars" decides whether recovery starts it.
	for _, st := range []string{"running", "stopped", "needs_env_vars", "failed", "error", ""} {
		doc := bson.M{"status": st}
		if closeMigratedServiceStatus(doc) || doc["status"] != st {
			t.Errorf("%q must be left alone, got %v", st, doc["status"])
		}
	}
}

func TestSettledServiceStatus(t *testing.T) {
	backend := func(status string, missing ...string) *models.ProjectService {
		return &models.ProjectService{Role: "backend", SystemdUnit: "u", Status: status, MissingEnvKeys: missing}
	}
	cases := []struct {
		name        string
		svc         *models.ProjectService
		unitMissing bool
		starts      bool
		want        string
		wantStarted bool
	}{
		{"unit missing", backend("deploying"), true, true, "error", false},
		{"unit comes up", backend("pending"), false, true, "running", true},
		{"unit fails", backend("restarting"), false, false, "error", true},
		{"env still missing is not started", backend("pending", "DB_URL"), false, true, "needs_env_vars", false},
		{"static mid-build", &models.ProjectService{Role: "frontend", Status: "deploying"}, false, true, "error", false},
		{"static only queued", &models.ProjectService{Role: "frontend", Status: "pending"}, false, true, "running", false},
	}
	for _, tc := range cases {
		started := false
		got := settledServiceStatus(tc.svc, tc.unitMissing, func() bool { started = true; return tc.starts })
		if got != tc.want || started != tc.wantStarted {
			t.Errorf("%s: got %q (started=%v), want %q (started=%v)", tc.name, got, started, tc.want, tc.wantStarted)
		}
	}
}

func TestProjectServiceWorkDir(t *testing.T) {
	shared := &models.Project{ProjectDir: "/home/u/projects/p"}
	legacy := &models.Project{}
	spa := &models.ProjectService{Role: "frontend", GitSubpath: "apps/web",
		InstallDir: "/home/u/projects/p/apps/web", BuildDir: "/home/u/projects/p/apps/web/dist"}
	// The migration used build_dir here: "cd …/dist" on a server where dist was
	// deliberately not copied.
	if got := projectServiceWorkDir(spa, shared); got != spa.InstallDir {
		t.Errorf("shared clone SPA: %s", got)
	}
	if got := projectServiceWorkDir(spa, nil); got != spa.InstallDir {
		t.Errorf("SPA without project row: %s", got)
	}
	api := &models.ProjectService{Role: "backend", GitSubpath: "api", InstallDir: "/home/u/p", BuildDir: "/home/u/p/api"}
	if got := filepath.ToSlash(projectServiceWorkDir(api, legacy)); got != "/home/u/p/api" {
		t.Errorf("legacy layout: %s", got)
	}
	if got := projectServiceWorkDir(api, nil); got != "/home/u/p/api" {
		t.Errorf("backend without project row: %s", got)
	}
}

func TestProjectServiceUnitEnv(t *testing.T) {
	svc := &models.ProjectService{Port: 3608, EnvVars: map[string]string{"PORT": "9", "A": "b"}}
	env := projectServiceUnitEnv(svc, "/n/20/bin")
	if env["PORT"] != "3608" || env["A"] != "b" || env["PATH"][:9] != "/n/20/bin" {
		t.Fatalf("env = %v", env)
	}
	if svc.EnvVars["PORT"] != "9" || len(svc.EnvVars) != 2 {
		t.Fatal("stored env vars were modified")
	}
}

func TestRemoveStaleGitLocks(t *testing.T) {
	repo := t.TempDir()
	git := filepath.Join(repo, ".git")
	if err := os.Mkdir(git, 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	write := func(name string, age time.Duration) {
		p := filepath.Join(git, name)
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	write("index.lock", time.Hour)     // abandoned
	write("shallow.lock", time.Minute) // may belong to a live git
	write("index", time.Hour)          // not a lock
	if got := removeStaleGitLocks(repo, now); len(got) != 1 || got[0] != "index.lock" {
		t.Fatalf("removed = %v, want only index.lock", got)
	}
	for _, keep := range []string{"shallow.lock", "index"} {
		if _, err := os.Stat(filepath.Join(git, keep)); err != nil {
			t.Errorf("%s must be kept: %v", keep, err)
		}
	}
}
