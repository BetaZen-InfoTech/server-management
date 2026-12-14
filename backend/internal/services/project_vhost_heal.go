package services

import (
	"context"
	"errors"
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

// A server transfer first gives every domain the plain public_html config, and
// only later points app domains at their app. When that second step is missed,
// the app can be deployed, running and healthy while visitors still see the
// "Welcome to your new website!" page. The functions here notice that state and
// put the domain back on its app: after each deploy, after a transfer and at
// panel start.

const (
	nginxAvailableDir = "/etc/nginx/sites-available"
	nginxEnabledDir   = "/etc/nginx/sites-enabled"
)

// vhostIgnoresApp reports whether a vhost is the plain public_html config, which
// serves neither an app port nor the app's build folder. Anything else, such as a
// suspended or maintenance page or a config someone wrote by hand, is left alone.
func vhostIgnoresApp(body, buildDir string) bool {
	if !strings.Contains(body, "fastcgi_pass") ||
		strings.Contains(body, "proxy_pass") ||
		strings.Contains(body, "MAINTENANCE MODE") {
		return false
	}
	return buildDir == "" || !strings.Contains(body, "root "+strings.TrimSuffix(buildDir, "/")+";")
}

// serviceVhostNeedsHeal looks at the config nginx really uses for a domain.
// A domain whose config exists but is not enabled was switched off on purpose.
// One with no config at all counts only when the caller asks for it.
func serviceVhostNeedsHeal(availDir, enabledDir, domain, buildDir string, healMissing bool) bool {
	body, err := os.ReadFile(filepath.Join(availDir, domain))
	if err != nil {
		return healMissing && errors.Is(err, os.ErrNotExist)
	}
	if _, err := os.Lstat(filepath.Join(enabledDir, domain)); err != nil {
		return false
	}
	return vhostIgnoresApp(string(body), buildDir)
}

// rebuildVhostOrRestore rewrites a service's vhost and puts the previous config
// back if that fails, because the writer removes the file when nginx rejects it.
func (s *ProjectService) rebuildVhostOrRestore(ctx context.Context, proj *models.Project, svc *models.ProjectService) error {
	path := filepath.Join(nginxAvailableDir, svc.PrimaryDomain)
	old, _ := os.ReadFile(path)
	err := s.rebuildProjectVhostNoCert(ctx, proj, svc.PrimaryDomain, svc.AliasDomains, svc.Role, svc.PathPrefix, svc.Port, svc.BuildDir)
	if err == nil || len(old) == 0 {
		return err
	}
	if _, serr := os.Stat(path); serr == nil {
		return err // never removed
	}
	if werr := os.WriteFile(path, old, 0o644); werr == nil {
		agent.RunCommand(ctx, "ln", "-sf", path, filepath.Join(nginxEnabledDir, svc.PrimaryDomain))
		_ = agent.ReloadNginx(ctx)
	}
	return err
}

// healVhostAfterDeploy points a just-deployed service's domain at it when nginx
// still serves the plain public_html config there. Returns whether it changed it.
func (s *ProjectService) healVhostAfterDeploy(ctx context.Context, proj *models.Project, svc *models.ProjectService) (bool, error) {
	if proj == nil || !servesDomain(svc) ||
		!serviceVhostNeedsHeal(nginxAvailableDir, nginxEnabledDir, svc.PrimaryDomain, svc.BuildDir, false) {
		return false, nil
	}
	if err := s.rebuildVhostOrRestore(ctx, proj, svc); err != nil {
		return false, err
	}
	return true, nil
}

// servesDomain reports whether a service answers on a domain of its own.
func servesDomain(svc *models.ProjectService) bool {
	if svc.PrimaryDomain == "" {
		return false
	}
	switch svc.Role {
	case "frontend", "static":
		return true
	case "backend":
		return svc.Port > 0
	}
	return false
}

// RepairAppVhostsOnBoot repairs domains already stuck on the plain config, for
// servers that were moved before this check existed.
func (s *ProjectService) RepairAppVhostsOnBoot(ctx context.Context) {
	res, err := s.reconcileAppVhosts(ctx, false)
	if err != nil {
		log.Warn().Err(err).Msg("app domain check failed")
		return
	}
	if res.Healed+res.Failed+res.Skipped > 0 {
		log.Info().Int("repaired", res.Healed).Int("failed", res.Failed).Int("not_built", res.Skipped).Str("note", res.Note).
			Msg("app domains that were serving the default page")
	}
}

// RetryFailedServices deploys once more every service of the given users that a
// transfer could not bring up. By the end of a transfer all databases, env vars
// and sibling services are in place, which they may not have been at first try.
// Blocking; one project at a time, in deploy order.
func (s *ProjectService) RetryFailedServices(users []string) {
	ctx := context.Background()
	defer func() {
		if r := recover(); r != nil {
			log.Error().Interface("panic", r).Msg("retry after transfer panicked")
		}
	}()
	cur, err := s.db.Collection(database.ColProjectServices).Find(ctx,
		bson.M{"user": bson.M{"$in": users}, "status": "failed"},
		options.Find().SetSort(append(bson.D{{Key: "project_id", Value: 1}}, serviceOrderSort...)))
	if err != nil {
		log.Warn().Err(err).Msg("retry after transfer: list services failed")
		return
	}
	var svcs []models.ProjectService
	if err := cur.All(ctx, &svcs); err != nil {
		log.Warn().Err(err).Msg("retry after transfer: list services failed")
		return
	}
	for i := range svcs {
		s.retryFailedService(ctx, svcs[i].ID, svcs[i].ProjectID)
	}
}

func (s *ProjectService) retryFailedService(ctx context.Context, id, projectID primitive.ObjectID) {
	mu := s.projDeployMutex(projectID.Hex())
	mu.Lock()
	defer mu.Unlock()
	// Read again under the lock: someone may have deployed or stopped it meanwhile.
	svc, err := s.GetService(ctx, id.Hex())
	if err != nil || svc.Status != "failed" {
		return
	}
	proj, err := s.loadProject(ctx, projectID)
	if err != nil {
		return
	}
	dctx, cancel := context.WithTimeout(ctx, projectDeployBudget)
	defer cancel()
	s.runDeployLocked(dctx, deployJob{serviceID: id, trigger: "migration", skipPull: s.serviceSourcePresent(svc, proj)}, svc, proj)
}

// issueMissingCert gets a certificate for a domain that was just repaired and has
// none. Separate from the repair so a slow or refused request cannot undo it.
func (s *ProjectService) issueMissingCert(proj *models.Project, svc *models.ProjectService) {
	if agent.LetsEncryptCertExists(svc.PrimaryDomain) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := s.reconcileVhostFor(ctx, proj, svc.Role, svc.PrimaryDomain, svc.AliasDomains, svc.PathPrefix, svc.Port, svc.BuildDir); err != nil {
		fmt.Fprintf(os.Stderr, "[project %s] SSL for %s after repair: %v\n", proj.Slug, svc.PrimaryDomain, err)
	}
}
