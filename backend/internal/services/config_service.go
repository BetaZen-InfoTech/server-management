package services

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/validator"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type ConfigService struct {
	db *mongo.Database
	// jwtSecret keys the reversible encryption of panel-created MongoDB admin
	// passwords (same scheme as mailbox encrypted_pass) so their connection URIs
	// can be revealed later. Optional — when empty, created-admin URIs are
	// returned once at creation and not persisted.
	jwtSecret string
	// cloudflare, when wired, lets ReassignServerIP update the WEB origin
	// records of Cloudflare-managed zones after an IP change (mail records are
	// protected). Optional — nil means "no Cloudflare step", so the existing
	// PowerDNS-only behaviour is unchanged.
	cloudflare *CloudflareService
}

func NewConfigService(db *mongo.Database, jwtSecret ...string) *ConfigService {
	s := &ConfigService{db: db}
	if len(jwtSecret) > 0 {
		s.jwtSecret = jwtSecret[0]
	}
	return s
}

// SetCloudflareService wires the Cloudflare service so an IP reassignment can
// also repoint Cloudflare-managed web records. Additive — called once in
// main.go after both services exist.
func (s *ConfigService) SetCloudflareService(cf *CloudflareService) { s.cloudflare = cf }

// GetAll returns all server configuration sections (nginx, PHP, MongoDB, hostname).
func (s *ConfigService) GetAll(ctx context.Context) (map[string]interface{}, error) {
	col := s.db.Collection(database.ColServerConfig)
	cursor, err := col.Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	configs := make(map[string]interface{})
	var docs []bson.M
	if err := cursor.All(ctx, &docs); err != nil {
		return nil, err
	}
	for _, doc := range docs {
		if key, ok := doc["key"].(string); ok {
			configs[key] = doc["value"]
		}
	}

	// Get current hostname if not in DB
	if _, ok := configs["hostname"]; !ok {
		if result, err := agent.RunCommand(ctx, "hostname", "-f"); err == nil {
			configs["hostname"] = strings.TrimSpace(result.Output)
		}
	}

	// Get current timezone if not in DB
	if _, ok := configs["timezone"]; !ok {
		if result, err := agent.RunCommand(ctx, "timedatectl", "show", "--property=Timezone", "--value"); err == nil {
			configs["timezone"] = strings.TrimSpace(result.Output)
		}
	}

	return configs, nil
}

// UpdateNginx applies updated Nginx configuration settings.
func (s *ConfigService) UpdateNginx(ctx context.Context, config *models.NginxConfig) error {
	// Store in DB
	col := s.db.Collection(database.ColServerConfig)
	_, err := col.UpdateOne(ctx,
		bson.M{"key": "nginx"},
		bson.M{"$set": bson.M{"key": "nginx", "value": config, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	if err != nil {
		return err
	}

	// Generate nginx.conf from template
	nginxConf := fmt.Sprintf(`worker_processes %s;
worker_rlimit_nofile 1048576;
events {
    worker_connections %d;
}
http {
    include /etc/nginx/mime.types;
    default_type application/octet-stream;
    sendfile on;
    keepalive_timeout %d;
    client_max_body_size %s;
    server_tokens %s;
`,
		config.WorkerProcesses,
		config.WorkerConnections,
		config.KeepaliveTimeout,
		config.ClientMaxBodySize,
		boolToOnOff(!config.ServerTokens),
	)

	if config.Gzip {
		nginxConf += "    gzip on;\n"
		if len(config.GzipTypes) > 0 {
			nginxConf += fmt.Sprintf("    gzip_types %s;\n", strings.Join(config.GzipTypes, " "))
		}
	}

	nginxConf += `    include /etc/nginx/conf.d/*.conf;
    include /etc/nginx/sites-enabled/*;
}
`

	// Write config
	if _, err := agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf("echo '%s' > /etc/nginx/nginx.conf", nginxConf)); err != nil {
		return fmt.Errorf("failed to write nginx config: %w", err)
	}

	// Test config
	if _, err := agent.TestNginxConfig(ctx); err != nil {
		// Rollback - let nginx keep running with old config
		return fmt.Errorf("nginx config test failed: %w", err)
	}

	return agent.ReloadNginx(ctx)
}

// UpdatePHP applies updated PHP-FPM configuration settings.
func (s *ConfigService) UpdatePHP(ctx context.Context, config *models.PHPConfig) error {
	col := s.db.Collection(database.ColServerConfig)
	_, err := col.UpdateOne(ctx,
		bson.M{"key": "php"},
		bson.M{"$set": bson.M{"key": "php", "value": config, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	if err != nil {
		return err
	}

	// Generate php.ini settings
	displayErrors := "Off"
	if config.DisplayErrors {
		displayErrors = "On"
	}
	opcacheEnabled := "0"
	if config.OpcacheEnabled {
		opcacheEnabled = "1"
	}

	phpIni := fmt.Sprintf(`memory_limit = %s
max_execution_time = %d
max_input_time = %d
post_max_size = %s
upload_max_filesize = %s
max_file_uploads = %d
display_errors = %s
error_reporting = %s
date.timezone = %s
opcache.enable = %s
opcache.memory_consumption = %d
`,
		config.MemoryLimit, config.MaxExecutionTime, config.MaxInputTime,
		config.PostMaxSize, config.UploadMaxFilesize, config.MaxFileUploads,
		displayErrors, config.ErrorReporting, config.DateTimezone,
		opcacheEnabled, config.OpcacheMemory,
	)

	// Find PHP version and write config
	if result, err := agent.RunCommand(ctx, "bash", "-c", "ls /etc/php/*/fpm/conf.d/ -d 2>/dev/null | head -1"); err == nil {
		confDir := strings.TrimSpace(result.Output)
		if confDir != "" {
			agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf("echo '%s' > %s/99-custom.ini", phpIni, confDir))
		}
	}

	// Reload PHP-FPM
	if result, err := agent.RunCommand(ctx, "bash", "-c", "systemctl list-units --type=service --plain | grep php | awk '{print $1}' | head -1"); err == nil {
		svc := strings.TrimSpace(result.Output)
		if svc != "" {
			agent.ServiceAction(ctx, strings.TrimSuffix(svc, ".service"), "reload")
		}
	}

	return nil
}

// UpdateMongoDB renders /etc/mongod.conf from the templated config and
// applies it through applyMongodChangeSafely, so a bad value (or disabling
// auth on a mongod that won't come back) can never leave the panel's own
// database unreachable — the change auto-rolls-back.
func (s *ConfigService) UpdateMongoDB(ctx context.Context, config *models.MongoDBConfig) error {
	// Validate + normalise the remote-access allowlist before persisting so a
	// typo can never reach `ufw`. Each entry must be a bare IP or a CIDR block.
	cleanIPs, badIP := sanitizeMongoRemoteIPs(config.RemoteAccessIPs)
	if badIP != "" {
		return fmt.Errorf("invalid remote access entry %q — use an IPv4/IPv6 address or a CIDR block", badIP)
	}
	config.RemoteAccessIPs = cleanIPs
	// Snapshot the currently-allowed IPs so we can revoke the ones being removed.
	oldIPs := s.currentMongoRemoteIPs(ctx)

	col := s.db.Collection(database.ColServerConfig)
	_, err := col.UpdateOne(ctx,
		bson.M{"key": "mongodb"},
		bson.M{"$set": bson.M{"key": "mongodb", "value": config, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	if err != nil {
		return err
	}

	authStr := "disabled"
	if config.AuthEnabled {
		authStr = "enabled"
	}
	bindIP := strings.TrimSpace(config.BindIP)
	if bindIP == "" {
		bindIP = "127.0.0.1"
	}
	engine := strings.TrimSpace(config.StorageEngine)
	if engine == "" {
		engine = "wiredTiger"
	}
	maxConn := config.MaxConnections
	if maxConn <= 0 {
		maxConn = 65536
	}
	// WiredTiger rejects a cache below 0.25 GB; clamp so a 0/blank value from
	// the form can't write a config mongod refuses to start with.
	cacheGB := config.CacheSizeGB
	if cacheGB < 0.25 {
		cacheGB = 0.25
	}

	// NOTE: storage.journal.enabled is intentionally NOT emitted — it was
	// removed in MongoDB 7.0 and mongod 7.0+/8.0 fails to start with
	// "Unrecognized option: storage.journal.enabled" (WiredTiger always
	// journals), which is what made every "Save & restart" roll back.
	mongodConf := fmt.Sprintf(`storage:
  dbPath: /var/lib/mongodb
  engine: %s
  wiredTiger:
    engineConfig:
      cacheSizeGB: %.2f
systemLog:
  destination: file
  logAppend: true
  path: /var/log/mongodb/mongod.log
net:
  port: 27017
  bindIp: %s
  maxIncomingConnections: %d
operationProfiling:
  slowOpThresholdMs: %d
  mode: "off"
security:
  authorization: %s
`,
		engine, cacheGB,
		bindIP, maxConn,
		config.SlowQueryThresholdMS, authStr,
	)

	if err := s.applyMongodChangeSafely(ctx, func() error {
		return agent.WriteMongodConf(ctx, mongodConf)
	}); err != nil {
		return err
	}
	// mongod is healthy on the new config — reconcile the :27017 firewall
	// allowlist. Best-effort: a ufw hiccup must not fail the whole save.
	s.reconcileMongoFirewall(ctx, oldIPs, cleanIPs)
	return nil
}

// sanitizeMongoRemoteIPs trims, de-duplicates, and validates each entry as a
// bare IP or a CIDR block. Returns the cleaned list and the first invalid
// entry (empty string when all entries are valid).
func sanitizeMongoRemoteIPs(in []string) ([]string, string) {
	seen := map[string]bool{}
	out := []string{}
	for _, raw := range in {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if net.ParseIP(v) == nil {
			if _, _, err := net.ParseCIDR(v); err != nil {
				return nil, v
			}
		}
		if seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out, ""
}

// currentMongoRemoteIPs reads the saved allowlist (pre-update) so the firewall
// reconcile knows which rules to revoke.
func (s *ConfigService) currentMongoRemoteIPs(ctx context.Context) []string {
	var doc struct {
		Value models.MongoDBConfig `bson:"value"`
	}
	if err := s.db.Collection(database.ColServerConfig).
		FindOne(ctx, bson.M{"key": "mongodb"}).Decode(&doc); err != nil {
		return nil
	}
	return doc.Value.RemoteAccessIPs
}

// reconcileMongoFirewall opens :27017 for newly-added IPs and closes it for
// removed ones — but never closes an IP that a per-database MongoDB access host
// (the Databases page) still relies on, mirroring RemoveAccessHost's caution
// about shared firewall rules.
func (s *ConfigService) reconcileMongoFirewall(ctx context.Context, oldIPs, newIPs []string) {
	newSet := map[string]bool{}
	for _, ip := range newIPs {
		newSet[ip] = true
	}
	oldSet := map[string]bool{}
	for _, ip := range oldIPs {
		oldSet[ip] = true
	}
	for ip := range newSet {
		if !oldSet[ip] {
			_ = agent.AllowPort(ctx, "27017", "tcp", ip)
		}
	}
	for ip := range oldSet {
		if !newSet[ip] && !s.mongoAccessHostInUse(ctx, ip) {
			_ = agent.DeleteAllowPort(ctx, "27017", "tcp", ip)
		}
	}
}

// mongoAccessHostInUse reports whether any per-database MongoDB access host
// still allows this IP, so the shared :27017 firewall rule must be left in
// place when the server-level allowlist drops it.
func (s *ConfigService) mongoAccessHostInUse(ctx context.Context, ip string) bool {
	cur, err := s.db.Collection(database.ColDatabases).Find(ctx, bson.M{"type": "mongodb"})
	if err != nil {
		return false
	}
	defer cur.Close(ctx)
	var dbs []models.Database
	if cur.All(ctx, &dbs) != nil {
		return false
	}
	ids := make([]primitive.ObjectID, 0, len(dbs))
	for _, d := range dbs {
		ids = append(ids, d.ID)
	}
	if len(ids) == 0 {
		return false
	}
	n, _ := s.db.Collection(database.ColDBAccessHosts).
		CountDocuments(ctx, bson.M{"host": ip, "database_id": bson.M{"$in": ids}})
	return n > 0
}

// applyMongodChangeSafely backs up /etc/mongod.conf, runs the supplied
// mutation, restarts mongod, and verifies it came back. On any failure it
// restores the backup and restarts so the panel is never locked out of its
// own database. Mirrors the v3.1.108 header_checks validate-then-rollback.
func (s *ConfigService) applyMongodChangeSafely(ctx context.Context, mutate func() error) error {
	backup, _ := agent.ReadMongodConf(ctx)

	if err := mutate(); err != nil {
		return err
	}
	// Restart mongod in isolation so the cascade from serverpanel's
	// Requires=mongod doesn't restart the panel mid-request (which would kill
	// this very call and surface as "Failed to save").
	restartErr := agent.RestartServiceIsolated(ctx, "mongod")
	if restartErr == nil && agent.MongodHealthy(ctx) {
		return nil
	}

	// Roll back to the previous config and restart.
	if strings.TrimSpace(backup) != "" {
		_ = agent.WriteMongodConf(ctx, backup)
		_ = agent.RestartServiceIsolated(ctx, "mongod")
	}
	if restartErr != nil {
		return fmt.Errorf("mongod failed to restart after the change — rolled back to the previous config: %w", restartErr)
	}
	return fmt.Errorf("mongod did not come back healthy after the change — rolled back to the previous config")
}

// GetMongoDBConfig returns the saved templated config, overlaid with the
// live bindIp / authorization parsed from /etc/mongod.conf so the page
// reflects reality even after a raw-config edit.
func (s *ConfigService) GetMongoDBConfig(ctx context.Context) (*models.MongoDBConfig, error) {
	// The cache default scales with the box's RAM. It used to be a flat 0.5 GB,
	// which the first "Save" (e.g. to enable remote access) silently wrote into
	// mongod.conf — throttling the shared mongod on every large server.
	memTotal, _, _, _ := readMemInfo()
	recommendedCache := recommendedMongoCacheGB(memTotal)
	cfg := &models.MongoDBConfig{
		StorageEngine:        "wiredTiger",
		CacheSizeGB:          recommendedCache,
		MaxConnections:       65536,
		JournalEnabled:       true,
		SlowQueryThresholdMS: 100,
		ProfilingLevel:       0,
		BindIP:               "127.0.0.1",
		AuthEnabled:          true,
		RemoteAccessIPs:      []string{},
	}
	var doc struct {
		Value models.MongoDBConfig `bson:"value"`
	}
	if err := s.db.Collection(database.ColServerConfig).
		FindOne(ctx, bson.M{"key": "mongodb"}).Decode(&doc); err == nil {
		cfg = &doc.Value
	}
	cfg.RecommendedCacheSizeGB = recommendedCache
	// Overlay the on-disk truth for the two security-relevant fields, plus the
	// cache size (so a raw-config edit or the boot heal is what a later Save
	// writes back, not a stale saved value).
	if raw, err := agent.ReadMongodConf(ctx); err == nil {
		if gb, ok := parseMongodCacheGB(raw); ok {
			cfg.CacheSizeGB = gb
		}
		for _, line := range strings.Split(raw, "\n") {
			t := strings.TrimSpace(line)
			switch {
			case strings.HasPrefix(t, "bindIp:"):
				cfg.BindIP = strings.TrimSpace(strings.TrimPrefix(t, "bindIp:"))
			case strings.HasPrefix(t, "authorization:"):
				cfg.AuthEnabled = strings.Contains(t, "enabled")
			}
		}
	}
	if cfg.RemoteAccessIPs == nil {
		cfg.RemoteAccessIPs = []string{}
	}
	return cfg, nil
}

// GetRawMongodConf returns the raw /etc/mongod.conf text for the editor.
func (s *ConfigService) GetRawMongodConf(ctx context.Context) (string, error) {
	return agent.ReadMongodConf(ctx)
}

// UpdateRawMongodConf writes operator-supplied raw YAML to /etc/mongod.conf
// through the safety wrapper (restart + health gate + rollback).
func (s *ConfigService) UpdateRawMongodConf(ctx context.Context, content string) error {
	if strings.TrimSpace(content) == "" {
		return fmt.Errorf("config content is empty")
	}
	return s.applyMongodChangeSafely(ctx, func() error {
		return agent.WriteMongodConf(ctx, content)
	})
}

// ListMongoDatabases / ListMongoAdminUsers / GetMongoStatus proxy the agent
// helpers that run mongosh as the admin user.
func (s *ConfigService) ListMongoDatabases(ctx context.Context) ([]agent.MongoDBInfo, error) {
	return agent.ListMongoDatabases(ctx)
}
func (s *ConfigService) ListMongoAdminUsers(ctx context.Context) ([]agent.MongoUserInfo, error) {
	return agent.ListMongoAdminUsers(ctx)
}
func (s *ConfigService) GetMongoStatus(ctx context.Context) (*agent.MongoStatus, error) {
	return agent.GetMongoStatus(ctx)
}

// mongoAllowedRoles is the whitelist of MongoDB built-in roles the panel will
// grant to a super-admin. Cluster-wide roles apply on the admin database; the
// per-database roles can be scoped with the "role@db" syntax in the UI.
var mongoAllowedRoles = map[string]bool{
	// cluster-wide (admin db)
	"root": true, "userAdminAnyDatabase": true, "readWriteAnyDatabase": true,
	"dbAdminAnyDatabase": true, "readAnyDatabase": true, "clusterAdmin": true,
	"clusterManager": true, "clusterMonitor": true, "hostManager": true,
	"backup": true, "restore": true,
	// scopable per-database (use role@db)
	"read": true, "readWrite": true, "dbAdmin": true, "dbOwner": true, "userAdmin": true,
}

// validateMongoRoles cleans + validates a roles list. Each entry is a bare role
// name (granted on admin) or "role@db" (granted on that database). Returns the
// normalised list or an error naming the first bad entry.
func validateMongoRoles(roles []string) ([]string, error) {
	out := []string{}
	seen := map[string]bool{}
	for _, r := range roles {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		name, db := r, "admin"
		if i := strings.LastIndex(r, "@"); i >= 0 {
			name, db = strings.TrimSpace(r[:i]), strings.TrimSpace(r[i+1:])
		}
		if !mongoAllowedRoles[name] {
			return nil, fmt.Errorf("invalid role %q", name)
		}
		if db != "admin" && !isSafeDBIdent(db) {
			return nil, fmt.Errorf("invalid database %q in role %q", db, r)
		}
		key := name + "@" + db
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, key)
	}
	if len(out) == 0 {
		out = []string{"root@admin"}
	}
	return out, nil
}

// buildExternalMongoURI renders an operator-facing connection string pointed at
// the server's public IP (the panel itself connects over localhost).
func buildExternalMongoURI(serverIP, user, pass string) string {
	u := &url.URL{
		Scheme:   "mongodb",
		User:     url.UserPassword(user, pass),
		Host:     serverIP + ":27017",
		Path:     "/",
		RawQuery: "authSource=admin",
	}
	return u.String()
}

// CreateMongoAdminUser creates a multi-role super-admin on the admin database,
// persists it (with a reversibly-encrypted password) so its connection URI can
// be revealed later, and returns that URI.
func (s *ConfigService) CreateMongoAdminUser(ctx context.Context, username, password string, roles []string) (string, error) {
	if !isSafeDBIdent(username) {
		return "", fmt.Errorf("invalid username %q (allowed: letters, digits, underscore; max 64)", username)
	}
	if len(password) < 8 {
		return "", fmt.Errorf("password must be at least 8 characters")
	}
	cleanRoles, err := validateMongoRoles(roles)
	if err != nil {
		return "", err
	}
	if err := agent.CreateMongoAdminUser(ctx, username, password, cleanRoles); err != nil {
		return "", err
	}

	// Persist the admin (encrypted password) so "get URI" works later. Best-
	// effort: the user is already created, so a record-write hiccup must not
	// fail the whole operation — it only forfeits later URI reveal.
	rec := bson.M{"username": username, "roles": cleanRoles, "is_main": false, "updated_at": time.Now()}
	if s.jwtSecret != "" {
		if enc, eerr := encryptPassword(password, s.jwtSecret); eerr == nil {
			rec["encrypted_pass"] = enc
		}
	}
	_, _ = s.db.Collection(database.ColMongoAdmins).UpdateOne(ctx,
		bson.M{"username": username},
		bson.M{"$set": rec, "$setOnInsert": bson.M{"created_at": time.Now()}},
		options.Update().SetUpsert(true))

	return buildExternalMongoURI(agent.MongoServerIP(ctx), username, password), nil
}

// GetMongoAdminURI returns a connection URI for an admin user. For the main
// (panel) account it uses the live credentials from .env; for a panel-created
// admin it decrypts the stored password; otherwise it returns a template with a
// <password> placeholder (the password isn't recoverable). hasPassword reports
// whether the URI is ready to use as-is.
func (s *ConfigService) GetMongoAdminURI(ctx context.Context, username string) (uri string, hasPassword bool, err error) {
	if !isSafeDBIdent(username) {
		return "", false, fmt.Errorf("invalid username")
	}
	serverIP := agent.MongoServerIP(ctx)

	// Main/panel account — real credentials live in .env.
	if pu := agent.PanelMongoUsername(ctx); pu != "" && pu == username {
		if envURI := agent.PanelMongoURI(ctx); envURI != "" {
			if parsed, perr := url.Parse(envURI); perr == nil && parsed.User != nil {
				pw, _ := parsed.User.Password()
				return buildExternalMongoURI(serverIP, username, pw), true, nil
			}
		}
	}
	// Panel-created admin with a stored (encrypted) password.
	var rec struct {
		EncryptedPass string `bson:"encrypted_pass"`
	}
	if derr := s.db.Collection(database.ColMongoAdmins).
		FindOne(ctx, bson.M{"username": username}).Decode(&rec); derr == nil && rec.EncryptedPass != "" && s.jwtSecret != "" {
		if pw, derr2 := decryptPassword(rec.EncryptedPass, s.jwtSecret); derr2 == nil {
			return buildExternalMongoURI(serverIP, username, pw), true, nil
		}
	}
	// Fallback: template the operator fills in.
	return buildExternalMongoURI(serverIP, username, "<password>"), false, nil
}

// DeleteMongoAdminUser drops an admin-db user. It refuses to remove the
// accounts the panel depends on (its MONGO_URI user and "admin") and enforces
// that at least one admin always remains.
func (s *ConfigService) DeleteMongoAdminUser(ctx context.Context, username string) error {
	if !isSafeDBIdent(username) {
		return fmt.Errorf("invalid username")
	}
	protected := map[string]bool{"admin": true}
	if u := agent.PanelMongoUsername(ctx); u != "" {
		protected[u] = true
	}
	if protected[username] {
		return fmt.Errorf("refusing to delete %q — the panel authenticates with this account; rotate the main admin instead", username)
	}
	// Min-one-admin: never remove the last remaining super-admin.
	if existing, lerr := agent.ListMongoAdminUsers(ctx); lerr == nil && len(existing) <= 1 {
		return fmt.Errorf("refusing to delete the last MongoDB admin — at least one admin must remain")
	}
	if err := agent.DeleteMongoAdminUser(ctx, username); err != nil {
		return err
	}
	_, _ = s.db.Collection(database.ColMongoAdmins).DeleteOne(ctx, bson.M{"username": username})
	return nil
}

// RotateMainMongoAdmin changes the panel's own MongoDB credentials: it creates
// a new admin carrying the current account's roles, repoints /opt/serverpanel/.env
// at it (keeping the "admin" root user's password in sync so the panel's admin
// operations keep working), deletes the old account, and schedules a panel
// restart so the running process reconnects with the new credentials. Verifies
// the new credentials before committing and rolls back the new user on failure.
func (s *ConfigService) RotateMainMongoAdmin(ctx context.Context, newUsername, newPassword string) (string, error) {
	if !isSafeDBIdent(newUsername) {
		return "", fmt.Errorf("invalid username %q (allowed: letters, digits, underscore; max 64)", newUsername)
	}
	if len(newPassword) < 8 {
		return "", fmt.Errorf("password must be at least 8 characters")
	}
	envURI := agent.PanelMongoURI(ctx)
	parsed, perr := url.Parse(envURI)
	if perr != nil || parsed.User == nil {
		return "", fmt.Errorf("could not parse the panel MONGO_URI from .env — refusing to rotate")
	}
	oldUser := parsed.User.Username()
	if oldUser == "" {
		return "", fmt.Errorf("panel MONGO_URI has no username — refusing to rotate")
	}
	hostPort := parsed.Host

	// Replicate the current account's roles onto the new one (default root).
	roles, rerr := agent.GetMongoAdminRoles(ctx, oldUser)
	if rerr != nil || len(roles) == 0 {
		roles = []string{"root@admin"}
	}

	samename := newUsername == oldUser
	if !samename {
		if err := agent.CreateMongoAdminUser(ctx, newUsername, newPassword, roles); err != nil {
			return "", fmt.Errorf("create new admin: %w", err)
		}
	} else {
		// Same name: just change its password.
		if err := agent.UpdateMongoUserPassword(ctx, "admin", oldUser, newPassword); err != nil {
			return "", fmt.Errorf("change password: %w", err)
		}
	}

	// Verify the new credentials authenticate against the panel database.
	verifyURI := (&url.URL{Scheme: "mongodb", User: url.UserPassword(newUsername, newPassword), Host: hostPort, Path: parsed.Path, RawQuery: parsed.RawQuery}).String()
	if err := agent.MongoPing(ctx, verifyURI); err != nil {
		if !samename {
			_ = agent.DeleteMongoAdminUser(ctx, newUsername) // rollback
		}
		return "", fmt.Errorf("the new credentials failed to authenticate — rolled back: %w", err)
	}

	// Keep the derived "admin" root user (used by the panel's admin ops) in
	// sync with the new password, so admin operations keep working post-rotate.
	_ = agent.UpdateMongoUserPassword(ctx, "admin", "admin", newPassword)

	// Repoint .env at the new credentials.
	parsed.User = url.UserPassword(newUsername, newPassword)
	if err := agent.PatchPanelMongoURI(ctx, parsed.String()); err != nil {
		return "", fmt.Errorf("update .env MONGO_URI: %w", err)
	}

	// Remove the old account (skip when it's the shared "admin" user or unchanged name).
	if !samename && oldUser != "admin" {
		_ = agent.DeleteMongoAdminUser(ctx, oldUser)
		_, _ = s.db.Collection(database.ColMongoAdmins).DeleteOne(ctx, bson.M{"username": oldUser})
	}

	// Track the new main admin (encrypted) and restart the panel so it
	// reconnects with the rotated credentials.
	mrec := bson.M{"username": newUsername, "roles": roles, "is_main": true, "updated_at": time.Now()}
	if s.jwtSecret != "" {
		if enc, eerr := encryptPassword(newPassword, s.jwtSecret); eerr == nil {
			mrec["encrypted_pass"] = enc
		}
	}
	_, _ = s.db.Collection(database.ColMongoAdmins).UpdateOne(ctx, bson.M{"username": newUsername},
		bson.M{"$set": mrec, "$setOnInsert": bson.M{"created_at": time.Now()}}, options.Update().SetUpsert(true))
	// Restart mongod (drops sessions still authenticated as the old admin) and
	// the panel (reconnects with the rotated credentials), shortly, detached.
	_ = agent.ScheduleMongoAndPanelRestart(ctx)

	return buildExternalMongoURI(agent.MongoServerIP(ctx), newUsername, newPassword), nil
}

// UpdateHostname changes the server's hostname.
func (s *ConfigService) UpdateHostname(ctx context.Context, hostname string) error {
	// Security (audit §8d): hostname is BodyParsed with no validation and
	// interpolated into `sed 's/127.0.1.1.*/127.0.1.1\t<hostname>/' /etc/hosts`.
	// Reject any non-shell-safe value so a crafted hostname can't inject into
	// the sed replacement and run commands as root.
	hostname = strings.TrimSpace(hostname)
	if !validator.IsSafeDNSName(hostname) {
		return fmt.Errorf("invalid hostname %q: only letters, digits, '.', '-' and '_' are allowed", hostname)
	}
	if err := agent.SetHostname(ctx, hostname); err != nil {
		return fmt.Errorf("failed to set hostname: %w", err)
	}

	// Update /etc/hosts
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf("sed -i 's/127.0.1.1.*/127.0.1.1\t%s/' /etc/hosts", hostname))

	// Store in DB
	col := s.db.Collection(database.ColServerConfig)
	_, err := col.UpdateOne(ctx,
		bson.M{"key": "hostname"},
		bson.M{"$set": bson.M{"key": "hostname", "value": hostname, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	return err
}

// UpdateTimezone changes the server's timezone.
func (s *ConfigService) UpdateTimezone(ctx context.Context, timezone string) error {
	if _, err := agent.RunCommand(ctx, "timedatectl", "set-timezone", timezone); err != nil {
		return fmt.Errorf("failed to set timezone: %w", err)
	}
	col := s.db.Collection(database.ColServerConfig)
	_, err := col.UpdateOne(ctx,
		bson.M{"key": "timezone"},
		bson.M{"$set": bson.M{"key": "timezone", "value": timezone, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	return err
}

// defaultNameservers is the panel's built-in nameserver pair, used until an
// operator configures their own on the Server Settings page. Stored/returned in
// clean form (no trailing dot); GetNameservers adds the dot for PowerDNS.
var defaultNameservers = []string{"dns1.betazeninfotech.com", "dns2.betazeninfotech.com"}

// storedNameservers returns the operator's configured nameservers in CLEAN form
// (lower-case FQDN, no trailing dot), or the 2 built-in defaults when unset.
func (s *ConfigService) storedNameservers(ctx context.Context) []string {
	var doc struct {
		Value interface{} `bson:"value"`
	}
	err := s.db.Collection(database.ColServerConfig).
		FindOne(ctx, bson.M{"key": "nameservers"}).Decode(&doc)
	if err != nil {
		return append([]string(nil), defaultNameservers...)
	}
	out := toCleanNameservers(doc.Value)
	if len(out) == 0 {
		return append([]string(nil), defaultNameservers...)
	}
	return out
}

// GetNameservers returns the panel's nameservers in POWERDNS form (each with a
// trailing dot), ready to hand to pdnsutil / CreateZone. This is the list every
// zone-create + transfer + IP-reassign path must advertise.
func (s *ConfigService) GetNameservers(ctx context.Context) []string {
	raw := s.storedNameservers(ctx)
	out := make([]string, 0, len(raw))
	for _, n := range raw {
		out = append(out, strings.TrimSuffix(n, ".")+".")
	}
	return out
}

// GetNameserverList returns the CLEAN (no trailing dot) nameserver list for the
// Server Settings UI to display and edit.
func (s *ConfigService) GetNameserverList(ctx context.Context) []string {
	return s.storedNameservers(ctx)
}

// normalizeNameservers validates + de-dupes a nameserver list into the clean
// stored form: lower-case FQDN, no trailing dot, 2–8 distinct entries. Pure —
// no DB — so it's unit-testable.
func normalizeNameservers(ns []string) ([]string, error) {
	clean := make([]string, 0, len(ns))
	seen := map[string]bool{}
	for _, n := range ns {
		n = strings.ToLower(strings.TrimSpace(n))
		n = strings.TrimSuffix(n, ".")
		if n == "" {
			continue
		}
		if !validator.IsSafeDNSName(n) || !strings.Contains(n, ".") {
			return nil, fmt.Errorf("invalid nameserver hostname %q — use a fully-qualified name like dns1.example.com", n)
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		clean = append(clean, n)
	}
	if len(clean) < 2 {
		return nil, fmt.Errorf("at least 2 nameservers are required")
	}
	if len(clean) > 8 {
		return nil, fmt.Errorf("at most 8 nameservers are allowed")
	}
	return clean, nil
}

// SetNameservers validates (2–8 distinct valid FQDNs) and persists the clean
// nameserver list. Returns the normalized list it stored.
func (s *ConfigService) SetNameservers(ctx context.Context, ns []string) ([]string, error) {
	clean, err := normalizeNameservers(ns)
	if err != nil {
		return nil, err
	}
	_, err = s.db.Collection(database.ColServerConfig).UpdateOne(ctx,
		bson.M{"key": "nameservers"},
		bson.M{"$set": bson.M{"key": "nameservers", "value": clean, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	if err != nil {
		return nil, err
	}
	return clean, nil
}

// toCleanNameservers coerces a Mongo array value (bson.A / []interface{} /
// []string) into a clean []string (lower-case, no trailing dot, non-empty).
func toCleanNameservers(v interface{}) []string {
	var items []interface{}
	switch t := v.(type) {
	case bson.A:
		items = t
	case []interface{}:
		items = t
	case []string:
		out := make([]string, 0, len(t))
		for _, s := range t {
			if c := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".")); c != "" {
				out = append(out, c)
			}
		}
		return out
	default:
		return nil
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok {
			if c := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(s), ".")); c != "" {
				out = append(out, c)
			}
		}
	}
	return out
}

// defaultMailHostname is the panel's built-in shared mail host — every domain's
// MX points at it, and it carries a single A record → the server IP. Operators
// can change it on the Server Settings page.
const defaultMailHostname = "mailmx.betazeninfotech.com"

// GetMailHostname returns the operator's configured shared mail hostname (clean
// FQDN, no trailing dot), or the built-in default when unset. This is the single
// host every domain's MX advertises (no per-domain mail A record).
func (s *ConfigService) GetMailHostname(ctx context.Context) string {
	var doc struct {
		Value string `bson:"value"`
	}
	err := s.db.Collection(database.ColServerConfig).
		FindOne(ctx, bson.M{"key": "mail_hostname"}).Decode(&doc)
	if err != nil {
		return defaultMailHostname
	}
	if h := strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(doc.Value), "."))); h != "" {
		return h
	}
	return defaultMailHostname
}

// SetMailHostname validates + persists the shared mail hostname (a single FQDN).
// Returns the normalized value it stored.
func (s *ConfigService) SetMailHostname(ctx context.Context, hostname string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(hostname))
	h = strings.TrimSuffix(h, ".")
	if h == "" || !validator.IsSafeDNSName(h) || !strings.Contains(h, ".") {
		return "", fmt.Errorf("invalid mail hostname %q — use a fully-qualified name like mailmx.example.com", hostname)
	}
	_, err := s.db.Collection(database.ColServerConfig).UpdateOne(ctx,
		bson.M{"key": "mail_hostname"},
		bson.M{"$set": bson.M{"key": "mail_hostname", "value": h, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	if err != nil {
		return "", err
	}
	return h, nil
}

// UISettings is the bag of UI-only feature flags an admin can toggle from
// the Server Settings page. They're stored as a single doc under
// `key: "ui_settings"` in server_config and exposed unauthenticated via
// /api/v1/public-settings so the login pages (which can't authenticate
// before sign-in) can fetch them.
//
// Defaults match historic behaviour: both demo blocks are SHOWN when the
// doc is missing, so the first time an admin lands on the toggle page
// they see the real current state of the panel.
type UISettings struct {
	ShowDemoLoginCredentials bool `bson:"show_demo_login_credentials" json:"show_demo_login_credentials"`
	ShowDemoTransferSettings bool `bson:"show_demo_transfer_settings" json:"show_demo_transfer_settings"`
}

// GetUISettings reads the ui_settings doc, applying historic-default
// "show everything" when the doc is missing.
func (s *ConfigService) GetUISettings(ctx context.Context) UISettings {
	out := UISettings{
		ShowDemoLoginCredentials: true,
		ShowDemoTransferSettings: true,
	}
	col := s.db.Collection(database.ColServerConfig)
	var doc struct {
		Value UISettings `bson:"value"`
	}
	if err := col.FindOne(ctx, bson.M{"key": "ui_settings"}).Decode(&doc); err == nil {
		out = doc.Value
	}
	return out
}

// SetUISettings overwrites the ui_settings doc with the supplied flags.
// Only the platform owner reaches this; the route layer enforces it.
func (s *ConfigService) SetUISettings(ctx context.Context, in UISettings) error {
	col := s.db.Collection(database.ColServerConfig)
	_, err := col.UpdateOne(ctx,
		bson.M{"key": "ui_settings"},
		bson.M{"$set": bson.M{"key": "ui_settings", "value": in, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	return err
}

// UpdateContactEmail updates the server admin contact email.
func (s *ConfigService) UpdateContactEmail(ctx context.Context, email string) error {
	col := s.db.Collection(database.ColServerConfig)
	_, err := col.UpdateOne(ctx,
		bson.M{"key": "contact_email"},
		bson.M{"$set": bson.M{"key": "contact_email", "value": email, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)
	return err
}

// TestNginx validates the current Nginx configuration.
func (s *ConfigService) TestNginx(ctx context.Context) (map[string]interface{}, error) {
	output, err := agent.TestNginxConfig(ctx)
	result := map[string]interface{}{
		"output": output,
	}
	if err != nil {
		result["valid"] = false
		result["error"] = err.Error()
	} else {
		result["valid"] = true
	}
	return result, nil
}

// RestartService restarts a managed server service by name.
func (s *ConfigService) RestartService(ctx context.Context, serviceName string) error {
	allowed := map[string]bool{
		"nginx": true, "mongod": true, "postfix": true, "dovecot": true, "fail2ban": true,
	}
	if !allowed[serviceName] && !strings.HasPrefix(serviceName, "php") {
		return fmt.Errorf("service not allowed: %s", serviceName)
	}
	// Restart mongod in isolation: the panel Requires=mongod, so a plain restart
	// would cascade-restart serverpanel and drop this request.
	if serviceName == "mongod" {
		return agent.RestartServiceIsolated(ctx, "mongod")
	}
	return agent.ServiceAction(ctx, serviceName, "restart")
}

// --- Panel access domain ---
//
// These methods let an admin point a custom domain at the WHM/cPanel web UI
// itself — e.g. change /etc/nginx/sites-available/serverpanel from
// panel.betazeninfotech.com to panel.mycompany.com, plus update
// /opt/serverpanel/.env so the Go server knows its public domain.
//
// They also (optionally) issue a Let's Encrypt certificate so access over
// HTTPS works without a manual certbot run.

var panelDomainRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?)+$`)

// GetPanelDomain returns the current panel access domain, whether it has a
// valid Let's Encrypt cert, and the server's public IP (for DNS setup
// instructions the UI will show to the admin).
func (s *ConfigService) GetPanelDomain(ctx context.Context) (map[string]interface{}, error) {
	result := map[string]interface{}{
		"domain":     "",
		"ssl_active": false,
		"server_ip":  "",
	}

	// Current domain lives in .env as DOMAIN=
	if out, err := agent.RunCommand(ctx, "bash", "-c",
		`grep -E '^DOMAIN=' /opt/serverpanel/.env 2>/dev/null | head -1 | cut -d= -f2-`); err == nil {
		result["domain"] = strings.TrimSpace(out.Output)
	}

	// Server's primary public IPv4 — hostname -I returns space-separated IPs
	if out, err := agent.RunCommand(ctx, "bash", "-c",
		`hostname -I 2>/dev/null | awk '{print $1}'`); err == nil {
		result["server_ip"] = strings.TrimSpace(out.Output)
	}

	// SSL status: the cert exists at the standard Let's Encrypt path
	if domain, ok := result["domain"].(string); ok && domain != "" {
		certPath := fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", domain)
		if _, err := agent.RunCommand(ctx, "test", "-f", certPath); err == nil {
			result["ssl_active"] = true
		}
	}
	return result, nil
}

// ReconcilePanelDomain is the self-healing path we call on service
// startup. It catches the case where the admin previously ran
// "Update Domain" on an older binary that issued a Let's Encrypt cert
// but didn't write the :443 vhost (buildPanelVhostSSL). Symptom was
// an accessible HTTP panel plus an LE cert on disk, but
// https://<panel-domain> either served another vhost's cert
// (CERT_COMMON_NAME_INVALID) or refused connect. From that state the
// admin can't even reach the UI to click Update Domain again,
// because HSTS is often pinned by the browser after any prior visit.
//
// Reconcile is idempotent and cheap:
//   - Read DOMAIN from /opt/serverpanel/.env (source of truth).
//   - Bail out if no domain set or if the LE cert isn't on disk —
//     there's nothing we can do without a cert to bind.
//   - Read the current /etc/nginx/sites-enabled/serverpanel vhost.
//     If it already contains a "listen 443" stanza, leave it alone —
//     the admin (or a freshly installed panel) has the SSL block and
//     we don't want to fight any custom edits.
//   - Otherwise rewrite the vhost with buildPanelVhostSSL(domain, ip)
//     and reload nginx. Errors are logged and swallowed — a failed
//     reconcile must not stop the server from coming up.
//
// Runs once per process start from main.go after handler wiring.
func (s *ConfigService) ReconcilePanelDomain(ctx context.Context) {
	out, err := agent.RunCommand(ctx, "bash", "-c",
		`grep -E '^DOMAIN=' /opt/serverpanel/.env 2>/dev/null | head -1 | cut -d= -f2-`)
	if err != nil {
		return
	}
	domain := strings.TrimSpace(out.Output)
	if domain == "" || !panelDomainRe.MatchString(domain) {
		return
	}

	// Ensure the panel's OWN access domain resolves via the panel's
	// authoritative DNS. After a migration the destination's pdns zone can
	// lack the panel domain's A record (it's the panel's self-record and
	// isn't always carried with the migrated zone), so panel.<zone> returns
	// NXDOMAIN even though the vhost + cert are ready on the new box — the
	// operator loses the panel URL entirely (DNS_PROBE_FINISHED_NXDOMAIN).
	// If this box is authoritative for the parent zone, add/refresh the A
	// record to the current server IP. Runs BEFORE the cert/vhost early-
	// returns below because that failure mode has a valid cert + vhost and
	// only the DNS record missing. Idempotent + best-effort.
	ensurePanelDomainDNS(ctx, domain)

	// Resolve this box's primary public IPv4 once — needed both for the cert
	// self-heal gate below and for any vhost rewrite.
	ip := ""
	if ipOut, err := agent.RunCommand(ctx, "bash", "-c",
		`hostname -I 2>/dev/null | awk '{print $1}'`); err == nil {
		ip = strings.TrimSpace(ipOut.Output)
	}

	// The panel's OWN Let's Encrypt cert can be missing even though a domain +
	// vhost are configured — most commonly right after a server migration / DR
	// restore, where the hosted accounts come across but the panel's self-cert
	// (/etc/letsencrypt/live/<panel-domain>/) does not. In that state nginx
	// can't bring up the panel's :443 block (ReloadNginx even quarantines the
	// dangling-cert vhost), so https://<panel-domain> falls through to another
	// vhost's cert + the default "Welcome" page and the operator loses the
	// panel URL entirely.
	//
	// Pre-3.1.x this method just bailed ("nothing we can do without a cert").
	// Now we self-issue it, but ONLY under tight guards so a boot self-heal can
	// never hammer Let's Encrypt into a rate-limit:
	//   - the domain must already resolve to THIS box (so the HTTP-01 webroot
	//     challenge will actually pass — a failed validation still burns LE's
	//     "5 failures / hostname / hour" budget), and
	//   - we attempt at most once per cooldown window (marker file), so a
	//     crash-looping service can't retry issuance on every restart.
	// Best-effort: any failure is swallowed and the server still comes up.
	justIssued := false
	if !agent.LetsEncryptCertExists(domain) {
		if s.panelCertSelfHealAllowed(ctx, domain, ip) {
			touchPanelCertAttempt()
			email := s.ownerContactEmail(ctx)
			if email == "" {
				email = "admin@" + domain
			}
			issueCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
			_ = agent.IssueLetsEncrypt(issueCtx, domain, email, nil, false)
			cancel()
			justIssued = agent.LetsEncryptCertExists(domain)
		}
		// Still no cert to bind — nothing more we can safely do this boot.
		if !agent.LetsEncryptCertExists(domain) {
			return
		}
	}

	// A cert is present. Make sure the panel vhost actually serves THIS
	// domain's cert on :443. Two broken shapes land here after a migration:
	//   - no :443 block at all (HTTP-only vhost), or
	//   - a :443 block whose cert file had gone missing (so nginx dropped /
	//     quarantined it) and we just reissued.
	vhostPath := "/etc/nginx/sites-enabled/serverpanel"
	expectedCert := fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", domain)
	existing := ""
	if out, cerr := agent.RunCommand(ctx, "bash", "-c",
		fmt.Sprintf("cat %s 2>/dev/null", shellQuote(vhostPath))); cerr == nil && out != nil {
		existing = out.Output
	}
	has443 := strings.Contains(existing, "listen 443")
	servesOurCert := strings.Contains(existing, expectedCert)

	// Already correct and we didn't just mint a fresh cert → leave the vhost
	// (and any custom edits) untouched, matching the conservative behaviour
	// this method has always had.
	if has443 && servesOurCert && !justIssued {
		return
	}

	// Rewrite into HTTPS form only when the vhost isn't already serving our
	// cert on :443. When it IS (we just reissued the cert for an existing :443
	// block whose file had gone missing), skip the rewrite and only reload so
	// nginx picks the restored cert up.
	if !has443 || !servesOurCert {
		availPath := "/etc/nginx/sites-available/serverpanel"
		enabledPath := "/etc/nginx/sites-enabled/serverpanel"
		sslVhost := buildPanelVhostSSL(domain, ip, !maintenanceCatchAllActive(ctx))
		heredoc := fmt.Sprintf("cat > %s << 'NGINX_EOF'\n%s\nNGINX_EOF", shellQuote(availPath), sslVhost)
		if _, werr := agent.RunCommand(ctx, "bash", "-c", heredoc); werr != nil {
			return
		}
		agent.RunCommand(ctx, "ln", "-sf", availPath, enabledPath)
	}
	_ = agent.ReloadNginx(ctx)
}

// panelCertSelfHealCooldown bounds how often the boot-time self-heal may ask
// Let's Encrypt for the panel's own cert, so a crash-looping service can't burn
// the "5 failed validations / hostname / hour" budget.
const panelCertSelfHealCooldown = time.Hour

// panelCertAttemptMarker records the last self-heal issuance attempt (mtime).
const panelCertAttemptMarker = "/var/lib/serverpanel/.panel-cert-selfheal"

// panelCertSelfHealAllowed reports whether a boot-time Let's Encrypt issuance
// for the panel's own domain is both likely to succeed and not rate-limit-risky:
// the domain must already resolve to this box (so HTTP-01 will pass) and the
// cooldown window since the last attempt must have elapsed.
func (s *ConfigService) panelCertSelfHealAllowed(ctx context.Context, domain, ip string) bool {
	if ip == "" || domain == "" {
		return false
	}
	if fi, err := os.Stat(panelCertAttemptMarker); err == nil &&
		time.Since(fi.ModTime()) < panelCertSelfHealCooldown {
		return false
	}
	out, err := agent.RunCommand(ctx, "bash", "-c",
		fmt.Sprintf("dig +short +time=3 +tries=1 %s A 2>/dev/null", shellQuote(domain)))
	if err != nil || out == nil {
		return false
	}
	for _, field := range strings.Fields(out.Output) {
		if strings.TrimSpace(field) == ip {
			return true
		}
	}
	return false
}

// touchPanelCertAttempt stamps the cooldown marker so the next boot won't retry
// issuance until panelCertSelfHealCooldown has passed.
func touchPanelCertAttempt() {
	_ = os.MkdirAll("/var/lib/serverpanel", 0o755)
	now := time.Now()
	if err := os.Chtimes(panelCertAttemptMarker, now, now); err != nil {
		_ = os.WriteFile(panelCertAttemptMarker, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o644)
	}
}

// ownerContactEmail returns the platform owner's (vendor_owner) email for ACME
// registration, or "" when it can't be read.
func (s *ConfigService) ownerContactEmail(ctx context.Context) string {
	if s.db == nil {
		return ""
	}
	qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var u struct {
		Email string `bson:"email"`
	}
	if err := s.db.Collection("users").FindOne(qctx, bson.M{"role": "vendor_owner"}).Decode(&u); err != nil {
		return ""
	}
	return strings.TrimSpace(u.Email)
}

// ensurePanelDomainDNS makes the panel's own access domain resolvable via the
// panel's authoritative PowerDNS, when this box is authoritative for the
// domain's parent zone. It finds the longest matching local zone, and if the
// domain has no A record (or one pointing elsewhere), stamps A -> current
// server IP, bumps the SOA serial, and purges the negative cache. No-op when
// the box isn't authoritative for the zone (ZONE stays empty). Best-effort.
func ensurePanelDomainDNS(ctx context.Context, domain string) {
	ipOut, err := agent.RunCommand(ctx, "bash", "-c",
		`hostname -I 2>/dev/null | awk '{print $1}'`)
	if err != nil {
		return
	}
	ip := strings.TrimSpace(ipOut.Output)
	if ip == "" {
		return
	}
	script := fmt.Sprintf(`set +e
DOMAIN=%s; IP=%s
command -v pdnsutil >/dev/null 2>&1 || exit 0
ZONE=""
for z in $(pdnsutil list-all-zones 2>/dev/null); do
  case "$DOMAIN" in
    "$z") [ ${#z} -gt ${#ZONE} ] && ZONE="$z" ;;
    *".$z") [ ${#z} -gt ${#ZONE} ] && ZONE="$z" ;;
  esac
done
[ -z "$ZONE" ] && exit 0
if [ "$DOMAIN" = "$ZONE" ]; then rel="@"; else rel="${DOMAIN%%.$ZONE}"; fi
have=$(pdnsutil list-zone "$ZONE" 2>/dev/null | awk -v f="$DOMAIN." '$1==f && $4=="A"{print $5; exit}')
if [ "$have" != "$IP" ]; then
  pdnsutil replace-rrset "$ZONE" "$rel" A 300 "$IP" >/dev/null 2>&1
  pdnsutil increase-serial "$ZONE" >/dev/null 2>&1
  pdns_control purge "$DOMAIN" >/dev/null 2>&1
  pdns_control purge "$DOMAIN." >/dev/null 2>&1
fi`, shellQuote(domain), shellQuote(ip))
	agent.RunCommand(ctx, "bash", "-c", script)
}

// UpdatePanelDomain points a new domain at the panel UI. The flow:
//
//  1. Validate the domain format.
//  2. Confirm DNS points at this server (best-effort A-record check).
//  3. Rewrite /etc/nginx/sites-available/serverpanel with the new server_name.
//  4. Reload nginx so the HTTP vhost responds on the new domain.
//  5. If issueSSL is true, run certbot --webroot to obtain a cert
//     (served out of /var/www/certbot, exposed by the panel vhost's
//     /.well-known/acme-challenge/ location).
//  6. Update /opt/serverpanel/.env DOMAIN= so the backend knows its
//     canonical URL (used in email links, SSO tokens, etc.).
//
// Returns the resulting state so the UI can show success/failure per step.
func (s *ConfigService) UpdatePanelDomain(ctx context.Context, domain string, issueSSL bool, email string) (map[string]interface{}, error) {
	domain = strings.TrimSpace(strings.ToLower(domain))
	if domain == "" {
		return nil, fmt.Errorf("domain is required")
	}
	if !panelDomainRe.MatchString(domain) {
		return nil, fmt.Errorf("invalid domain format: %s", domain)
	}

	// Detect the server's IP so we can (a) show it in the response,
	// (b) warn the admin if DNS resolves elsewhere, and (c) bake it
	// into the panel vhost's server_name list so requests by IP still
	// reach the panel.
	serverIP := ""
	if out, err := agent.RunCommand(ctx, "bash", "-c",
		`hostname -I 2>/dev/null | awk '{print $1}'`); err == nil {
		serverIP = strings.TrimSpace(out.Output)
	}

	// Best-effort DNS check: look up the A record and warn (don't fail) if
	// it doesn't match the server IP yet. Propagation can take minutes and
	// we don't want to block the admin from configuring nginx early.
	dnsMatches := false
	dnsResolvedTo := ""
	if out, err := agent.RunCommand(ctx, "bash", "-c",
		fmt.Sprintf(`dig +short A %s @8.8.8.8 2>/dev/null | head -1`, shellQuote(domain))); err == nil {
		dnsResolvedTo = strings.TrimSpace(out.Output)
		if dnsResolvedTo != "" && dnsResolvedTo == serverIP {
			dnsMatches = true
		}
	}

	// Write the new nginx vhost. We write to a fixed filename
	// (serverpanel) so there's only ever one panel vhost, regardless of
	// how many times the domain is changed.
	//
	// Don't claim default_server if the maintenance catch-all already
	// owns it (server is in maintenance mode) — otherwise nginx fails to
	// reload with a duplicate-default_server error and the whole update
	// is rejected. DisableServer restores it when maintenance ends.
	panelDefaultServer := !maintenanceCatchAllActive(ctx)
	vhost := buildPanelVhost(domain, serverIP, panelDefaultServer)
	availPath := "/etc/nginx/sites-available/serverpanel"
	enabledPath := "/etc/nginx/sites-enabled/serverpanel"
	heredoc := fmt.Sprintf("cat > %s << 'NGINX_EOF'\n%s\nNGINX_EOF", shellQuote(availPath), vhost)
	if _, err := agent.RunCommand(ctx, "bash", "-c", heredoc); err != nil {
		return nil, fmt.Errorf("failed to write nginx vhost: %w", err)
	}
	// Make sure the site is enabled
	agent.RunCommand(ctx, "ln", "-sf", availPath, enabledPath)

	if err := agent.ReloadNginx(ctx); err != nil {
		return nil, fmt.Errorf("nginx reload failed: %w", err)
	}

	// Persist the domain in .env so the backend picks it up on restart
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		`sed -i 's|^DOMAIN=.*|DOMAIN=%s|' /opt/serverpanel/.env || echo 'DOMAIN=%s' >> /opt/serverpanel/.env`,
		domain, domain))

	// Mirror into DB so the UI's GET /config returns the latest value
	// immediately without re-reading .env.
	s.db.Collection(database.ColServerConfig).UpdateOne(ctx,
		bson.M{"key": "panel_domain"},
		bson.M{"$set": bson.M{"key": "panel_domain", "value": domain, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)

	result := map[string]interface{}{
		"domain":          domain,
		"server_ip":       serverIP,
		"dns_matches":     dnsMatches,
		"dns_resolved_to": dnsResolvedTo,
		"ssl_active":      false,
	}

	if issueSSL {
		if email == "" {
			email = "admin@" + domain
		}
		sslErr := agent.IssueLetsEncrypt(ctx, domain, email, nil, false)
		if sslErr == nil {
			// certbot --webroot doesn't rewrite the vhost the way the
			// legacy --nginx plugin did, so we write the SSL variant
			// ourselves: :80 serves the ACME webroot + redirects the
			// panel host to https, :443 proxies into the backend.
			sslVhost := buildPanelVhostSSL(domain, serverIP, panelDefaultServer)
			heredocSSL := fmt.Sprintf("cat > %s << 'NGINX_EOF'\n%s\nNGINX_EOF", shellQuote(availPath), sslVhost)
			if _, werr := agent.RunCommand(ctx, "bash", "-c", heredocSSL); werr != nil {
				result["ssl_error"] = fmt.Sprintf("cert issued but vhost rewrite failed: %s", werr)
			} else if rerr := agent.ReloadNginx(ctx); rerr != nil {
				result["ssl_error"] = fmt.Sprintf("cert issued but nginx reload failed: %s", rerr)
			} else {
				result["ssl_active"] = true
			}
		} else {
			result["ssl_error"] = sslErr.Error()
			// Don't fail the whole request — HTTP still works, admin can
			// retry SSL once DNS propagates.
		}
	}

	return result, nil
}

// PanelSSLState describes the panel domain's TLS certificate as the UI
// renders it: which domain it's bound to, issuer, expiry, and the live
// cert path on disk. ssl_active==false means no cert exists, the
// remaining fields are blank.
type PanelSSLState struct {
	Domain        string `json:"domain"`
	SSLActive     bool   `json:"ssl_active"`
	Issuer        string `json:"issuer,omitempty"`
	IssuedAt      string `json:"issued_at,omitempty"`
	ExpiresAt     string `json:"expires_at,omitempty"`
	DaysRemaining int    `json:"days_remaining,omitempty"`
	CertPath      string `json:"cert_path,omitempty"`
	KeyPath       string `json:"key_path,omitempty"`
	IsIPDomain    bool   `json:"is_ip_domain"`
}

// ipv4Re matches a bare dotted-quad address. Used to refuse Let's
// Encrypt issuance when the panel "domain" is actually a raw IP — LE
// won't issue for IPs, so we surface a clear error in the UI rather
// than letting certbot fail with an opaque DNS error.
var ipv4Re = regexp.MustCompile(`^([0-9]{1,3}\.){3}[0-9]{1,3}$`)

// GetPanelSSL returns the current TLS state for the panel's vhost. Pure
// read — no certbot call, no nginx reload. Used by the UI to render
// the "SSL Certificate" card.
func (s *ConfigService) GetPanelSSL(ctx context.Context) (*PanelSSLState, error) {
	state := &PanelSSLState{}

	// Look up the current panel domain from .env. Same source as
	// GetPanelDomain so the two endpoints agree even if mongo drifted.
	if out, err := agent.RunCommand(ctx, "bash", "-c",
		`grep -E '^DOMAIN=' /opt/serverpanel/.env 2>/dev/null | head -1 | cut -d= -f2-`); err == nil {
		state.Domain = strings.TrimSpace(out.Output)
	}
	if state.Domain == "" {
		return state, nil
	}
	state.IsIPDomain = ipv4Re.MatchString(state.Domain)

	live := fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", state.Domain)
	if _, err := agent.RunCommand(ctx, "test", "-f", live); err != nil {
		// no cert
		return state, nil
	}
	state.SSLActive = true
	state.CertPath = live
	state.KeyPath = fmt.Sprintf("/etc/letsencrypt/live/%s/privkey.pem", state.Domain)

	// Pull issuer + dates straight from the cert via openssl. Avoids
	// shelling out to certbot (slow, and certbot insists on a full lock
	// dance every call).
	if r, err := agent.RunCommand(ctx, "openssl", "x509", "-in", live, "-noout", "-issuer", "-startdate", "-enddate"); err == nil && r != nil {
		for _, ln := range strings.Split(r.Output, "\n") {
			ln = strings.TrimSpace(ln)
			switch {
			case strings.HasPrefix(ln, "issuer="):
				state.Issuer = strings.TrimSpace(strings.TrimPrefix(ln, "issuer="))
			case strings.HasPrefix(ln, "notBefore="):
				if t, perr := time.Parse("Jan _2 15:04:05 2006 MST", strings.TrimSpace(strings.TrimPrefix(ln, "notBefore="))); perr == nil {
					state.IssuedAt = t.Format(time.RFC3339)
				}
			case strings.HasPrefix(ln, "notAfter="):
				if t, perr := time.Parse("Jan _2 15:04:05 2006 MST", strings.TrimSpace(strings.TrimPrefix(ln, "notAfter="))); perr == nil {
					state.ExpiresAt = t.Format(time.RFC3339)
					state.DaysRemaining = int(time.Until(t).Hours() / 24)
				}
			}
		}
	}
	return state, nil
}

// InstallPanelSSL issues (or reissues) a Let's Encrypt certificate for
// the panel's CURRENT domain — used when the operator first connected
// the panel without SSL and now wants to flip it on, or wants to force
// a fresh cert. Uses the same --webroot path as the rest of the
// system so /var/www/certbot is the single source of truth for ACME
// challenges.
//
// forceRenew=true asks certbot to reissue even if the existing cert
// has weeks of life left (useful when the cert is for the wrong
// hostname after a panel-domain change).
//
// Refuses to run when the panel is currently bound to a raw IP — LE
// can't issue for IPs, and falling through to certbot just produces a
// confusing "no valid IP authentication" error in the UI.
func (s *ConfigService) InstallPanelSSL(ctx context.Context, email string, forceRenew bool) (*PanelSSLState, error) {
	current, err := s.GetPanelSSL(ctx)
	if err != nil {
		return nil, err
	}
	if current.Domain == "" {
		return nil, fmt.Errorf("no panel domain configured — set one under Panel Access Domain first")
	}
	if current.IsIPDomain {
		return nil, fmt.Errorf("Let's Encrypt does not issue certificates for IP addresses (%s) — connect a real domain first", current.Domain)
	}

	if email == "" {
		// Fall back to the saved contact email; if neither is set, use a
		// safe per-domain default.
		var cfg bson.M
		s.db.Collection(database.ColServerConfig).FindOne(ctx, bson.M{"key": "contact_email"}).Decode(&cfg)
		if v, ok := cfg["value"].(string); ok {
			email = strings.TrimSpace(v)
		}
		if email == "" {
			email = "admin@" + current.Domain
		}
	}

	// Ensure the panel vhost has the ACME location BEFORE certbot runs.
	// If the vhost was hand-edited or stale, /.well-known/acme-challenge/
	// won't reach /var/www/certbot and the challenge will 404. Rewriting
	// to the canonical HTTP-only buildPanelVhost is the safe path: we
	// just rebuild the SSL variant after the cert lands.
	serverIP := ""
	if out, err := agent.RunCommand(ctx, "bash", "-c",
		`hostname -I 2>/dev/null | awk '{print $1}'`); err == nil {
		serverIP = strings.TrimSpace(out.Output)
	}
	availPath := "/etc/nginx/sites-available/serverpanel"
	panelDefaultServer := !maintenanceCatchAllActive(ctx)
	httpVhost := buildPanelVhost(current.Domain, serverIP, panelDefaultServer)
	heredoc := fmt.Sprintf("cat > %s << 'NGINX_EOF'\n%s\nNGINX_EOF", shellQuote(availPath), httpVhost)
	if _, werr := agent.RunCommand(ctx, "bash", "-c", heredoc); werr != nil {
		return nil, fmt.Errorf("failed to stage HTTP vhost for ACME challenge: %w", werr)
	}
	if rerr := agent.ReloadNginx(ctx); rerr != nil {
		return nil, fmt.Errorf("nginx reload before ACME failed: %w", rerr)
	}

	// Run certbot. If forceRenew, ask it to ignore the "not yet due for
	// renewal" gate by passing --force-renewal.
	additionalDomains := []string{}
	if forceRenew {
		// IssueLetsEncrypt doesn't expose --force-renewal, so we build the
		// same --webroot args plus the force flag and run them through
		// agent.RunCertbot — the serialized, lock/transient-retry certbot
		// entry point (never a raw RunCommand(ctx, "certbot", ...)).
		args := []string{
			"certonly", "--webroot", "-w", "/var/www/certbot",
			"--non-interactive", "--agree-tos",
			"--cert-name", current.Domain,
			"--force-renewal",
			"-m", email, "-d", current.Domain,
		}
		if _, err := agent.RunCertbot(ctx, args...); err != nil {
			return nil, fmt.Errorf("certbot --force-renewal failed: %w", err)
		}
	} else {
		if err := agent.IssueLetsEncrypt(ctx, current.Domain, email, additionalDomains, false); err != nil {
			return nil, fmt.Errorf("certbot failed: %w", err)
		}
	}

	// Cert is on disk — rewrite the vhost to the SSL variant.
	sslVhost := buildPanelVhostSSL(current.Domain, serverIP, panelDefaultServer)
	heredocSSL := fmt.Sprintf("cat > %s << 'NGINX_EOF'\n%s\nNGINX_EOF", shellQuote(availPath), sslVhost)
	if _, werr := agent.RunCommand(ctx, "bash", "-c", heredocSSL); werr != nil {
		return nil, fmt.Errorf("cert issued but vhost rewrite failed: %w", werr)
	}
	if rerr := agent.ReloadNginx(ctx); rerr != nil {
		return nil, fmt.Errorf("cert issued but nginx reload failed: %w", rerr)
	}

	return s.GetPanelSSL(ctx)
}

// shellQuote wraps s in POSIX single-quotes, escaping any embedded single
// quote with the standard '\'' sequence.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// hostGuard returns the nginx `if ($host !~ ...) { return 404; }` block
// that lets the panel vhost be the catch-all default_server while still
// rejecting unknown hostnames. Without this, a vendor whose domain was
// purged (or any never-configured DNS A record pointing here) silently
// gets the panel login page on its hostname — a security + UX leak.
//
// Allowlist = panel domain + server IP. Anything else returns 404 with
// nginx's default error page; the panel never appears.
func hostGuard(domain, serverIP string) string {
	allowed := []string{regexp.QuoteMeta(domain)}
	if serverIP != "" && serverIP != domain {
		allowed = append(allowed, regexp.QuoteMeta(serverIP))
	}
	// The ACME HTTP-01 path is deliberately EXEMPT from the guard.
	//
	// A server-level "if (...) { return 404; }" is evaluated in nginx's
	// REWRITE phase — before any location is selected — so the plain guard
	// used until v3.1.178 also killed /.well-known/acme-challenge/ requests,
	// even though the acme location sits above it and its comment promises it
	// "stays accessible regardless of host". The effect was invisible until
	// renewal time: every hostname WITHOUT its own vhost (mail.<domain> and
	// friends, which fall through to this default_server) failed HTTP-01 with
	// "Some challenges have failed", so their certificates could never renew
	// and marched to expiry. nginx forbids nested ifs, so the exemption uses
	// the standard flag-variable idiom.
	return fmt.Sprintf(
		"    set $bz_badhost 0;\n"+
			"    if ($host !~* ^(%s)$) { set $bz_badhost 1; }\n"+
			"    if ($request_uri ~ ^/\\.well-known/acme-challenge/) { set $bz_badhost 0; }\n"+
			"    if ($bz_badhost) { return 404; }\n",
		strings.Join(allowed, "|"),
	)
}

// maintenanceCatchAllActive reports whether the nginx maintenance
// catch-all (/etc/nginx/conf.d/maintenance.conf, written by
// MaintenanceService.EnableServer) is present AND claims `default_server`.
// While it is, nothing else may emit `listen ... default_server` on the
// same address or nginx refuses to load ("a duplicate default server for
// 0.0.0.0:80"). Every panel-vhost writer consults this so a panel-domain
// change / SSL install / startup reconcile performed *during* maintenance
// produces a vhost that coexists with the catch-all instead of colliding
// with it. When maintenance is later disabled, DisableServer re-adds
// default_server to the live panel vhost.
func maintenanceCatchAllActive(ctx context.Context) bool {
	out, err := agent.RunCommand(ctx, "bash", "-c",
		`grep -qE 'default_server' /etc/nginx/conf.d/maintenance.conf 2>/dev/null && echo yes`)
	// grep exits non-zero when the file is absent or has no default_server
	// line — RunCommand surfaces that as err, meaning "not active".
	return err == nil && strings.TrimSpace(out.Output) == "yes"
}

// buildPanelVhost produces the /etc/nginx/sites-available/serverpanel
// content for a given domain. Keeps webmail + websocket + main proxy,
// identical shape to the install.sh template. Marked default_server so
// requests by raw IP (or any Host that doesn't match a vendor vhost)
// land on the panel instead of a random vendor's public_html — but
// hostGuard above 404s any host that isn't the panel domain or the
// server IP, so a deleted-but-still-DNS-pointing domain doesn't leak
// the panel UI on its hostname.
func buildPanelVhost(domain, serverIP string, defaultServer bool) string {
	names := domain
	if serverIP != "" && serverIP != domain {
		names = domain + " " + serverIP
	}
	names += " _"
	guard := hostGuard(domain, serverIP)
	// While the maintenance catch-all (/etc/nginx/conf.d/maintenance.conf)
	// owns `default_server` on :80, the panel vhost must NOT also claim it
	// or nginx refuses to reload with "a duplicate default server for
	// 0.0.0.0:80". Callers pass defaultServer=false in that window.
	ds := ""
	if defaultServer {
		ds = " default_server"
	}
	return fmt.Sprintf(`server {
    listen 80%s;
    server_name %s;
    client_max_body_size 500M;
    client_body_timeout 600s;
    client_header_timeout 60s;
    send_timeout 600s;

    # Let's Encrypt HTTP-01 challenge — certbot --webroot writes files
    # here; LE fetches them before the rest of the panel vhost runs.
    # Stays accessible regardless of host so renewal works for any
    # cert whose A record points here.
    location ^~ /.well-known/acme-challenge/ {
        root /var/www/certbot;
        default_type "text/plain";
        try_files $uri =404;
    }

    # Reject any host that isn't the panel domain or the server IP.
    # Without this, a vendor whose vhost was deleted (DNS A still
    # points at us) would silently get the panel login on its own
    # hostname.
%s
    # Roundcube Webmail
    location ^~ /webmail/ {
        alias /var/lib/roundcube/public_html/;
        index index.php;

        location ~ ^/webmail/(.+\.php)$ {
            alias /var/lib/roundcube/public_html/$1;
            include fastcgi_params;
            fastcgi_pass unix:/var/run/php/php8.2-fpm.sock;
            fastcgi_param SCRIPT_FILENAME /var/lib/roundcube/public_html/$1;
            fastcgi_intercept_errors on;
        }

        location ~ /\. { deny all; }
    }

    # WebSocket support
    location /ws/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_read_timeout 3600s;
    }

    # Main panel
    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 86400;
    }
}
`, ds, names, guard)
}

// buildPanelVhostSSL mirrors buildPanelVhost but with HTTPS. Two server
// blocks, both marked default_server with (domain, IP, _) in server_name
// so the panel is reachable by domain AND raw IP AND any unknown host:
//
//   :80  — serves the panel directly when the caller came in by IP or an
//          unknown host (so `http://<IP>/` works without a cert warning);
//          redirects only the panel hostname to HTTPS. Keeps /.well-known/
//          acme-challenge/ working for renewals.
//   :443 — serves the panel with the Let's Encrypt cert. Cert CN is
//          <domain>, so `https://<IP>/` shows a cert-name-mismatch warning
//          but still serves after bypass — this is the best we can do
//          without a dedicated IP cert.
//
// The locations inside the :80 block mirror the :443 block so the panel
// is fully functional on both schemes, not just a redirect.
func buildPanelVhostSSL(domain, serverIP string, defaultServer bool) string {
	names := domain
	if serverIP != "" && serverIP != domain {
		names = domain + " " + serverIP
	}
	names += " _"
	// Shared location body — webmail + phpmyadmin + ws + main proxy.
	// Same content under both :80 and :443 so raw-IP access (HTTP) and
	// domain access (HTTPS) both land on the full panel surface.
	locationsBody := `    # Roundcube Webmail
    location ^~ /webmail/ {
        alias /var/lib/roundcube/public_html/;
        index index.php;

        location ~ ^/webmail/(.+\.php)$ {
            alias /var/lib/roundcube/public_html/$1;
            include fastcgi_params;
            fastcgi_pass unix:/var/run/php/php8.2-fpm.sock;
            fastcgi_param SCRIPT_FILENAME /var/lib/roundcube/public_html/$1;
            fastcgi_intercept_errors on;
        }

        location ~ /\. { deny all; }
    }

    include /etc/nginx/snippets/phpmyadmin.conf;

    location /ws/ {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_read_timeout 3600s;
    }

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_request_buffering off;
        proxy_connect_timeout 60s;
        proxy_send_timeout 600s;
        proxy_read_timeout 86400;
    }
`

	guard := hostGuard(domain, serverIP)
	// Suppress default_server while the maintenance catch-all owns it
	// (see buildPanelVhost). Both the :80 and :443 panel blocks honor it.
	ds := ""
	if defaultServer {
		ds = " default_server"
	}
	return fmt.Sprintf(`server {
    listen 80%s;
    server_name %s;
    client_max_body_size 500M;
    client_body_timeout 600s;
    client_header_timeout 60s;
    send_timeout 600s;

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/certbot;
        default_type "text/plain";
        try_files $uri =404;
    }

    # Reject any host that isn't the panel domain or the server IP.
    # Without this guard, a vendor whose vhost was deleted (DNS A still
    # points here) gets the panel UI on its own hostname.
%s
    if ($host = "%s") { return 301 https://%s$request_uri; }

%s}

server {
    listen 443 ssl%s;
    server_name %s;
    client_max_body_size 500M;
    client_body_timeout 600s;
    client_header_timeout 60s;
    send_timeout 600s;

    ssl_certificate /etc/letsencrypt/live/%s/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/%s/privkey.pem;
    include /etc/nginx/snippets/betazen-ssl.conf;

    # Same host guard as :80 — purged-vendor hostnames whose DNS still
    # points here get 404 instead of the panel login.
%s
%s}
`, ds, names, guard, domain, domain, locationsBody, ds, names, domain, domain, guard, locationsBody)
}

// ReassignServerIP rewrites every record the panel owns that embeds a
// server IP so a whole server can migrate to a new public address with
// one call. Scope:
//
//  1. DNS — every A record pointing at oldIP is rewritten to newIP, both
//     in PowerDNS (pdnsutil replace-rrset) and in MongoDB. AAAA records
//     equal to the inferred old server IPv6 are rewritten to this host's
//     IPv6 (see the oldIP6/newIP6 detection below). Any SPF TXT
//     (v=spf1 ... ip4:<oldIP>[/NN] ...) has its ip4: token rewritten with
//     a boundary-aware match.
//  2. DB mirrors — domains.server_ip and dns_zones.server_ip fields.
//  3. /opt/serverpanel/.env SERVER_IP — rewritten so a backend restart
//     picks up the new value.
//  4. Panel nginx vhost (serverpanel) — server_name IP token swapped.
//  5. pure-ftpd ForcePassiveIP — rewritten + service bounced so passive
//     FTP hands clients the new IP instead of the dead box's.
//
// What is intentionally NOT rewritten:
//   - Let's Encrypt cert files (domain-based, no IP inside).
//   - OpenDKIM config (domain-based).
//   - Postfix main.cf (inet_interfaces=all, no hard-coded IP).
//   - Vendor vhosts (we generate them without IPs; user-customised ones
//     would need manual review anyway).
//
// Returns a summary the UI can show so the operator knows what was
// touched without having to diff the system afterwards.
func (s *ConfigService) ReassignServerIP(ctx context.Context, oldIP, newIP string) (map[string]interface{}, error) {
	oldIP = strings.TrimSpace(oldIP)
	newIP = strings.TrimSpace(newIP)
	if newIP == "" {
		return nil, fmt.Errorf("new_ip is required")
	}
	// Auto-detect old IP if caller didn't supply one.
	if oldIP == "" {
		if out, err := agent.RunCommand(ctx, "bash", "-c",
			`hostname -I 2>/dev/null | awk '{print $1}'`); err == nil {
			oldIP = strings.TrimSpace(out.Output)
		}
	}
	if oldIP == "" {
		return nil, fmt.Errorf("old_ip could not be detected; pass it explicitly")
	}
	if oldIP == newIP {
		return map[string]interface{}{
			"old_ip": oldIP, "new_ip": newIP,
			"note": "old and new IP are the same — nothing to do",
		}, nil
	}

	summary := map[string]interface{}{
		"old_ip":                 oldIP,
		"new_ip":                 newIP,
		"a_records":              0,
		"aaaa_records":           0,
		"spf_txt":                0,
		"domains":                0,
		"dns_zones":              0,
		"ns_restamped":           0,
		"soa_restamped":          0,
		"env_patched":            false,
		"vhost_patched":          false,
		"ftp_passive_ip_patched": false,
	}

	// IPv6 rewrite is a separate (oldIP6 → newIP6) mapping from the IPv4
	// pair. We never stored the server's IPv6, so we infer the OLD one from
	// the most common AAAA value across the panel's zones (apex/mail/www of
	// every hosted domain all point at the server's v6) and detect the NEW
	// one from this host. A lone user AAAA pointing elsewhere is a minority
	// value and is left untouched, mirroring how the A sweep only rewrites
	// records equal to oldIP.
	var newIP6, oldIP6 string
	if out, err := agent.RunCommand(ctx, "bash", "-c",
		`ip -6 addr show scope global 2>/dev/null | awk '/inet6/{print $2}' | cut -d/ -f1 | grep -v '^fe80' | head -n1`); err == nil {
		newIP6 = strings.TrimSpace(out.Output)
	}
	if newIP6 != "" {
		aggr := bson.A{
			bson.M{"$match": bson.M{"type": "AAAA"}},
			bson.M{"$group": bson.M{"_id": "$value", "n": bson.M{"$sum": 1}}},
			bson.M{"$sort": bson.M{"n": -1}},
			bson.M{"$limit": 1},
		}
		if cur, err := s.db.Collection(database.ColDNSRecords).Aggregate(ctx, aggr); err == nil {
			var rows []bson.M
			cur.All(ctx, &rows)
			if len(rows) > 0 {
				if v, ok := rows[0]["_id"].(string); ok {
					oldIP6 = strings.TrimSpace(v)
				}
			}
		}
		if oldIP6 == newIP6 {
			oldIP6 = "" // nothing to do
		}
		summary["old_ip6"] = oldIP6
		summary["new_ip6"] = newIP6
	}

	// SPF rewrite is boundary-aware: matches ip4:<oldIP> and ip4:<oldIP>/NN
	// but NOT ip4:<oldIP>0 (e.g. oldIP 1.2.3.4 must not rewrite 1.2.3.40).
	spfRe := regexp.MustCompile(`ip4:` + regexp.QuoteMeta(oldIP) + `(/\d{1,3})?\b`)
	// Canonical nameservers this panel advertises — the operator-configured list
	// (Server Settings → Nameservers), defaulting to the built-in pair. Kept in
	// sync with agent.CreateDNSZone + the transfer DNS step. When ReassignServerIP
	// runs after a transfer it re-stamps NS+SOA on every zone so stale source-side
	// NS values (e.g. ns1.sourcepanel.com the pre-fix transfer code carried across)
	// don't keep advertising the wrong nameservers to the world.
	canonicalNS := s.GetNameservers(ctx)

	// 1a. PowerDNS: rewrite A and SPF records across every zone. pdnsutil
	// list-all-zones gives us a newline-delimited zone list; inside each
	// we list the RRSET and swap matching values in place.
	if r, err := agent.RunCommand(ctx, "pdnsutil", "list-all-zones"); err == nil && r != nil {
		for _, zone := range strings.Split(strings.TrimSpace(r.Output), "\n") {
			zone = strings.TrimSpace(zone)
			if zone == "" {
				continue
			}
			// Re-stamp SOA + NS so transfer-imported zones (which may
			// carry the source's nameservers) start advertising this
			// panel's NS values. Idempotent: replace-rrset overwrites
			// whatever was there, add-record duplicates harmlessly
			// pruned by the loop below.
			soa := fmt.Sprintf("%s hostmaster.%s 1 10800 3600 604800 3600", canonicalNS[0], zone)
			if _, e := agent.RunCommand(ctx, "pdnsutil", "replace-rrset", zone, "", "SOA", "3600", soa); e == nil {
				summary["soa_restamped"] = summary["soa_restamped"].(int) + 1
			}
			// Drop existing NS rrset at apex then re-add the canonical
			// list. Avoids accumulating stale NS values across runs.
			agent.RunCommand(ctx, "pdnsutil", "delete-rrset", zone, "@", "NS")
			for _, ns := range canonicalNS {
				agent.RunCommand(ctx, "pdnsutil", "add-record", zone, "@", "NS", "3600", ns)
			}
			summary["ns_restamped"] = summary["ns_restamped"].(int) + 1
			zr, zerr := agent.RunCommand(ctx, "pdnsutil", "list-zone", zone)
			if zerr != nil || zr == nil {
				continue
			}
			for _, line := range strings.Split(zr.Output, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "$") {
					continue
				}
				fields := strings.Fields(line)
				if len(fields) < 4 {
					continue
				}
				name, recType, value := fields[0], strings.ToUpper(fields[3]), strings.Join(fields[4:], " ")
				// Strip trailing dot on name for pdnsutil calls below.
				trimName := strings.TrimSuffix(name, "."+zone+".")
				trimName = strings.TrimSuffix(trimName, ".")
				if trimName == zone || trimName == "" {
					trimName = "@"
				}
				switch recType {
				case "A":
					if value == oldIP {
						agent.RunCommand(ctx, "pdnsutil", "replace-rrset", zone, trimName, "A", "3600", newIP)
						summary["a_records"] = summary["a_records"].(int) + 1
					}
				case "AAAA":
					if oldIP6 != "" && value == oldIP6 {
						agent.RunCommand(ctx, "pdnsutil", "replace-rrset", zone, trimName, "AAAA", "3600", newIP6)
						summary["aaaa_records"] = summary["aaaa_records"].(int) + 1
					}
				case "TXT":
					if strings.Contains(value, "v=spf1") && spfRe.MatchString(value) {
						newVal := spfRe.ReplaceAllString(value, "ip4:"+newIP+"$1")
						agent.RunCommand(ctx, "pdnsutil", "replace-rrset", zone, trimName, "TXT", "3600", newVal)
						summary["spf_txt"] = summary["spf_txt"].(int) + 1
					}
				}
			}
			agent.RunCommand(ctx, "pdnsutil", "increase-serial", zone)
		}
		agent.RunCommand(ctx, "pdns_control", "reload")
	}

	// 1b. MongoDB DNS records: same rewrites so the UI's DNS editor
	// shows the new IP without waiting for a reimport.
	recRes, _ := s.db.Collection(database.ColDNSRecords).UpdateMany(ctx,
		bson.M{"type": "A", "value": oldIP},
		bson.M{"$set": bson.M{"value": newIP, "updated_at": time.Now()}})
	if recRes != nil {
		summary["db_a_records"] = recRes.ModifiedCount
	}
	// AAAA: same rewrite against the inferred old server IPv6.
	if oldIP6 != "" {
		if r6, err := s.db.Collection(database.ColDNSRecords).UpdateMany(ctx,
			bson.M{"type": "AAAA", "value": oldIP6},
			bson.M{"$set": bson.M{"value": newIP6, "updated_at": time.Now()}}); err == nil && r6 != nil {
			summary["db_aaaa_records"] = r6.ModifiedCount
		}
	}
	// SPF TXT uses $regex as a coarse filter, then the boundary-aware regex
	// for the actual rewrite (so ip4:<oldIP>0 isn't mangled).
	if cur, err := s.db.Collection(database.ColDNSRecords).Find(ctx, bson.M{
		"type":  "TXT",
		"value": bson.M{"$regex": "ip4:" + regexp.QuoteMeta(oldIP)},
	}); err == nil {
		defer cur.Close(ctx)
		var recs []models.DNSRecord
		cur.All(ctx, &recs)
		changed := 0
		for _, r := range recs {
			newVal := spfRe.ReplaceAllString(r.Value, "ip4:"+newIP+"$1")
			if newVal == r.Value {
				continue
			}
			s.db.Collection(database.ColDNSRecords).UpdateByID(ctx, r.ID,
				bson.M{"$set": bson.M{"value": newVal, "updated_at": time.Now()}})
			changed++
		}
		summary["db_spf_txt"] = changed
	}

	// 2. Mirror the new IP into domains.server_ip + dns_zones.server_ip
	// so list endpoints return the current value.
	if r, err := s.db.Collection(database.ColDomains).UpdateMany(ctx,
		bson.M{"server_ip": oldIP},
		bson.M{"$set": bson.M{"server_ip": newIP, "updated_at": time.Now()}}); err == nil && r != nil {
		summary["domains"] = r.ModifiedCount
	}
	if r, err := s.db.Collection(database.ColDNSZones).UpdateMany(ctx,
		bson.M{"server_ip": oldIP},
		bson.M{"$set": bson.M{"server_ip": newIP, "updated_at": time.Now()}}); err == nil && r != nil {
		summary["dns_zones"] = r.ModifiedCount
	}
	// Refresh the cached DNS-resolution fields. domains.resolved_ip (and its
	// ip_matches_server flag) is the panel's cached "does this domain point at
	// my server?" answer, populated by the preflight probe. After a migration
	// it still holds the SOURCE IP, so the Domains page shows every migrated
	// domain as "pointing to old IP" even though public DNS now resolves to
	// the new server. The A-record sweep above already repointed the actual
	// DNS; mirror the new IP into the cache so the UI matches reality (a full
	// re-probe happens on the next whois/preflight cycle regardless). Without
	// this, "many subdomains still show the old IP" after every migration.
	if r, err := s.db.Collection(database.ColDomains).UpdateMany(ctx,
		bson.M{"resolved_ip": oldIP},
		bson.M{"$set": bson.M{"resolved_ip": newIP, "ip_matches_server": true, "updated_at": time.Now()}}); err == nil && r != nil {
		summary["domains_resolved_ip"] = r.ModifiedCount
	}
	if oldIP6 != "" && newIP6 != "" {
		s.db.Collection(database.ColDomains).UpdateMany(ctx,
			bson.M{"resolved_ip": oldIP6},
			bson.M{"$set": bson.M{"resolved_ip": newIP6, "ip_matches_server": true, "updated_at": time.Now()}})
	}

	// 3. /opt/serverpanel/.env SERVER_IP — a backend restart picks this
	// up; we don't restart here because the caller may want to inspect
	// the summary first and restart manually from the UI.
	if _, err := agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		"sed -i 's|^SERVER_IP=.*|SERVER_IP=%s|' /opt/serverpanel/.env 2>/dev/null && grep '^SERVER_IP=' /opt/serverpanel/.env",
		newIP)); err == nil {
		summary["env_patched"] = true
	}

	// 4. Panel nginx vhost — swap the IP token in server_name so the
	// raw-IP catch-all still lands on the panel after a DNS change.
	// Only rewrites exact tokens; untouched if the file was hand-edited
	// to a different shape.
	if _, err := agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		`sed -i 's|\b%s\b|%s|g' /etc/nginx/sites-available/serverpanel 2>/dev/null && nginx -t 2>/dev/null && systemctl reload nginx`,
		regexp.QuoteMeta(oldIP), newIP)); err == nil {
		summary["vhost_patched"] = true
	}

	// 5. pure-ftpd ForcePassiveIP — passive FTP hands the client this IP for
	// the data connection. install.sh seeds it with the original SERVER_IP;
	// after a migration a stale value makes every passive transfer hang
	// because the client tries to open the data channel to the dead box.
	// Rewrite it to the new IP and bounce pure-ftpd so it takes effect.
	if _, err := agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		`if [ -f /etc/pure-ftpd/conf/ForcePassiveIP ]; then echo '%s' > /etc/pure-ftpd/conf/ForcePassiveIP && (systemctl restart pure-ftpd 2>/dev/null || true); fi`,
		newIP)); err == nil {
		summary["ftp_passive_ip_patched"] = true
	}

	// Persist the change to the server_config doc so GetAll reflects it.
	s.db.Collection(database.ColServerConfig).UpdateOne(ctx,
		bson.M{"key": "server_ip"},
		bson.M{"$set": bson.M{"key": "server_ip", "value": newIP, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)

	// Append to the stable server-identity row's ip_history. This is the single
	// IP-change chokepoint (manual reassign AND the post-transfer migration
	// sweep both land here), so every address change is recorded in one place
	// without touching the mutable IP fields above. Best-effort — non-fatal.
	_ = AppendServerIPHistory(ctx, s.db, oldIP, newIP, "reassign-ip")

	// Cloudflare: repoint the WEB origin records of Cloudflare-managed zones
	// from oldIP → newIP. Mail records (mail-A / SPF / MX / DKIM / DMARC) are
	// protected and never touched. Best-effort — a Cloudflare hiccup must not
	// fail the local reassignment, so errors are logged, not returned.
	if s.cloudflare != nil {
		if n, err := s.cloudflare.UpdateWebRecordsForServerIPChange(ctx, oldIP, newIP); err != nil {
			summary["cloudflare_error"] = err.Error()
		} else {
			summary["cloudflare_web_records"] = n
		}
		// IPv6 sibling: repoint Cloudflare AAAA web origins too when we
		// inferred a v6 pair above (dual-stack servers). No-op otherwise.
		if oldIP6 != "" && newIP6 != "" {
			if n6, err := s.cloudflare.UpdateWebAAAARecordsForServerIPChange(ctx, oldIP6, newIP6); err != nil {
				summary["cloudflare_aaaa_error"] = err.Error()
			} else {
				summary["cloudflare_web_aaaa_records"] = n6
			}
		}
	}

	return summary, nil
}

func boolToOnOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// -------------------------------------------------------------------
// MySQL / MariaDB — WHM "Edit Database Configuration"
// -------------------------------------------------------------------

// MySQLConfig mirrors the knobs on WHM's Edit Database Configuration
// page. Numeric values are bytes / counts / seconds — the frontend
// formats them for display.
type MySQLConfig struct {
	MaxAllowedPacket     int64  `json:"max_allowed_packet"       bson:"max_allowed_packet"`
	MaxConnectErrors     int64  `json:"max_connect_errors"       bson:"max_connect_errors"`
	MaxConnections       int64  `json:"max_connections"          bson:"max_connections"`
	OpenFilesLimit       int64  `json:"open_files_limit"         bson:"open_files_limit"`
	PerformanceSchema    bool   `json:"performance_schema"       bson:"performance_schema"`
	SQLMode              string `json:"sql_mode"                 bson:"sql_mode"`
	ThreadCacheSize      int64  `json:"thread_cache_size"        bson:"thread_cache_size"`
	InteractiveTimeout   int64  `json:"interactive_timeout"      bson:"interactive_timeout"`
	WaitTimeout          int64  `json:"wait_timeout"             bson:"wait_timeout"`
	LogOutput            string `json:"log_output"               bson:"log_output"` // FILE|TABLE|NONE
	LogError             string `json:"log_error"                bson:"log_error"`
	LogWarnings          int64  `json:"log_warnings"             bson:"log_warnings"`
	GeneralLog           bool   `json:"general_log"              bson:"general_log"`
	GeneralLogFile       string `json:"general_log_file"         bson:"general_log_file"`
	SlowQueryLog         bool   `json:"slow_query_log"           bson:"slow_query_log"`
	SlowQueryLogFile     string `json:"slow_query_log_file"      bson:"slow_query_log_file"`
	LongQueryTime        int64  `json:"long_query_time"          bson:"long_query_time"`
	JoinBufferSize       int64  `json:"join_buffer_size"         bson:"join_buffer_size"`
	KeyBufferSize        int64  `json:"key_buffer_size"          bson:"key_buffer_size"`
	ReadBufferSize       int64  `json:"read_buffer_size"         bson:"read_buffer_size"`
	ReadRndBufferSize    int64  `json:"read_rnd_buffer_size"     bson:"read_rnd_buffer_size"`
	SortBufferSize       int64  `json:"sort_buffer_size"         bson:"sort_buffer_size"`
	InnodbLogBufferSize  int64  `json:"innodb_log_buffer_size"   bson:"innodb_log_buffer_size"`
	InnodbLogFileSize    int64  `json:"innodb_log_file_size"     bson:"innodb_log_file_size"`
	InnodbSortBufferSize int64  `json:"innodb_sort_buffer_size"  bson:"innodb_sort_buffer_size"`
	InnodbBufferPoolSize int64  `json:"innodb_buffer_pool_size"  bson:"innodb_buffer_pool_size"`
	MaxHeapTableSize     int64  `json:"max_heap_table_size"      bson:"max_heap_table_size"`
	TmpTableSize         int64  `json:"tmp_table_size"           bson:"tmp_table_size"`
	QueryCacheSize       int64  `json:"query_cache_size"         bson:"query_cache_size"`
	QueryCacheType       int64  `json:"query_cache_type"         bson:"query_cache_type"`
	BindAddress          string `json:"bind_address"             bson:"bind_address"` // 127.0.0.1 = local only, 0.0.0.0 = remote
}

// GetMySQLConfig parses the live values via `mysqld --verbose --help`
// (for defaults we haven't overridden) PLUS whatever the operator has
// saved in Mongo. Current values win; fallback to a sensible default.
func (s *ConfigService) GetMySQLConfig(ctx context.Context) (*MySQLConfig, error) {
	cfg := &MySQLConfig{
		MaxAllowedPacket: 268435456, MaxConnectErrors: 100, MaxConnections: 151,
		OpenFilesLimit: 40000, PerformanceSchema: false,
		SQLMode:         "STRICT_TRANS_TABLES,ERROR_FOR_DIVISION_BY_ZERO,NO_AUTO_CREATE_USER,NO_ENGINE_SUBSTITUTION",
		ThreadCacheSize: 256, InteractiveTimeout: 28800, WaitTimeout: 28800,
		LogOutput: "FILE", LogError: "/var/log/mysql/error.log", LogWarnings: 2,
		GeneralLog: false, SlowQueryLog: false, LongQueryTime: 10,
		JoinBufferSize: 262144, KeyBufferSize: 134217728,
		ReadBufferSize: 131072, ReadRndBufferSize: 262144, SortBufferSize: 262144,
		InnodbLogBufferSize: 16777216, InnodbLogFileSize: 50331648,
		InnodbSortBufferSize: 1048576, InnodbBufferPoolSize: 134217728,
		MaxHeapTableSize: 16777216, TmpTableSize: 16777216,
		QueryCacheSize: 1048576, QueryCacheType: 0,
		BindAddress: "127.0.0.1",
	}

	// Ask mysqld what it thinks the live values are.
	probe := "mysql -N -B -e 'SHOW GLOBAL VARIABLES' 2>/dev/null"
	if r, err := agent.RunCommand(ctx, "bash", "-c", probe); err == nil {
		m := map[string]string{}
		for _, line := range strings.Split(r.Output, "\n") {
			parts := strings.SplitN(line, "\t", 2)
			if len(parts) == 2 {
				m[parts[0]] = strings.TrimSpace(parts[1])
			}
		}
		if v, ok := m["max_allowed_packet"]; ok {
			cfg.MaxAllowedPacket = parseInt64(v)
		}
		if v, ok := m["max_connect_errors"]; ok {
			cfg.MaxConnectErrors = parseInt64(v)
		}
		if v, ok := m["max_connections"]; ok {
			cfg.MaxConnections = parseInt64(v)
		}
		if v, ok := m["open_files_limit"]; ok {
			cfg.OpenFilesLimit = parseInt64(v)
		}
		if v, ok := m["performance_schema"]; ok {
			cfg.PerformanceSchema = v == "ON"
		}
		if v, ok := m["sql_mode"]; ok {
			cfg.SQLMode = v
		}
		if v, ok := m["thread_cache_size"]; ok {
			cfg.ThreadCacheSize = parseInt64(v)
		}
		if v, ok := m["interactive_timeout"]; ok {
			cfg.InteractiveTimeout = parseInt64(v)
		}
		if v, ok := m["wait_timeout"]; ok {
			cfg.WaitTimeout = parseInt64(v)
		}
		if v, ok := m["log_output"]; ok {
			cfg.LogOutput = v
		}
		if v, ok := m["log_error"]; ok {
			cfg.LogError = v
		}
		if v, ok := m["log_warnings"]; ok {
			cfg.LogWarnings = parseInt64(v)
		}
		if v, ok := m["general_log"]; ok {
			cfg.GeneralLog = v == "ON"
		}
		if v, ok := m["general_log_file"]; ok {
			cfg.GeneralLogFile = v
		}
		if v, ok := m["slow_query_log"]; ok {
			cfg.SlowQueryLog = v == "ON"
		}
		if v, ok := m["slow_query_log_file"]; ok {
			cfg.SlowQueryLogFile = v
		}
		if v, ok := m["long_query_time"]; ok {
			cfg.LongQueryTime = int64(parseFloat(v))
		}
		if v, ok := m["join_buffer_size"]; ok {
			cfg.JoinBufferSize = parseInt64(v)
		}
		if v, ok := m["key_buffer_size"]; ok {
			cfg.KeyBufferSize = parseInt64(v)
		}
		if v, ok := m["read_buffer_size"]; ok {
			cfg.ReadBufferSize = parseInt64(v)
		}
		if v, ok := m["read_rnd_buffer_size"]; ok {
			cfg.ReadRndBufferSize = parseInt64(v)
		}
		if v, ok := m["sort_buffer_size"]; ok {
			cfg.SortBufferSize = parseInt64(v)
		}
		if v, ok := m["innodb_log_buffer_size"]; ok {
			cfg.InnodbLogBufferSize = parseInt64(v)
		}
		if v, ok := m["innodb_log_file_size"]; ok {
			cfg.InnodbLogFileSize = parseInt64(v)
		}
		if v, ok := m["innodb_sort_buffer_size"]; ok {
			cfg.InnodbSortBufferSize = parseInt64(v)
		}
		if v, ok := m["innodb_buffer_pool_size"]; ok {
			cfg.InnodbBufferPoolSize = parseInt64(v)
		}
		if v, ok := m["max_heap_table_size"]; ok {
			cfg.MaxHeapTableSize = parseInt64(v)
		}
		if v, ok := m["tmp_table_size"]; ok {
			cfg.TmpTableSize = parseInt64(v)
		}
		if v, ok := m["query_cache_size"]; ok {
			cfg.QueryCacheSize = parseInt64(v)
		}
		if v, ok := m["query_cache_type"]; ok {
			switch v {
			case "OFF", "0":
				cfg.QueryCacheType = 0
			case "ON", "1":
				cfg.QueryCacheType = 1
			case "DEMAND", "2":
				cfg.QueryCacheType = 2
			}
		}
		if v, ok := m["bind_address"]; ok && v != "" {
			cfg.BindAddress = v
		}
	}
	return cfg, nil
}

// UpdateMySQLConfig writes a cpanel-owned drop-in /etc/mysql/conf.d/99-panel.cnf
// and restarts mariadb. The drop-in approach means we never touch the distro
// my.cnf (easy to roll back, survives package upgrades).
func (s *ConfigService) UpdateMySQLConfig(ctx context.Context, cfg *MySQLConfig) error {
	// An empty bind-address would write `bind-address = ` and stop MariaDB
	// from starting — default it to loopback-only.
	if strings.TrimSpace(cfg.BindAddress) == "" {
		cfg.BindAddress = "127.0.0.1"
	}
	col := s.db.Collection(database.ColServerConfig)
	_, _ = col.UpdateOne(ctx,
		bson.M{"key": "mysql"},
		bson.M{"$set": bson.M{"key": "mysql", "value": cfg, "updated_at": time.Now()}},
		options.Update().SetUpsert(true),
	)

	perf := "OFF"
	if cfg.PerformanceSchema {
		perf = "ON"
	}
	genLog := "0"
	if cfg.GeneralLog {
		genLog = "1"
	}
	slowLog := "0"
	if cfg.SlowQueryLog {
		slowLog = "1"
	}

	conf := fmt.Sprintf(`# Managed by Betazen Server Panel — edits here are rewritten.
[mysqld]
bind-address            = %s
max_allowed_packet      = %d
max_connect_errors      = %d
max_connections         = %d
open_files_limit        = %d
performance_schema      = %s
sql_mode                = %q
thread_cache_size       = %d
interactive_timeout     = %d
wait_timeout            = %d

log_output              = %s
log_error               = %s
log_warnings            = %d
general_log             = %s
general_log_file        = %s
slow_query_log          = %s
slow_query_log_file     = %s
long_query_time         = %d

join_buffer_size        = %d
key_buffer_size         = %d
read_buffer_size        = %d
read_rnd_buffer_size    = %d
sort_buffer_size        = %d

innodb_log_buffer_size  = %d
innodb_log_file_size    = %d
innodb_sort_buffer_size = %d
innodb_buffer_pool_size = %d

max_heap_table_size     = %d
tmp_table_size          = %d

query_cache_size        = %d
query_cache_type        = %d
`,
		cfg.BindAddress,
		cfg.MaxAllowedPacket, cfg.MaxConnectErrors, cfg.MaxConnections,
		cfg.OpenFilesLimit, perf, cfg.SQLMode, cfg.ThreadCacheSize,
		cfg.InteractiveTimeout, cfg.WaitTimeout,
		cfg.LogOutput, cfg.LogError, cfg.LogWarnings,
		genLog, cfg.GeneralLogFile, slowLog, cfg.SlowQueryLogFile, cfg.LongQueryTime,
		cfg.JoinBufferSize, cfg.KeyBufferSize, cfg.ReadBufferSize,
		cfg.ReadRndBufferSize, cfg.SortBufferSize,
		cfg.InnodbLogBufferSize, cfg.InnodbLogFileSize,
		cfg.InnodbSortBufferSize, cfg.InnodbBufferPoolSize,
		cfg.MaxHeapTableSize, cfg.TmpTableSize,
		cfg.QueryCacheSize, cfg.QueryCacheType,
	)

	// Pick the directory that exists on this distro. Debian/Ubuntu use
	// /etc/mysql/mariadb.conf.d, RHEL/CloudLinux use /etc/my.cnf.d.
	dir := "/etc/mysql/mariadb.conf.d"
	if r, err := agent.RunCommand(ctx, "bash", "-c", "test -d /etc/my.cnf.d && echo yes"); err == nil && strings.TrimSpace(r.Output) == "yes" {
		dir = "/etc/my.cnf.d"
	}
	path := dir + "/99-panel.cnf"
	if _, err := agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf("cat > %s <<'EOF'\n%sEOF", path, conf)); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	// Restart mariadb; fall back to mysql. Ignore errors from the
	// unit that doesn't exist on this box.
	if err := agent.ServiceAction(ctx, "mariadb", "restart"); err != nil {
		_ = agent.ServiceAction(ctx, "mysql", "restart")
	}
	return nil
}

// RepairDatabase runs `mysqlcheck --auto-repair --optimize` on the given
// MySQL/MariaDB database. Returns the raw mysqlcheck output so the UI
// can show the operator which tables needed repair.
func (s *ConfigService) RepairDatabase(ctx context.Context, dbName string) (string, error) {
	if dbName == "" || strings.ContainsAny(dbName, " ;|&`$()<>\"'\\") {
		return "", fmt.Errorf("invalid database name")
	}
	r, err := agent.RunCommand(ctx, "mysqlcheck", "--auto-repair", "--optimize", "--databases", dbName)
	if err != nil {
		return r.Output, fmt.Errorf("mysqlcheck: %w", err)
	}
	return r.Output, nil
}

// ListMySQLDatabases returns every user database (skipping internal
// schemas) so the UI can populate the Repair Databases picker.
func (s *ConfigService) ListMySQLDatabases(ctx context.Context) ([]string, error) {
	r, err := agent.RunCommand(ctx, "bash", "-c",
		"mysql -N -B -e 'SHOW DATABASES' 2>/dev/null | grep -Ev '^(information_schema|mysql|performance_schema|sys|phpmyadmin)$' | sort")
	if err != nil {
		return []string{}, nil // empty on error rather than 500
	}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(r.Output), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			out = append(out, line)
		}
	}
	return out, nil
}

// -------------------------------------------------------------------
// MultiPHP INI Editor — per-version php.ini
// -------------------------------------------------------------------

// PHPIniDirective is one editable key/value row in the MultiPHP INI
// editor. Info is a short human-readable hint for the tooltip.
type PHPIniDirective struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	Info  string `json:"info"`
}

// BasicPHPDirectives are the directives surfaced in "Basic Mode". Order
// matches WHM's UI so operators who switch between the two panels don't
// have to hunt.
var BasicPHPDirectives = []struct{ Key, Info string }{
	{"allow_url_fopen", "Allow fopen() to open URLs"},
	{"allow_url_include", "Allow include() of URLs (security-sensitive)"},
	{"display_errors", "Print errors to the response body"},
	{"enable_dl", "Allow dl() dynamic extension loading"},
	{"file_uploads", "Allow uploaded files via POST"},
	{"log_errors", "Write errors to error_log"},
	{"max_execution_time", "Max seconds a script may run"},
	{"max_input_time", "Max seconds parsing request data"},
	{"max_input_vars", "Max GET/POST/COOKIE variables"},
	{"memory_limit", "Max memory per script"},
	{"post_max_size", "Largest POST body accepted"},
	{"register_argc_argv", "Populate $argc/$argv from GET"},
	{"session.gc_maxlifetime", "Seconds before a session is garbage-collected"},
	{"session.save_path", "Where session files live"},
	{"short_open_tag", "Allow <? as well as <?php"},
	{"upload_max_filesize", "Largest uploaded file accepted"},
	{"zlib.output_compression", "gzip compress responses"},
}

// ListPHPVersions discovers every PHP CLI binary on PATH (php, phpX,
// phpX.Y). Used by the MultiPHP INI Editor to populate the version
// picker.
func (s *ConfigService) ListPHPVersions(ctx context.Context) ([]string, error) {
	r, err := agent.RunCommand(ctx, "bash", "-c",
		"ls /etc/php/ 2>/dev/null; ls -d /opt/cpanel/ea-php* 2>/dev/null | xargs -n1 basename 2>/dev/null")
	if err != nil {
		return []string{}, nil
	}
	seen := map[string]struct{}{}
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(r.Output), "\n") {
		v := strings.TrimSpace(line)
		if v == "" {
			continue
		}
		v = strings.TrimPrefix(v, "ea-php")
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out, nil
}

// phpIniPath resolves the default php.ini for a given version.
func phpIniPath(ctx context.Context, version string) string {
	for _, p := range []string{
		fmt.Sprintf("/etc/php/%s/fpm/php.ini", version),
		fmt.Sprintf("/etc/php/%s/cli/php.ini", version),
		fmt.Sprintf("/opt/cpanel/ea-php%s/root/etc/php.ini", strings.ReplaceAll(version, ".", "")),
	} {
		if r, err := agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf("test -f %s && echo %s", p, p)); err == nil && strings.TrimSpace(r.Output) != "" {
			return strings.TrimSpace(r.Output)
		}
	}
	return ""
}

// GetPHPIniDirectives returns the basic-mode subset of php.ini for the
// requested version, filled in from the live ini file.
func (s *ConfigService) GetPHPIniDirectives(ctx context.Context, version string) ([]PHPIniDirective, error) {
	path := phpIniPath(ctx, version)
	current := map[string]string{}
	if path != "" {
		if r, err := agent.RunCommand(ctx, "cat", path); err == nil {
			for _, line := range strings.Split(r.Output, "\n") {
				line = strings.TrimSpace(line)
				if line == "" || strings.HasPrefix(line, ";") {
					continue
				}
				kv := strings.SplitN(line, "=", 2)
				if len(kv) != 2 {
					continue
				}
				k := strings.TrimSpace(kv[0])
				v := strings.TrimSpace(kv[1])
				v = strings.Trim(v, "\"")
				current[k] = v
			}
		}
	}
	out := make([]PHPIniDirective, 0, len(BasicPHPDirectives))
	for _, d := range BasicPHPDirectives {
		out = append(out, PHPIniDirective{Key: d.Key, Value: current[d.Key], Info: d.Info})
	}
	return out, nil
}

// UpdatePHPIniDirectives rewrites each key via `sed`. Keeps comments
// intact; if the key is missing it's appended. Reloads PHP-FPM on
// success (matching the existing UpdatePHP behaviour).
func (s *ConfigService) UpdatePHPIniDirectives(ctx context.Context, version string, dirs []PHPIniDirective) error {
	path := phpIniPath(ctx, version)
	if path == "" {
		return fmt.Errorf("php.ini for PHP %s not found", version)
	}
	for _, d := range dirs {
		if d.Key == "" {
			continue
		}
		// sed: replace `^;?\s*<key>\s*=.*` → `<key> = <value>`, else append.
		keyRe := regexp.MustCompile(`^[A-Za-z0-9_.]+$`)
		if !keyRe.MatchString(d.Key) {
			continue
		}
		// Escape value for sed: we round-trip through bash -c so the
		// safest thing is to write each directive on its own line via
		// printf, then grep+sed to patch it in.
		script := fmt.Sprintf(
			`F=%q; K=%q; V=%q;`+
				` if grep -qE "^;?[[:space:]]*${K}[[:space:]]*=" "$F";`+
				` then sed -i "s|^;\?[[:space:]]*${K}[[:space:]]*=.*|${K} = ${V}|" "$F";`+
				` else echo "${K} = ${V}" >> "$F"; fi`,
			path, d.Key, d.Value,
		)
		if _, err := agent.RunCommand(ctx, "bash", "-c", script); err != nil {
			return fmt.Errorf("patching %s: %w", d.Key, err)
		}
	}
	// Reload the matching php-fpm unit if any.
	_ = agent.ServiceAction(ctx, fmt.Sprintf("php%s-fpm", version), "reload")
	return nil
}

// -------------------------------------------------------------------
// Server reboot — WHM "Forceful Server Reboot" + "Graceful Server Reboot"
// -------------------------------------------------------------------

// GracefulReboot sends SIGTERM to running services and schedules a
// reboot in 1 minute so the panel has a chance to return a response
// first. Operator can cancel with `shutdown -c`.
func (s *ConfigService) GracefulReboot(ctx context.Context) error {
	_, err := agent.RunCommand(ctx, "bash", "-c", "shutdown -r +1 'Scheduled reboot from Betazen Server Panel'")
	return err
}

// ForcefulReboot skips the SIGTERM/systemd-shutdown dance. Used when
// a graceful reboot hangs. Still delays a minute to let the panel
// reply first — but passes --force so systemd doesn't try to stop
// units in the normal order.
func (s *ConfigService) ForcefulReboot(ctx context.Context) error {
	_, err := agent.RunCommand(ctx, "bash", "-c", "(sleep 2 && systemctl --force reboot) & disown")
	return err
}

// -------------------------------------------------------------------
// Small parse helpers used by Mongo-saved value hydration above.
// -------------------------------------------------------------------

func parseInt64(s string) int64 {
	var n int64
	_, _ = fmt.Sscanf(strings.TrimSpace(s), "%d", &n)
	return n
}
func parseFloat(s string) float64 {
	var f float64
	_, _ = fmt.Sscanf(strings.TrimSpace(s), "%f", &f)
	return f
}
