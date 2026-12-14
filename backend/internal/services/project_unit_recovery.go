package services

// Recovery of Deploy Software services whose systemd unit, deploy status or
// deployment row does not match what is actually on this box.
//
// All of it traces back to one fact: a deploy lives in the memory of the panel
// process running it, while its progress is written to Mongo. Copy that Mongo
// state to another server (a migration) or kill the process (a panel restart)
// and the rows say "Deploying… 40%" with nothing behind them. The unit file
// lives in /etc/systemd/system, which a migration does not copy, so a service
// whose rebuild has not finished on the new server has no unit at all and
// `systemctl start` answers "Unit … not found". (v3.1.305)

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// systemdUnitDir is a variable only so tests can point it at a temp dir.
var systemdUnitDir = "/etc/systemd/system"

// systemdUnitMissing reports whether a named unit has no .service file on this
// box. Only a definite "does not exist" counts; any other stat error leaves the
// caller on its normal path.
func systemdUnitMissing(unit string) bool {
	if unit == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(systemdUnitDir, unit+".service"))
	return os.IsNotExist(err)
}

// inFlightServiceStatuses are the service statuses that promise "a worker in
// this process is about to change me".
var inFlightServiceStatuses = []string{"deploying", "pending", "queue-full", "restarting"}

func isInFlightServiceStatus(status string) bool {
	for _, s := range inFlightServiceStatuses {
		if s == status {
			return true
		}
	}
	return false
}

// projectServiceWorkDir is where a service's install / build / start commands
// run. Shared-clone projects store the app directory itself in install_dir;
// legacy ones store the repo root and need git_subpath joined on. build_dir is
// NOT the same thing: for a static frontend it is the build OUTPUT (…/dist).
func projectServiceWorkDir(svc *models.ProjectService, proj *models.Project) string {
	if proj == nil {
		if svc.Role == "backend" && svc.BuildDir != "" {
			return svc.BuildDir
		}
		return svc.InstallDir
	}
	if proj.ProjectDir == "" {
		return serviceWorkDir(svc.InstallDir, svc.GitSubpath)
	}
	return svc.InstallDir
}

// projectServiceUnitEnv is the environment baked into a service's unit.
func projectServiceUnitEnv(svc *models.ProjectService, runtimeBinDir string) map[string]string {
	env := map[string]string{}
	for k, v := range svc.EnvVars {
		env[k] = v
	}
	if svc.Port > 0 {
		env["PORT"] = fmt.Sprintf("%d", svc.Port)
	}
	if runtimeBinDir != "" {
		env["PATH"] = runtimeBinDir + ":/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin"
	}
	return env
}

// installProjectServiceUnit writes a service's unit from its stored config and
// (re)starts it.
func installProjectServiceUnit(ctx context.Context, svc *models.ProjectService, workDir, runtimeBinDir string) error {
	startCmd := renderStartCmd(svc.StartCmd, svc.Port)
	if strings.TrimSpace(startCmd) == "" {
		return fmt.Errorf("service has no start command configured")
	}
	return agent.CreateSystemdUnit(ctx, svc.SystemdUnit, svc.User, workDir, startCmd,
		projectServiceUnitEnv(svc, runtimeBinDir))
}

// queueUninstalledService handles Start / Restart / Run on a service that has
// no unit on this server. Writing the unit and starting it would not be enough:
// a service that never got its unit here usually has no node_modules / venv
// either (a migration leaves those behind), so it would crash-loop. Queue the
// full install → build → unit → start → health-check deploy instead; its
// progress shows in the drawer like any other deploy.
func (s *ProjectService) queueUninstalledService(ctx context.Context, svc *models.ProjectService) (string, error) {
	proj, err := s.loadProject(ctx, svc.ProjectID)
	if err != nil {
		return "", fmt.Errorf("load project: %w", err)
	}
	if svc.Status == "deploying" || svc.Status == "pending" {
		// Trust the status only while this process really holds the project's
		// deploy lock; otherwise it is a leftover and a deploy is needed.
		mu := s.projDeployMutex(proj.ID.Hex())
		if !mu.TryLock() {
			return fmt.Sprintf("%s is already being deployed on this server — it starts by itself when the deploy finishes", svc.Name), nil
		}
		mu.Unlock()
	}
	s.setServiceStatus(ctx, svc.ID, "pending")
	s.enqueue(svc.ID, "manual", s.serviceSourcePresent(svc, proj))
	return fmt.Sprintf("%s is not installed on this server yet — deploying it now", svc.Name), nil
}

// serviceSourcePresent reports whether the service's source is on disk, i.e.
// whether a deploy may skip the git pull.
func (s *ProjectService) serviceSourcePresent(svc *models.ProjectService, proj *models.Project) bool {
	st, err := os.Stat(projectServiceWorkDir(svc, proj))
	return err == nil && st.IsDir()
}

func (s *ProjectService) setServiceStatus(ctx context.Context, id primitive.ObjectID, status string) {
	s.db.Collection(database.ColProjectServices).UpdateOne(ctx, bson.M{"_id": id},
		bson.M{"$set": bson.M{"status": status, "updated_at": time.Now()}})
}

// deployUninstalledServices deploys, one after another in the given order, the
// services of one project that have no unit on this server. Blocking: callers
// on a request run it in a goroutine. Each service is re-checked at its turn,
// so overlapping calls do not deploy anything twice.
func (s *ProjectService) deployUninstalledServices(projectID primitive.ObjectID, ids []primitive.ObjectID) {
	if len(ids) == 0 {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Str("project_id", projectID.Hex()).Msg("deploy of uninstalled services panicked")
		}
	}()
	mu := s.projDeployMutex(projectID.Hex())
	mu.Lock()
	defer mu.Unlock()
	proj, err := s.loadProject(context.Background(), projectID)
	if err != nil {
		log.Error().Err(err).Str("project_id", projectID.Hex()).Msg("deploy of uninstalled services: load project failed")
		return
	}
	for _, id := range ids {
		svc, err := s.GetService(context.Background(), id.Hex())
		if err != nil {
			continue
		}
		if !systemdUnitMissing(svc.SystemdUnit) {
			if svc.Status == "pending" {
				// Deployed by an overlapping call while this one waited.
				s.setServiceStatus(context.Background(), id, "running")
			}
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), projectDeployBudget)
		s.runDeployLocked(ctx, deployJob{serviceID: id, trigger: "manual", skipPull: s.serviceSourcePresent(svc, proj)}, svc, proj)
		cancel()
	}
}

// staleGitLockAge is how old a git lock file must be before it is considered
// abandoned. Comfortably above the 5-minute cap on every git command the panel
// runs.
const staleGitLockAge = 15 * time.Minute

// removeStaleGitLocks deletes lock files left by a git process that no longer
// exists: one killed mid-reset, or one that was running on the OLD server when
// a migration archived the clone. Git refuses every later fetch / reset while
// they are present. Callers hold the clone's git lock.
func removeStaleGitLocks(repoDir string, now time.Time) []string {
	var removed []string
	for _, name := range []string{"index.lock", "shallow.lock", "HEAD.lock", "config.lock"} {
		p := filepath.Join(repoDir, ".git", name)
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() || now.Sub(st.ModTime()) < staleGitLockAge {
			continue
		}
		if os.Remove(p) == nil {
			removed = append(removed, name)
		}
	}
	return removed
}

const (
	migratedDeployMsg  = "This deploy was still running on the old server when the project was migrated, so it never finished. The migration rebuilds the service on this server; if it is not running afterwards, click Deploy."
	restartedDeployMsg = "The panel restarted while this deploy was running, so it never finished. Click Deploy to run it again."
)

// closeMigratedServiceStatus rewrites an in-flight status on a project_services
// row copied from another server. Returns true when it changed the row.
func closeMigratedServiceStatus(doc bson.M) bool {
	status, _ := doc["status"].(string)
	if !isInFlightServiceStatus(status) {
		return false
	}
	doc["status"] = "error"
	return true
}

// closeMigratedDeployment turns a copied project_deployments row that was still
// running on the source into a finished, failed one. Nothing on this server
// would ever finish it. (A row with status "running" AND finished_at set is an
// old-format success and is left alone.)
func closeMigratedDeployment(doc bson.M, now time.Time) bool {
	if status, _ := doc["status"].(string); status != "running" || doc["finished_at"] != nil {
		return false
	}
	doc["status"] = "error"
	doc["finished_at"] = now
	doc["error_msg"] = migratedDeployMsg
	steps, _ := doc["steps"].([]any)
	for _, raw := range steps {
		step, ok := raw.(bson.M)
		if !ok || step["status"] != "in_progress" {
			continue
		}
		step["status"] = "failed"
		step["completed_at"] = now
		step["error"] = migratedDeployMsg
	}
	return true
}

// RecoverStaleDeploymentsOnBoot closes every deploy that was in flight when the
// panel process died. The deploy queue is in memory, so after a restart no
// "running" deployment and no "deploying"/"pending" service can be live.
//
// MUST run before anything that can start a deploy (HTTP listener, resumed
// transfers); otherwise it would close a live one.
func (s *ProjectService) RecoverStaleDeploymentsOnBoot(ctx context.Context) {
	now := time.Now()
	deps := s.db.Collection(database.ColProjectDeployments)
	stale := bson.M{"status": "running", "finished_at": nil}
	// Steps first, in their own update: rows without a steps array would make
	// an arrayFilters update fail as a whole.
	deps.UpdateMany(ctx,
		bson.M{"status": "running", "finished_at": nil, "steps.status": "in_progress"},
		bson.M{"$set": bson.M{
			"steps.$[s].status":       "failed",
			"steps.$[s].completed_at": now,
			"steps.$[s].error":        restartedDeployMsg,
		}},
		options.Update().SetArrayFilters(options.ArrayFilters{Filters: []interface{}{bson.M{"s.status": "in_progress"}}}))
	res, err := deps.UpdateMany(ctx, stale, bson.M{"$set": bson.M{
		"status": "error", "finished_at": now, "error_msg": restartedDeployMsg,
	}})
	if err != nil {
		log.Warn().Err(err).Msg("stale deploy recovery: closing deployments failed")
	}

	cur, err := s.db.Collection(database.ColProjectServices).Find(ctx, bson.M{"status": bson.M{"$in": inFlightServiceStatuses}})
	if err != nil {
		log.Warn().Err(err).Msg("stale deploy recovery: listing services failed")
		return
	}
	var svcs []models.ProjectService
	if err := cur.All(ctx, &svcs); err != nil {
		log.Warn().Err(err).Msg("stale deploy recovery: decoding services failed")
		return
	}
	for i := range svcs {
		svc := &svcs[i]
		next := settledServiceStatus(svc, systemdUnitMissing(svc.SystemdUnit), func() bool {
			return reconcileUnit(ctx, svc.SystemdUnit)
		})
		s.setServiceStatus(ctx, svc.ID, next)
	}
	closed := int64(0)
	if res != nil {
		closed = res.ModifiedCount
	}
	if closed > 0 || len(svcs) > 0 {
		log.Info().Int64("deployments", closed).Int("services", len(svcs)).Msg("closed deploys interrupted by the last panel shutdown")
	}
}

// settledServiceStatus decides what an interrupted service really is now.
// startUnit brings the installed unit up and reports whether it is active.
func settledServiceStatus(svc *models.ProjectService, unitMissing bool, startUnit func() bool) string {
	if svc.Role != "backend" {
		if svc.Status == "deploying" {
			return "error" // the static output may be half-written
		}
		return "running" // still queued: the previous build is untouched
	}
	if unitMissing || svc.SystemdUnit == "" {
		return "error"
	}
	if len(svc.MissingEnvKeys) > 0 {
		return "needs_env_vars"
	}
	if startUnit() {
		return "running"
	}
	return "error"
}
