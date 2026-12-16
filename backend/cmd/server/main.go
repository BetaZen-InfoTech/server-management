package main

import (
	"context"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/config"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/handlers"
	"github.com/betazeninfotech/whm-cpanel-management/internal/middleware"
	"github.com/betazeninfotech/whm-cpanel-management/internal/routes"
	"github.com/betazeninfotech/whm-cpanel-management/internal/services"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/crypto"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/logger"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/version"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/recover"
	"github.com/gofiber/websocket/v2"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func main() {
	// Load config
	cfg := config.Load()
	logger.Setup(cfg.LogLevel)

	log.Info().Str("env", cfg.AppEnv).Msg("Starting Betazen Server Panel")

	// Connect to MongoDB
	db, err := database.Connect(cfg)
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to connect to MongoDB")
	}
	defer database.Disconnect()

	// Multi-tenant backfill: idempotent, no-op on fresh installs and on
	// every boot after the first. Sets tenant_id on legacy user records so
	// the new vendor scoping has data to filter on.
	if err := services.BackfillTenantIDs(context.Background(), db); err != nil {
		log.Warn().Err(err).Msg("tenant_id backfill failed")
	}
	// Re-route any Project rows whose tenant_id drifted because they
	// were provisioned by a WHM admin on behalf of a vendor under
	// the old code path (Create stamped the admin's scope). After
	// this sweep, every project's tenant_id matches the User row of
	// its `user` field, which is what the cpanel project list
	// filters on. Idempotent — no-ops on the second boot.
	if err := services.BackfillProjectOwnership(context.Background(), db); err != nil {
		log.Warn().Err(err).Msg("project ownership backfill failed")
	}
	// Seed the stable server-identity row (server_id UUID + current IP +
	// append-only ip_history) exactly once. Additive + idempotent — no-ops on
	// every boot after the first and never touches any existing IP field. This
	// decouples server identity from the mutable IP so a migration or IP change
	// never changes who the server *is*.
	if err := services.SeedServerIdentity(context.Background(), db, cfg.ServerIP); err != nil {
		log.Warn().Err(err).Msg("server identity seed failed")
	}

	// Initialize services
	authService := services.NewAuthService(db, cfg)
	dnsService := services.NewDNSService(db)
	emailService := services.NewEmailService(db, cfg.JWTSecret)
	sslService := services.NewSSLService(db)
	sslService.SetServerIP(cfg.ServerIP)
	domainService := services.NewDomainService(db, dnsService, sslService, emailService, services.DomainServiceConfig{
		SSLEmail:  "admin@betazeninfotech.com",
		JWTSecret: cfg.JWTSecret,
		ServerIP:  cfg.ServerIP,
	})
	appService := services.NewAppService(db)
	ftpService := services.NewFTPService(db)
	ftpService.SetServerIP(cfg.ServerIP)

	databaseService := services.NewDatabaseService(db)
	databaseService.SetPMASignonSecret(cfg.PMASignonSecret)
	// Hostname surfaced in the database Connection modal. Internal
	// panel ops still use localhost; this just rewrites the user-
	// copyable URL so it works from outside the box.
	databaseService.SetPublicHosts(cfg.MongoPublicHost, cfg.MySQLPublicHost, cfg.ServerIP)
	backupService := services.NewBackupService(db)
	wordpressService := services.NewWordPressService(db)
	firewallService := services.NewFirewallService(db)
	softwareService := services.NewSoftwareService(db)
	// Wire the runtime-default lookup so app/project deploys with an
	// empty runtime_version pick up the host operator's pinned default
	// (Software → "Set as default" radio). The provider is read on
	// every deploy so a default change takes effect on the next
	// install/build without restarting the backend.
	services.SetRuntimeDefaultProvider(func(appType string) string {
		defaults := softwareService.GetRuntimeDefaults(context.Background())
		switch strings.ToLower(appType) {
		case "node", "nodejs":
			return defaults["nodejs"]
		case "go", "golang":
			return defaults["go"]
		case "ruby":
			return defaults["ruby"]
		case "python":
			return defaults["python"]
		case "php":
			return defaults["php"]
		}
		return ""
	})
	monitoringService := services.NewMonitoringService(db)
	logService := services.NewLogService(db)
	// Mail-log ingestor: tails /var/log/mail.log and records EVERY message
	// Postfix touches (webmail, SMTP submission, port-25 inbound, local
	// sendmail/API, AND third-party SMTP clients) into a structured,
	// tenant-scoped, queryable collection. Closes the gap where mail sent
	// from Thunderbird/Outlook/external apps never appeared in the panel
	// mail log. Started in the background below (after metrics collector).
	mailLogHostname, _ := os.Hostname()
	mailLogService := services.NewMailLogService(db, cfg.ServerIP, mailLogHostname)
	cronService := services.NewCronService(db)
	fileService := services.NewFileService(db)
	sshKeyService := services.NewSSHKeyService(db)
	processService := services.NewProcessService(db)
	resourceService := services.NewResourceService(db)
	notificationService := services.NewNotificationService(db)
	auditService := services.NewAuditService(db)
	configService := services.NewConfigService(db, cfg.JWTSecret)
	maintenanceService := services.NewMaintenanceService(db, cfg.Domain, cfg.ServerIP)
	deployService := services.NewDeployService(db)

	// Load the AES-GCM key used to encrypt stored GitHub PATs. If the
	// operator hasn't set one we generate an ephemeral key and warn loudly
	// — losing the whole panel because one optional feature isn't
	// configured would be worse than the Deploy Software feature losing
	// its saved PATs after a restart. Operators who use that feature set
	// APP_ENCRYPTION_KEY persistently; everyone else gets a noisy boot
	// log and the rest of the panel works.
	encKey, err := crypto.LoadKey(cfg.AppEncryptionKey)
	if err != nil {
		ephemeral, _ := crypto.GenerateKey()
		encKey, _ = crypto.LoadKey(ephemeral)
		if cfg.IsProduction() {
			log.Warn().Msg("APP_ENCRYPTION_KEY not set — using ephemeral key. Any PATs stored via Deploy Software will be unrecoverable on restart. Set APP_ENCRYPTION_KEY in /opt/serverpanel/.env to persist them.")
		} else {
			log.Warn().Msg("APP_ENCRYPTION_KEY not set — generated ephemeral dev key")
		}
	}
	webhookBase := cfg.PublicWebhookBaseURL
	if webhookBase == "" {
		webhookBase = "https://" + cfg.Domain
	}
	projectService := services.NewProjectService(db, encKey, webhookBase, "admin@"+cfg.Domain, cfg.ServerIP, cfg.DeployWorkers)

	// Panel-owned outgoing mail: one SMTP relay used for password resets,
	// domain-expiry warnings, notifications. Separate from tenant
	// mailboxes (managed by EmailService on Postfix/Dovecot). Warm-
	// starts from the saved config in Mongo so a process restart
	// doesn't break the forgot-password flow.
	panelMailService := services.NewPanelMailService(db, encKey)
	// Centralized Cloudflare account config (API token + account id + default
	// DNS provider). Token is AES-GCM encrypted at rest under the same encKey
	// as the SMTP password / GitHub PATs and never echoed to the browser.
	cloudflareService := services.NewCloudflareService(db, encKey)
	cloudflareService.SetAPIBase(cfg.CloudflareAPIBase) // empty = real api.cloudflare.com
	// Background Cloudflare DNS sync jobs (local → Cloudflare) with durable,
	// pollable progress — clones the SSL bulk-job pattern.
	cloudflareSyncService := services.NewCloudflareSyncJobService(db, cloudflareService)
	// Let the IP-reassignment chokepoint repoint Cloudflare web records after an
	// IP change / migration (mail records are protected). No-op when Cloudflare
	// is disabled.
	configService.SetCloudflareService(cloudflareService)
	// Connect a new domain to Cloudflare when its create-time DNS provider
	// resolves to "cloudflare" (the per-request choice on every add path, default
	// Cloudflare). DomainService.Create only fires this for cloudflare-provider
	// domains; here we just verify Cloudflare is actually enabled/configured on the
	// panel and not disabled for this specific domain — so a "cloudflare" choice on
	// a panel without a Cloudflare token gracefully stays on PowerDNS.
	// Fire-and-forget; never blocks the create.
	domainService.SetCloudflareAutoConnect(func(domain string) {
		bg := context.Background()
		if cloudflareService.IsEnabled(bg) && cloudflareService.DomainCloudflareEnabled(bg, domain) {
			_, _ = cloudflareSyncService.StartAutoConnectDomain(bg, domain, primitive.NilObjectID, primitive.NilObjectID)
		}
	})
	// A zone that is really served from Cloudflare (nameservers there, zone in the
	// panel's account) but was created as the panel's own: link it, taking over
	// Cloudflare's records first, then send what only the panel has. Used when a
	// domain is added and once a day for the zones already here.
	linkCloudflareZone := func(ctx context.Context, rep *services.CloudflareLinkReport) {
		if rep == nil || !rep.Linked {
			return
		}
		log.Info().Str("domain", rep.Domain).Int("records_taken_over", len(rep.Changes)).Str("backup", rep.Backup).
			Strs("errors", rep.Errors).Msg("zone is served from Cloudflare: linked to its Cloudflare zone")
		_, _ = cloudflareSyncService.StartSyncDomain(ctx, rep.Domain, false, primitive.NilObjectID, primitive.NilObjectID)
	}
	domainService.SetCloudflareDetect(func(domain string) {
		bg, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if !cloudflareService.IsEnabled(bg) {
			return
		}
		rep, err := services.LinkCloudflareZone(bg, dnsService, cloudflareService, domain, true, false)
		if err != nil {
			log.Warn().Err(err).Str("domain", domain).Msg("could not check whether the zone is served from Cloudflare")
			return
		}
		linkCloudflareZone(context.Background(), rep)
	})
	// Resolve the operator's global "Default DNS Provider" setting for create
	// requests that omit dns_provider (empty → this default → else PowerDNS).
	domainService.SetDefaultDNSProviderResolver(func() string {
		return cloudflareService.DefaultProvider(context.Background())
	})
	// Resolve the panel's configured nameservers (Server Settings → Nameservers)
	// as the default NS set for a new primary zone — for both the Add Domain path
	// and a zone created straight from the DNS page.
	domainService.SetNameserverResolver(func() []string {
		return configService.GetNameservers(context.Background())
	})
	dnsService.SetNameserverResolver(func() []string {
		return configService.GetNameservers(context.Background())
	})
	// Resolve the panel's single SHARED mail hostname (Server Settings → Mail
	// Hostname) as the MX target for every domain's mail setup. No per-domain
	// mail A record — the shared host carries the only one.
	dnsService.SetMailHostnameResolver(func() string {
		return configService.GetMailHostname(context.Background())
	})
	// The shared mail host's own A record must always point at THIS panel server,
	// regardless of any per-domain custom server_ip.
	dnsService.SetServerIPResolver(func() string { return cfg.ServerIP })
	// Auto-sync DNS -> Cloudflare when a panel DNS record changes on a
	// Cloudflare-CONNECTED, enabled domain. Per-domain TRAILING debounce (5s):
	// a burst of edits (or a bulk add — which fires the hook per record) coalesces
	// into ONE sync that reads the final record set, so no record is missed and
	// concurrent same-domain syncs can't race. Skipped when Cloudflare is off,
	// the domain is per-domain-disabled, or the domain isn't connected yet.
	var cfSyncMu sync.Mutex
	cfSyncTimers := map[string]*time.Timer{}
	dnsService.SetCloudflareSyncHook(func(domain string) {
		cfSyncMu.Lock()
		defer cfSyncMu.Unlock()
		if t, ok := cfSyncTimers[domain]; ok {
			t.Reset(5 * time.Second)
			return
		}
		cfSyncTimers[domain] = time.AfterFunc(5*time.Second, func() {
			cfSyncMu.Lock()
			delete(cfSyncTimers, domain)
			cfSyncMu.Unlock()
			bg := context.Background()
			if cloudflareService.IsEnabled(bg) &&
				cloudflareService.DomainCloudflareEnabled(bg, domain) &&
				cloudflareService.DomainConnected(bg, domain) {
				_, _ = cloudflareSyncService.StartSyncDomain(bg, domain, false, primitive.NilObjectID, primitive.NilObjectID)
			}
		})
	})
	// Fresh-install bootstrap: when no operator-saved SMTP config
	// exists yet, auto-configure the panel mailer to use the local
	// Postfix relay (127.0.0.1:25) with admin@<panel-domain> as the
	// sender. Idempotent — operator-owned config always wins. This
	// closes the gap where a fresh install would silently drop
	// password-reset emails into journalctl until someone manually
	// filled in Server Settings → Outgoing Mail.
	if err := panelMailService.AutoBootstrap(context.Background(), cfg.Domain); err != nil {
		log.Warn().Err(err).Msg("panel-mail auto-bootstrap failed (non-fatal)")
	}
	// Hand the shared mailer to AuthService so ForgotPassword can send
	// the reset link without a separate wiring step.
	authService.SetMailer(panelMailService.Mailer())
	// Same handle to DomainService so the WHM Bulk Delete flow can
	// send the destructive-action OTP to the admin's email.
	domainService.SetMailer(panelMailService.Mailer())
	// And to EmailService for the WHM Mailbox Bulk Delete + Bulk
	// Export-with-password OTP flows. Same SMTP relay; nil-safe when
	// mail is unconfigured (the OTP code falls through to stderr).
	emailService.SetMailer(panelMailService.Mailer())
	// Wire DomainService back into EmailService for the bulk-upload
	// auto-create-missing-domain path. Done AFTER both services exist
	// to avoid the ctor-circular dependency (DomainService already
	// holds an EmailService for its admin@domain auto-mailbox).
	emailService.SetDomainCreator(domainService)

	// NotifierService is the single fan-out for panel events that need
	// an email: SMTP configured, new domain added, SSL active / failed,
	// registrar expiry warnings. Every service that wants to notify
	// gets a pointer to this instance below; none of them ever touches
	// mailer.Mailer directly.
	notifierService := services.NewNotifierService(db, panelMailService.Mailer(), cfg.Domain)
	panelMailService.SetNotifier(notifierService)
	domainService.SetNotifier(notifierService)
	sslService.SetNotifier(notifierService)

	dashboardService := services.NewDashboardService(db)
	userService := services.NewUserService(db)
	userService.SetDomainService(domainService)
	packageService := services.NewPackageService(db)
	transferService := services.NewTransferService(db, cfg.ServerIP, cfg.Domain)
	// Wire the ConfigService in so the transfer pipeline can run its
	// post-import IP sweep (DNS + SPF + env + panel vhost) at the end.
	transferService.SetConfigService(configService)
	// Wire the EmailService in so the transfer pipeline can run its
	// post-import mail-stack repair (chroot resolver sync + DKIM
	// rewire per imported domain) at the end.
	transferService.SetEmailService(emailService)
	// Wire the MaintenanceService so the transfer pipeline can mirror
	// the source's server-wide maintenance flag onto the destination
	// (user requirement: if source is in maintenance, destination
	// should come up in maintenance too — preserves the operator's
	// intent across the DNS cutover).
	transferService.SetMaintenanceService(maintenanceService)
	// Wire the PanelMailService so syncServerSettings can hot-reload
	// the destination's in-memory mailer after the transfer mirrors
	// the source's SMTP doc into mongo. Without this, the destination
	// would keep using its install-default mailer config until the
	// operator manually re-saved SMTP from the UI.
	transferService.SetPanelMailService(panelMailService)
	// Wire the CloudflareService so the transfer can re-encrypt the Cloudflare
	// api_token_cipher under the destination's key — otherwise a migrated panel
	// couldn't talk to Cloudflare and the post-transfer IP sweep would skip it.
	transferService.SetCloudflareService(cloudflareService)
	// Close Deploy Software deploys that were running when the process died (the
	// queue is in memory, so they can never finish). Synchronous and BEFORE the
	// transfer resume and the HTTP listener: both can start live deploys.
	func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		projectService.RecoverStaleDeploymentsOnBoot(ctx)
	}()
	// Domains moved from another server, or older than the mail flag, can have
	// working mail while the panel thinks mail is off and refuses new mailboxes.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := dnsService.HealDomainMailFlags(ctx); err != nil {
			log.Warn().Err(err).Msg("mail flag check failed")
		}
	}()
	// Resume any transfers that were in progress when the backend went down.
	// Steps are idempotent, so restarting from step 1 is safe.
	if err := transferService.ResumeRunningTransfers(context.Background()); err != nil {
		log.Warn().Err(err).Msg("Failed to resume running transfers on startup")
	}
	// Transfer-token service: minted by THIS panel when it's acting as the
	// SOURCE side of a migration, redeemed by the destination panel via the
	// public /api/v1/transfer/redeem endpoint. The janitor sweeps expired
	// tokens (and their authorized_keys lines) every hour.
	transferTokenService := services.NewTransferTokenService(db)
	transferTokenService.StartJanitor(context.Background())
	transferService.SetTokenService(transferTokenService)

	// Reboot-recovery sweep: every panel-managed sp-app-* / sp-proj-*
	// unit gets enable + reset-failed + start, so a VPS reboot brings
	// everything back without the operator clicking Start on every row.
	// Runs in the background so it can't delay the HTTP listener.
	go services.RunBootReconcile(context.Background(), db)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		projectService.RepairAppVhostsOnBoot(ctx)
	}()

	// Initialize handlers
	authHandler := handlers.NewAuthHandler(authService)
	authHandler.SetAuditService(auditService)
	domainHandler := handlers.NewDomainHandler(domainService, db)
	// Wire Cloudflare so the vendor (user-panel) domain detail can show + verify
	// a domain's Cloudflare nameserver status (tenant-scoped via GetByID).
	domainHandler.SetCloudflareService(cloudflareService)
	appHandler := handlers.NewAppHandler(appService)
	webhookHandler := handlers.NewWebhookHandler(appService)
	databaseHandler := handlers.NewDatabaseHandler(databaseService)
	ftpHandler := handlers.NewFTPHandler(ftpService)
	emailHandler := handlers.NewEmailHandler(emailService)
	emailHandler.SetMailHostResolver(func() string {
		return configService.GetMailHostname(context.Background())
	})
	emailHandler.SetDNSService(dnsService) // enables the "Mail DNS setup" records + client-settings endpoint
	dnsHandler := handlers.NewDNSHandler(dnsService)
	dnsHandler.SetCloudflare(cloudflareService) // enables per-domain/record proxy-mode overrides
	sslHandler := handlers.NewSSLHandler(sslService)
	// Bulk Force-HTTPS endpoint needs the DomainService for the
	// tenant-scoped target list (cert rows don't carry tenant_id
	// directly — they're keyed on domain). Wire post-construction so
	// the existing NewSSLHandler signature stays one-arg.
	sslHandler.SetDomainService(domainService)
	wordpressHandler := handlers.NewWordPressHandler(wordpressService)
	backupHandler := handlers.NewBackupHandler(backupService, wordpressService)
	transferService.SetWordPressService(wordpressService)
	// v3.1.48 — wire the 4 services the post-transfer rehydrate
	// orchestrator (RunAllRehydrates) calls. Pre-3.1.48 the
	// destination's SSH authorized_keys / PowerDNS zones / MySQL
	// users / FTP accounts / WordPress wp-config were never
	// rebuilt from Mongo after a panel-records-only transfer
	// re-run; the rows landed but the underlying feature was dead.
	transferService.SetSSHKeyService(sshKeyService)
	transferService.SetDNSService(dnsService)
	transferService.SetDatabaseService(databaseService)
	transferService.SetDomainService(domainService)
	firewallHandler := handlers.NewFirewallHandler(firewallService)
	softwareHandler := handlers.NewSoftwareHandler(softwareService)
	// Mail-stack diagnostic — bare service (stateless), wired only
	// for the WHM "Mail Issues & Resolution" page. Two endpoints:
	// GET /diagnostics/mail-stack and POST /diagnostics/mail-stack/fix.
	mailDiagService := services.NewMailDiagnosticService()
	mailDiagHandler := handlers.NewMailDiagHandler(mailDiagService)

	// Mail-Suite admin: tracks registered deployments of the separate
	// mail-suite product (subdir mail-suite/) and proxies per-domain
	// "Enable Mail" + status checks to them. Does NOT replace the
	// existing email handlers.
	mailSuiteService := services.NewMailSuiteService(db, cfg)
	mailSuiteHandler := handlers.NewMailSuiteHandler(mailSuiteService)

	// Mail logo (BIMI): stores one shared SVG, serves it publicly over HTTPS,
	// and publishes per-domain default._bimi TXT records pointing at it.
	bimiService := services.NewBIMIService(db, dnsService, cfg.Domain)
	bimiHandler := handlers.NewBIMIHandler(bimiService, domainService)
	monitoringHandler := handlers.NewMonitoringHandler(monitoringService)
	logHandler := handlers.NewLogHandler(logService)
	mailLogHandler := handlers.NewMailLogHandler(mailLogService)
	cronHandler := handlers.NewCronHandler(cronService)
	fileHandler := handlers.NewFileHandler(fileService)
	sshKeyHandler := handlers.NewSSHKeyHandler(sshKeyService, db)
	processHandler := handlers.NewProcessHandler(processService)
	resourceHandler := handlers.NewResourceHandler(resourceService)
	// Hand the user service to the resource handler so the per-vendor
	// rollup can reuse the shared `du -sb` cache instead of running a
	// parallel disk walk on every page render.
	resourceHandler.SetUserService(userService)
	notificationHandler := handlers.NewNotificationHandler(notificationService)
	auditHandler := handlers.NewAuditHandler(auditService)
	configHandler := handlers.NewConfigHandler(configService)
	panelMailHandler := handlers.NewPanelMailHandler(panelMailService)
	cloudflareHandler := handlers.NewCloudflareHandler(cloudflareService)
	cloudflareHandler.SetSyncService(cloudflareSyncService)
	// Branding (panel name + logo + favicon). Singleton in server_config,
	// served publicly via /api/v1/branding so index.html can fetch the
	// favicon BEFORE any auth token exists.
	brandingService := services.NewBrandingService(db)
	brandingHandler := handlers.NewBrandingHandler(brandingService)
	// Home page — public landing at GET /. Singleton in server_config
	// (separate doc from branding so the schema stays narrow). Disabled
	// by default; the GET / handler below falls back to the historical
	// /whm/ redirect when home_page.enabled is false.
	homePageService := services.NewHomePageService(db)
	homePageHandler := handlers.NewHomePageHandler(homePageService)
	maintenanceHandler := handlers.NewMaintenanceHandler(maintenanceService)
	diskCleanupHandler := handlers.NewDiskCleanupHandler(services.NewDiskCleanupService(backupService, db))
	deployHandler := handlers.NewDeployHandler(deployService)
	projectHandler := handlers.NewProjectHandler(projectService)
	dashboardHandler := handlers.NewDashboardHandler(dashboardService)
	userHandler := handlers.NewUserHandler(userService)
	// Wire AuthService into UserHandler so AdminImpersonateVendor can mint
	// short-lived tokens for the "Login as vendor" button on WHM Vendors.
	userHandler.SetAuthService(authService)
	packageHandler := handlers.NewPackageHandler(packageService)
	// Wire the user service so the Approve handler can swap a vendor's
	// package on approval without PackageService needing a direct
	// UserService dep (which would create an import cycle).
	packageHandler.SetUserService(userService)
	transferHandler := handlers.NewTransferHandler(transferService)
	transferTokenHandler := handlers.NewTransferTokenHandler(transferTokenService, db)

	// API tokens + outbound webhook services. Both reuse the AES-GCM key
	// loaded above — tokens hash secrets with bcrypt (no decrypt path), but
	// webhook signing secrets are encrypted at rest so the panel can produce
	// signatures on every dispatch without prompting the operator. Wiring
	// the webhook service into the relevant resource services lets them fire
	// `domain.created`, `ssl.issued`, etc. without a circular import.
	apiTokenService := services.NewAPITokenService(db, cfg.AppEnv)
	// Guest-link service: mints + verifies the one-time, browser-locked,
	// single-domain login links (external API scope guest:create → no-login
	// /api/v1/guest/* surface). Uses the JWT secret to sign the short-lived
	// role="guest" session token.
	guestLinkService := services.NewGuestLinkService(db, cfg.AppEnv, cfg.JWTSecret)
	webhookService := services.NewWebhookService(db, encKey)
	// Register the dispatcher on the package-level bus. Any service that
	// calls services.EmitEvent now routes through this dispatcher; calls
	// before this line are silent no-ops, which is fine because we wire
	// it before the HTTP listener starts.
	services.SetWebhookEmitter(webhookService)
	// Hand the AES-GCM-secret services to the transfer pipeline so a
	// migration can re-encrypt webhook signing secrets and project
	// GitHub PATs under the destination's APP_ENCRYPTION_KEY. Without
	// these wires the transfer falls back to dropping each cipher and
	// the operator has to rotate every webhook + re-enter every PAT
	// after cutover.
	transferService.SetWebhookService(webhookService)
	transferService.SetProjectService(projectService)
	apiTokenHandler := handlers.NewAPITokenHandler(apiTokenService)
	webhookEPHandler := handlers.NewWebhookEndpointHandler(webhookService)
	programmaticHandler := handlers.NewProgrammaticHandler(domainService, emailService, sslService, projectService, guestLinkService)
	programmaticHandler.SetCloudflareService(cloudflareService)
	programmaticHandler.SetDNSService(dnsService)
	guestHandler := handlers.NewGuestHandler(guestLinkService, emailService, dnsService)
	// Periodic sweep flips status=expired on API tokens past their expiry and
	// used_expired on guest links past their redeem deadline / 30-min window.
	go func() {
		ticker := time.NewTicker(30 * time.Minute)
		defer ticker.Stop()
		for {
			apiTokenService.SweepExpired(context.Background())
			guestLinkService.SweepExpired(context.Background())
			<-ticker.C
		}
	}()

	// Start background metrics collector (every 60 seconds)
	metricsCtx, metricsCancel := context.WithCancel(context.Background())
	defer metricsCancel()
	monitoringService.StartMetricsCollector(metricsCtx, 60*time.Second)

	// Start the mail-log ingestor (tails /var/log/mail.log, records every
	// message from every source into the structured mail_logs collection).
	// Shares the metrics context so it stops cleanly on shutdown.
	mailLogService.StartIngestor(metricsCtx)

	// Install the terminal-jail rcfile. Tenant shells (customer /
	// vendor_staff / developer / support) get bash spawned with
	// --rcfile /etc/serverpanel/jail.bashrc so the interactive prompt
	// refuses cd outside $HOME. Best-effort — logged to stderr if it
	// fails (e.g. read-only /etc), and the terminal handler falls back
	// to a plain login shell when the rcfile is absent.
	if err := agent.EnsureTerminalJailRcfile(context.Background()); err != nil {
		log.Warn().Err(err).Msg("failed to install terminal jail rcfile; tenant shells will run without UX sandbox")
	}

	// Create Fiber app
	app := fiber.New(fiber.Config{
		AppName: "Betazen Server Panel",
		// Proxy awareness — the panel always sits behind nginx on
		// 127.0.0.1, which sets X-Forwarded-For/X-Real-IP. Without these
		// settings c.IP() returns the loopback peer (127.0.0.1) for EVERY
		// request, collapsing all per-IP rate limiters (WHM/cPanel/login)
		// into a single global bucket — one noisy client locked everyone
		// out and a distributed login brute-force was never throttled
		// per-attacker. Trusting only the loopback proxy makes c.IP()
		// resolve the real client so the limiters work per-IP.
		EnableTrustedProxyCheck: true,
		TrustedProxies:          []string{"127.0.0.1", "::1"},
		ProxyHeader:             fiber.HeaderXForwardedFor,
		// 10 GB max body — File Manager uploads (raised from 500 MB
		// in 3.1.28). Operators routinely need to drop in full
		// website tarballs / database dumps / video assets, and the
		// previous 500 MB cap kicked them to scp/sftp for anything
		// real. fasthttp streams large multipart bodies to disk via
		// the OS temp dir, so this doesn't pin 10 GB of RAM per
		// upload. nginx's matching client_max_body_size lives in
		// install.sh — operators on existing installs need to bump
		// `/etc/nginx/sites-enabled/serverpanel` from 500M to 10G
		// (or run `bzpanel heal-panel-vhost` once that ships).
		BodyLimit:    10 * 1024 * 1024 * 1024,
		// 60 min (raised from 30 in 3.1.216) so a synchronous multi-service
		// provision/import of a large monorepo — e.g. a 19-service NestJS +
		// Next.js repo whose first build runs one root `npm install` plus a
		// build per service — has headroom to finish within a single request.
		// The WHM client lifts its own 60s timeout for these build endpoints
		// (see frontend lib/api.ts), and nginx proxy_read_timeout is 3600s+.
		ReadTimeout:  60 * time.Minute,
		WriteTimeout: 60 * time.Minute,
		IdleTimeout:  5 * time.Minute,
		ErrorHandler: customErrorHandler,
	})

	// Global middleware
	app.Use(recover.New())
	app.Use(middleware.CORS(cfg.CORSAllowOrigins))
	app.Use(middleware.RequestLogger())

	// Health check — the legacy ?dependency-check returns just "ok" so
	// existing uptime probes / load-balancer health checks don't suddenly
	// see a different shape. With ?deps=1 the response widens to include
	// per-dependency status (mariadb, dovecot, postfix, mongo) so the WHM
	// dashboard can surface a banner when something the panel relies on
	// is down. The cost is a few subprocess execs; cached for 5 seconds
	// inside agent helpers to avoid hot-loop fork bombs from a polling
	// dashboard.
	app.Get("/api/v1/health", func(c *fiber.Ctx) error {
		if c.Query("deps") != "1" {
			return c.JSON(fiber.Map{"status": "ok", "service": "serverpanel"})
		}
		ctx := c.UserContext()
		check := func(args ...string) bool {
			_, err := agent.RunCommand(ctx, args[0], args[1:]...)
			return err == nil
		}
		deps := fiber.Map{
			"mariadb":  check("test", "-S", "/run/mysqld/mysqld.sock"),
			"dovecot":  check("systemctl", "is-active", "--quiet", "dovecot"),
			"postfix":  check("systemctl", "is-active", "--quiet", "postfix"),
			"opendkim": check("systemctl", "is-active", "--quiet", "opendkim"),
			"nginx":    check("systemctl", "is-active", "--quiet", "nginx"),
			"pdns":     check("systemctl", "is-active", "--quiet", "pdns"),
		}
		// Whole-box "ok" only when every dep is up. WHM banner reads
		// `status != "ok"` to decide whether to render the warning.
		allOK := true
		for _, ok := range deps {
			if !ok.(bool) {
				allOK = false
				break
			}
		}
		status := "ok"
		if !allOK {
			status = "degraded"
		}
		return c.JSON(fiber.Map{"status": status, "service": "serverpanel", "deps": deps})
	})

	// Version — public, unauthenticated so the login page + the topbar can
	// render the product name/number before a user is signed in. Source of
	// truth is pkg/version so every surface reads the same constants.
	app.Get("/api/v1/version", func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{"success": true, "data": version.Get()})
	})

	// Public transfer-token redeem endpoint. Hit by a destination panel
	// during a migration: no JWT (the token IS the auth), but the handler
	// applies a per-IP rate limit so the bcrypt comparison can't be
	// weaponised for CPU exhaustion. Lives at the public root because
	// /api/v1/whm/* is gated on JWT auth.
	app.Post("/api/v1/transfer/redeem", transferTokenHandler.Redeem)

	// Public UI feature flags — the login pages need to know whether to
	// render the demo-credentials block before any user is signed in, so
	// this is exposed unauthenticated. Only non-sensitive booleans land
	// here; everything secret stays behind the authenticated /config routes.
	app.Get("/api/v1/public-settings", configHandler.PublicSettings)

	// Branding — public read so index.html can pull the favicon + the
	// login page can render the configured logo BEFORE any auth token
	// exists. Writes stay on /api/v1/whm/config/branding (server.manage).
	app.Get("/api/v1/branding", brandingHandler.Get)

	// Mail logo (BIMI) — PUBLIC, unauthenticated: this is the `l=` URL that
	// mail clients fetch to render a domain's logo. Serves the stored SVG with a
	// locked-down CSP + nosniff. 404 until an SVG is uploaded.
	app.Get("/bimi/logo.svg", bimiHandler.ServeLogo)

	// Home page — public read parity with /api/v1/branding. The render
	// itself happens server-side at GET / below, but exposing the JSON
	// keeps the door open for a future preview tab in the WHM admin
	// form without changing the public endpoint.
	app.Get("/api/v1/home-page", homePageHandler.Get)

	// WebSocket: real-time install terminal output
	app.Use("/ws", func(c *fiber.Ctx) error {
		if websocket.IsWebSocketUpgrade(c) {
			return c.Next()
		}
		return fiber.ErrUpgradeRequired
	})
	app.Get("/ws/install-terminal", websocket.New(handlers.NewInstallTerminalWSHandler(cfg.JWTSecret)))
	app.Get("/ws/terminal", websocket.New(handlers.NewTerminalWSHandler(cfg.JWTSecret, db)))
	// Live per-service progress for an async "Import project from JSON" run.
	app.Get("/ws/import-progress/:id", websocket.New(handlers.NewImportProgressWSHandler(cfg.JWTSecret, db)))

	// Register auth routes (shared between WHM and cPanel)
	routes.RegisterAuthRoutes(app, cfg, db, authHandler)

	// Public, rate-limited webmail self-service: mailbox recovery email +
	// forgot/reset password. Consumed by the Betazen Mail webmail (through the
	// mail-suite proxy). No panel JWT — the mutations re-authenticate with the
	// mailbox password or a one-time emailed token. LoginRateLimiter guards the
	// password-verify + token-guess surfaces per IP.
	mailResetHandler := handlers.NewMailResetHandler(emailService, cfg.WebmailPublicURL)
	mailReset := app.Group("/api/v1/mail-reset", middleware.LoginRateLimiter())
	mailReset.Post("/forgot", mailResetHandler.Forgot)
	mailReset.Post("/reset", mailResetHandler.Reset)
	mailReset.Post("/recovery-email", mailResetHandler.SetRecoveryEmail)
	mailReset.Post("/recovery-email/get", mailResetHandler.GetRecoveryEmail)

	// Internal agent callbacks (Sieve mail-incoming hook). Bearer-auth in
	// the handler against /etc/serverpanel/mail-hook.token; not behind
	// JWT because the on-host helper has no user session. Mounted before
	// the JWT-gated whm/cpanel groups so it never trips through their
	// auth middleware.
	mailIncomingHandler := handlers.NewMailIncomingHandler(emailService, db)
	routes.RegisterAgentRoutes(app, mailIncomingHandler)

	// Register WHM routes (vendor panel)
	whmHandlers := &routes.WHMHandlers{
		AuditService: auditService,
		Domain:       domainHandler,
		App:          appHandler,
		Package:      packageHandler,
		Database:     databaseHandler,
		FTP:          ftpHandler,
		Email:        emailHandler,
		DNS:          dnsHandler,
		SSL:          sslHandler,
		Backup:       backupHandler,
		WordPress:    wordpressHandler,
		Firewall:     firewallHandler,
		Software:     softwareHandler,
		Monitoring:   monitoringHandler,
		Log:          logHandler,
		Cron:         cronHandler,
		File:         fileHandler,
		SSHKey:       sshKeyHandler,
		Process:      processHandler,
		Resource:     resourceHandler,
		Notification: notificationHandler,
		Audit:        auditHandler,
		Config:       configHandler,
		PanelMail:    panelMailHandler,
		Cloudflare:   cloudflareHandler,
		Branding:     brandingHandler,
		HomePage:     homePageHandler,
		Maintenance:  maintenanceHandler,
		DiskCleanup:  diskCleanupHandler,
		Deploy:       deployHandler,
		Project:      projectHandler,
		User:         authHandler,
		UserMgmt:     userHandler,
		Dashboard:    dashboardHandler,
		Transfer:     transferHandler,
		TransferTok:  transferTokenHandler,
		Webhook:      webhookHandler,
		APIToken:     apiTokenHandler,
		WebhookEP:    webhookEPHandler,
		Programmatic: programmaticHandler,
		MailDiag:     mailDiagHandler,
		MailSuite:    mailSuiteHandler,
		MailLog:      mailLogHandler,
		BIMI:         bimiHandler,
	}
	routes.RegisterWHMRoutes(app, cfg, db, whmHandlers)

	// Register cPanel routes (customer panel)
	routes.RegisterCPanelRoutes(app, cfg, db, whmHandlers)

	// Register the token-authenticated programmatic API surface. Lives at
	// /api/v1/external/* so it doesn't collide with the JWT-gated whm /
	// cpanel groups; the token middleware injects a CallerScope identical
	// to what InjectScope would produce, so existing services apply tenant
	// scoping the same way.
	routes.RegisterProgrammaticAPI(app, cfg, db, apiTokenService, &routes.DeveloperHandlers{
		APIToken:     apiTokenHandler,
		WebhookEP:    webhookEPHandler,
		Programmatic: programmaticHandler,
	})

	// Register the no-login guest surface: public /api/v1/guest/redeem plus
	// the GuestAuth-gated /api/v1/guest/* group. Hard-scoped to one domain;
	// the magic link itself is served by the User Panel SPA at /user-panel/m/.
	routes.RegisterGuestRoutes(app, cfg, guestLinkService, guestHandler)

	// Serve WHM React SPA.
	//
	// Hashed asset bundles (index-<hash>.js / .css) live under /assets/ and
	// are safe to cache aggressively — their filenames change on every build
	// so a client never needs to re-fetch the same URL. Everything else
	// (notably index.html) must be no-store so browsers can't keep serving
	// a stale HTML that references an old bundle name after a deploy.
	//
	// NOTE: Do NOT register a redirect handler for the bare /whm path. Fiber
	// v2 runs in non-strict-routing mode by default, so a handler for "/whm"
	// also matches "/whm/" — a redirect to "/whm/" would match its own
	// handler and loop forever (the exact bug that made 'Edit not work':
	// the whole WHM page never loaded past the redirect).
	// Public API + webhook documentation served straight from the
	// repo's `docs/` tree. No auth — these are operator-facing
	// reference docs (the same content lives in the public GitHub
	// repo). Cache for an hour so a casual reader doesn't hammer the
	// disk on every navigation, but stays short enough that a doc
	// fix lands within an hour of the next deploy without manual
	// cache-bust. The Static handler auto-serves `index.html` for
	// directory requests so /docs/api/ and /docs/api/index.html
	// reach the same page.
	app.Static("/docs", "./docs", fiber.Static{
		MaxAge: 3600,
		Browse: false, // never expose a directory listing
	})
	// Bare `/docs` (no trailing slash) — Fiber's Static treats the
	// root as the directory mount, so a redirect lands the operator
	// on the API index page instead of the empty top-level docs/.
	app.Get("/docs", func(c *fiber.Ctx) error {
		return c.Redirect("/docs/api/", fiber.StatusFound)
	})
	app.Get("/docs/", func(c *fiber.Ctx) error {
		return c.Redirect("/docs/api/", fiber.StatusFound)
	})

	app.Static("/whm/assets", "./frontend/apps/whm/dist/assets", fiber.Static{
		MaxAge: 31536000, // 1 year — safe because filenames are hashed
	})
	// PWA artefacts live in dist/ root (NOT dist/assets/) — vite-plugin-pwa
	// emits sw.js, manifest.webmanifest, registerSW.js, workbox-<hash>.js,
	// and pwa-icon.svg there. Browsers refuse to register a service worker
	// served as text/html, so we MUST serve these as their real files
	// before the SPA catchall below sweeps them up. Each handler reads
	// the file off disk; Fiber sets Content-Type from the extension.
	//
	// Service workers also require a same-scope Service-Worker-Allowed
	// header when scope > the SW's directory; we set it explicitly so a
	// reverse proxy that strips it doesn't silently disable PWA install.
	servePWAFile := func(diskPath string) func(*fiber.Ctx) error {
		return func(c *fiber.Ctx) error {
			// no-store on sw.js so a deploy lands on the next page load
			// instead of waiting 24 h for the browser's HTTP cache to
			// expire (workbox does its own update flow, but only if it
			// can re-fetch the SW itself).
			if strings.HasSuffix(diskPath, "sw.js") || strings.HasSuffix(diskPath, "registerSW.js") {
				c.Set("Cache-Control", "no-store, no-cache, must-revalidate")
				c.Set("Service-Worker-Allowed", "/")
			}
			return c.SendFile(diskPath)
		}
	}
	app.Get("/whm/sw.js", servePWAFile("./frontend/apps/whm/dist/sw.js"))
	app.Get("/whm/registerSW.js", servePWAFile("./frontend/apps/whm/dist/registerSW.js"))
	app.Get("/whm/manifest.webmanifest", servePWAFile("./frontend/apps/whm/dist/manifest.webmanifest"))
	app.Get("/whm/pwa-icon.svg", servePWAFile("./frontend/apps/whm/dist/pwa-icon.svg"))
	// Workbox's runtime bundle name is hashed (e.g. workbox-a3c94b52.js) —
	// glob it so a hash bump after the next build doesn't need a code
	// change here. Fiber's `+` glob matches one URL segment, which is
	// what we want (no slash inside the filename).
	app.Get("/whm/workbox-+.js", func(c *fiber.Ctx) error {
		// Re-derive the actual filename from the request path; resist
		// directory-traversal by rejecting any "/" inside the matched
		// segment (Fiber's `+` already does this, belt + braces).
		name := strings.TrimPrefix(c.Path(), "/whm/")
		if strings.ContainsAny(name, "/\\") {
			return fiber.ErrBadRequest
		}
		c.Set("Cache-Control", "public, max-age=31536000, immutable")
		return c.SendFile("./frontend/apps/whm/dist/" + name)
	})
	sendWHMIndex := func(c *fiber.Ctx) error {
		c.Set("Cache-Control", "no-store, no-cache, must-revalidate")
		c.Set("Pragma", "no-cache")
		c.Set("Expires", "0")
		return c.SendFile("./frontend/apps/whm/dist/index.html")
	}
	app.Get("/whm", sendWHMIndex)
	app.Get("/whm/", sendWHMIndex)
	app.Get("/whm/*", sendWHMIndex)

	// Serve the vendor / customer panel SPA. Canonical mount point is
	// /user-panel/* — this is the workspace for every non-platform-owner
	// role (vendor_admin, vendor_staff, developer, support, customer).
	// The historical /cpanel/* prefix still 301-redirects below so any
	// bookmark from the prior URL keeps working.
	app.Static("/user-panel/assets", "./frontend/apps/cpanel/dist/assets", fiber.Static{
		MaxAge: 31536000,
	})
	// PWA artefacts — same pattern as the WHM block above. See the
	// comments there for why each file is registered explicitly
	// instead of falling through to the catchall.
	servePWAUserPanelFile := func(diskPath string) func(*fiber.Ctx) error {
		return func(c *fiber.Ctx) error {
			if strings.HasSuffix(diskPath, "sw.js") || strings.HasSuffix(diskPath, "registerSW.js") {
				c.Set("Cache-Control", "no-store, no-cache, must-revalidate")
				c.Set("Service-Worker-Allowed", "/")
			}
			return c.SendFile(diskPath)
		}
	}
	app.Get("/user-panel/sw.js", servePWAUserPanelFile("./frontend/apps/cpanel/dist/sw.js"))
	app.Get("/user-panel/registerSW.js", servePWAUserPanelFile("./frontend/apps/cpanel/dist/registerSW.js"))
	app.Get("/user-panel/manifest.webmanifest", servePWAUserPanelFile("./frontend/apps/cpanel/dist/manifest.webmanifest"))
	app.Get("/user-panel/pwa-icon.svg", servePWAUserPanelFile("./frontend/apps/cpanel/dist/pwa-icon.svg"))
	app.Get("/user-panel/workbox-+.js", func(c *fiber.Ctx) error {
		name := strings.TrimPrefix(c.Path(), "/user-panel/")
		if strings.ContainsAny(name, "/\\") {
			return fiber.ErrBadRequest
		}
		c.Set("Cache-Control", "public, max-age=31536000, immutable")
		return c.SendFile("./frontend/apps/cpanel/dist/" + name)
	})
	sendUserPanelIndex := func(c *fiber.Ctx) error {
		c.Set("Cache-Control", "no-store, no-cache, must-revalidate")
		c.Set("Pragma", "no-cache")
		c.Set("Expires", "0")
		return c.SendFile("./frontend/apps/cpanel/dist/index.html")
	}
	app.Get("/user-panel", sendUserPanelIndex)
	app.Get("/user-panel/", sendUserPanelIndex)
	app.Get("/user-panel/*", sendUserPanelIndex)

	// Legacy /cpanel/* → /user-panel/* 301 alias. One-release deprecation
	// so existing bookmarks don't break the day we ship the rename. Asset
	// requests get the same treatment so a stale index.html that still
	// points at /cpanel/assets/index.js doesn't 404.
	cpanelAlias := func(c *fiber.Ctx) error {
		newPath := "/user-panel" + strings.TrimPrefix(c.Path(), "/cpanel")
		if newPath == "/user-panel" {
			newPath = "/user-panel/"
		}
		if q := c.Request().URI().QueryString(); len(q) > 0 {
			newPath += "?" + string(q)
		}
		return c.Redirect(newPath, fiber.StatusMovedPermanently)
	}
	app.Get("/cpanel", cpanelAlias)
	app.Get("/cpanel/", cpanelAlias)
	app.Get("/cpanel/*", cpanelAlias)

	// Root redirect based on role. vendor_owner is the only role that
	// belongs in WHM; every other authenticated role goes to the user
	// panel. Unauthenticated visitors get the public home page when
	// the operator has enabled it from WHM → Server Settings → Home
	// Page; otherwise we keep the historical "land on /whm/login"
	// fallback so a fresh install behaves the same as before.
	//
	// Preview override: GET /?preview=1 ALWAYS renders the home page,
	// regardless of (a) authenticated role and (b) the enabled flag.
	// This is the path the WHM admin's Preview link uses so an operator
	// can see their draft before publishing it AND so a logged-in
	// platform owner can review the live page without having to open
	// an incognito window. The page only renders operator-supplied
	// content (no secrets), so widening this surface is safe.
	app.Get("/", middleware.OptionalAuth(cfg, db), func(c *fiber.Ctx) error {
		preview := c.Query("preview") == "1"
		if !preview {
			role, _ := c.Locals("role").(string)
			switch role {
			case "vendor_owner":
				return c.Redirect("/whm/")
			case "vendor_admin", "vendor_staff", "developer", "support", "customer":
				return c.Redirect("/user-panel/")
			}
		}
		home, herr := homePageService.Get(c.UserContext())
		if herr == nil && (home.Enabled || preview) {
			if rerr := handlers.RenderHomePage(c.UserContext(), c, homePageService, brandingService); rerr == nil {
				return nil
			}
			// Fall through to the redirect on render failure — never
			// 500 the root URL. A broken template should degrade to
			// the pre-feature behaviour, not a white-screen.
		}
		return c.Redirect("/whm/")
	})

	// Graceful shutdown
	go func() {
		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan
		log.Info().Msg("Shutting down server...")
		_ = app.Shutdown()
	}()

	// Trash purger — every 6 hours, permanently delete vendors whose
	// 15-day trash window has elapsed. Runs one pass immediately at
	// startup so a crash+restart doesn't let a due-today trash linger
	// an extra 6 hours. Errors are logged but don't stop the loop —
	// the next tick will retry.
	go func() {
		purge := func() {
			bg, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			n, err := userService.PurgeExpiredTrash(bg)
			if err != nil {
				log.Warn().Err(err).Msg("trash purge failed")
				return
			}
			if n > 0 {
				log.Info().Int("purged", n).Msg("trash purger removed expired vendors")
			}
		}
		purge()
		ticker := time.NewTicker(6 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			purge()
		}
	}()

	// One-shot boot-time recovery for SSL bulk-issuance jobs that were
	// mid-flight when the server last shut down. The detached
	// goroutine writes progress to Mongo after every domain, so any
	// "running" row that hasn't been touched in 10+ minutes is a job
	// whose goroutine died (panic, OOM, kill). Mark them failed so the
	// operator's WHM SSL page can render a clear terminal state
	// instead of a forever-spinning progress bar.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		sslService.SSLBulkRecoverOnBoot(ctx)
	}()

	// Branded default pages (welcome + 4xx/5xx error set) + nginx snippets are
	// re-materialised on every boot from the current branding logo. This is the
	// migration/transfer-safety net: the HTML is embedded in the binary, so a
	// freshly moved/rebuilt server self-heals its error pages + welcome logo
	// without any external asset copy.
	//
	// SYNCHRONOUS on purpose (not a goroutine): every vhost template `include`s
	// these snippets, so they MUST exist before the nginx fd-limit/health
	// goroutine below runs `nginx -t` / restarts nginx, and before the first
	// new-domain create. It only writes ~35 small files, so the few ms it adds
	// before Listen is well worth closing that ordering hazard.
	func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		welcomeLogo := ""
		if b, err := brandingService.Get(ctx); err == nil && b != nil {
			welcomeLogo = b.WelcomeLogoDataURL
		}
		if err := agent.EnsureDefaultWebAssets(ctx, welcomeLogo); err != nil {
			log.Warn().Err(err).Msg("EnsureDefaultWebAssets failed on boot")
		}
	}()

	// One-time heal for boxes whose mongod is still pinned to the legacy 0.5 GB
	// WiredTiger cache (the old config-page default): raise it to the RAM-based
	// recommendation live, without restarting mongod. A too-small cache on the
	// shared mongod makes every hosted app slow.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		configService.HealMongoCacheOnBoot(ctx)
	}()

	// Same boot-recovery for Cloudflare sync jobs: any run left "running" when
	// the process died is marked failed (sync is idempotent — the operator
	// re-runs). Mirrors the SSL bulk-job recovery above.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cloudflareSyncService.RecoverStaleOnBoot(ctx)
	}()

	// Same boot-recovery for bulk domain-upload jobs: any run left "queued"/
	// "running" when the process died is marked failed so the Domains modal shows
	// a terminal state instead of a forever-spinning progress bar.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		domainService.RecoverStaleBulkUploadJobsOnBoot(ctx)
	}()

	// Same boot-recovery for async project-import jobs: a job left "running"
	// when the process died (restart/crash mid-import) is marked failed so the
	// import modal shows a terminal state instead of spinning forever.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		projectService.RecoverStaleImportJobsOnBoot(ctx)
	}()

	// One-time serial-number backfill for Deploy Software services (v3.1.268):
	// pre-existing services have sl_no 0, so assign deterministic serials (per
	// project, in creation order) once on boot. Idempotent — a no-op after the
	// first run. Generous timeout: it touches one small collection with a cheap
	// per-project loop.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		projectService.BackfillServiceSlNo(ctx)
	}()

	// Cloudflare nameserver auto-verification sweep. Every 20 minutes (and once
	// ~30s after boot) it re-runs the live delegation + CF-status check for each
	// connected zone and stores it on the zone (ns_state / ns_checked_at /
	// cf_status), so the panel auto-reflects when a registrar nameserver cutover
	// completes — the operator never has to click "Check nameservers". No-op when
	// Cloudflare is disabled; per-zone errors are swallowed inside the sweep.
	go func() {
		sweep := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			defer cancel()
			n, err := cloudflareService.SweepNameservers(ctx)
			if err != nil {
				log.Warn().Err(err).Msg("cloudflare nameserver auto-verify sweep failed")
				return
			}
			if n > 0 {
				log.Info().Int("checked", n).Msg("cloudflare nameserver auto-verify sweep complete")
			}
		}
		time.Sleep(30 * time.Second) // let boot settle before the first pass
		sweep()
		ticker := time.NewTicker(20 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			sweep()
		}
	}()

	// What a server move leaves behind, once a day: the old per-domain mail hosts,
	// certificates that can no longer renew, Cloudflare records of a former server,
	// and nameserver addresses the registry still has for it (only reported — the
	// registrar must change those).
	go func() {
		sweep := func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
			defer cancel()
			if rep, err := services.RetireLegacyMailHosts(ctx, db, cloudflareService, configService.GetMailHostname(ctx), true); err != nil {
				log.Warn().Err(err).Msg("old mail.<domain> hosts: not checked")
			} else if len(rep.Changes)+len(rep.Certs) > 0 || len(rep.Errors) > 0 {
				log.Info().Strs("hosts", rep.Hosts).Int("records", len(rep.Changes)).Int("certs", len(rep.Certs)).
					Str("cert_backup", rep.CertBackup).Str("record_backup", rep.RecordBackup).Strs("errors", rep.Errors).Msg("old mail.<domain> hosts removed")
			}
			if cloudflareService.IsEnabled(ctx) {
				if reps, err := services.LinkCloudflareZones(ctx, dnsService, cloudflareService, true); err != nil {
					log.Warn().Err(err).Msg("zones served from Cloudflare: not checked")
				} else {
					for i := range reps {
						linkCloudflareZone(ctx, &reps[i])
					}
				}
			}
			if n, err := cloudflareService.FixFormerServerRecords(ctx); err != nil {
				log.Warn().Err(err).Msg("former server records: not all could be checked")
			} else if n > 0 {
				log.Info().Int("fixed", n).Msg("former server records corrected at Cloudflare")
			}
			if issues, err := services.CheckRegistryNameservers(ctx, db, true); err == nil && len(issues) > 0 {
				log.Warn().Msg(services.RegistryNSMessage(issues))
			}
			if fixed, failed := sslService.RepairBlockedRenewals(ctx); fixed+failed > 0 {
				log.Info().Int("fixed", fixed).Int("failed", failed).Msg("stuck certificate renewals repaired")
			}
			if issued, failed := projectService.IssueMissingCerts(ctx); len(issued)+len(failed) > 0 {
				log.Info().Strs("issued", issued).Strs("failed", failed).Msg("app domains without a certificate: tried again")
			}
			// Sites that call their own API by its public name and that the
			// owner chose to answer on this server: prove each one again, take
			// out the ones that no longer pass. Own time budget, so a long
			// step above cannot cut it short.
			lctx, lcancel := context.WithTimeout(context.Background(), 30*time.Minute)
			if rep, err := services.RunLoopbackHostsDaily(lctx); err != nil {
				log.Warn().Err(err).Msg("local answers for self-hosted domains: check failed")
			} else if rep != nil && (rep.Changed || len(rep.Errors) > 0) {
				log.Info().Strs("added", rep.Added).Strs("removed", rep.Removed).Strs("errors", rep.Errors).Int("local", len(rep.Mapped)).Msg("local answers for self-hosted domains updated")
			}
			lcancel()
		}
		time.Sleep(5 * time.Minute)
		sweep()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			sweep()
		}
	}()

	// Daily domain maintenance — two passes back-to-back:
	//
	//  1. WHOIS refresh on every APEX domain (subdomains skipped — they
	//     share their parent's registration, so RDAP-ing them wastes
	//     quota AND some TLD RDAP servers refuse subdomain queries
	//     outright). Re-pulls registrar / purchased-on / expires-on /
	//     nameservers and writes them back to Mongo. Without this the
	//     expiry sweep that runs immediately after would email based on
	//     whatever the operator typed at create-time — often months
	//     stale, leading to "5 days left" emails on a domain the
	//     vendor renewed weeks ago, OR silent misses for a domain that
	//     never had expires_on set.
	//
	//  2. Expiry-notification sweep (existing) — walks the now-fresh
	//     ExpiresOn data and sends the most-urgent unsent warning in
	//     the ladder (60 / 45 / 30 / 15 / 7 / 5 / 4 / 3 / 2 / 1 days).
	//     The notifier tracks which bucket was last sent on the domain
	//     doc so we don't spam; renewals (ExpiresOn pushed out) auto-
	//     reset the tracker.
	//
	// Runs one pass at startup so a boot that lands exactly on a bucket
	// boundary doesn't wait up to 24h to warn. Errors per pass are
	// logged; the loop never exits.
	//
	// 15-minute timeout fits a 10k-domain panel: each WHOIS call is
	// budgeted at 25s (bulkRefreshPerDomainTTL) with a 5-worker pool,
	// so 10k apex domains take ~10k * 25s / 5 = ~14 minutes worst
	// case; the expiry sweep is in-process Mongo + email and adds
	// seconds at most.
	go func() {
		sweep := func() {
			bg, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
			defer cancel()

			// Pass 1: WHOIS refresh for apex domains. A partial /
			// transient RDAP outage gets logged; we proceed to the
			// expiry sweep regardless so a network blip can't suppress
			// pending notifications for domains whose data is already
			// accurate enough.
			if res, err := domainService.RunDailyWhoisRefresh(bg); err != nil {
				log.Warn().Err(err).Msg("daily whois refresh failed (proceeding to expiry sweep anyway)")
			} else if res != nil && (res.Refreshed > 0 || res.Failed > 0) {
				log.Info().
					Int("refreshed", res.Refreshed).
					Int("failed", res.Failed).
					Int("apex", res.Apex).
					Int("skipped_subdomain", res.SkippedSubdomain).
					Msg("daily whois refresh: pass 1 complete")
			}

			// Pass 2: notification sweep on the now-fresh data.
			sent, err := notifierService.RunDomainExpirySweep(bg)
			if err != nil {
				log.Warn().Err(err).Msg("domain expiry sweep failed")
				return
			}
			if sent > 0 {
				log.Info().Int("sent", sent).Msg("domain expiry sweep sent warning emails")
			}
		}
		sweep()
		ticker := time.NewTicker(24 * time.Hour)
		defer ticker.Stop()
		for range ticker.C {
			sweep()
		}
	}()

	// Self-healing: a fresh server-transfer import can leave nginx
	// broken because the imported roster of vhosts blows past the
	// default server_names_hash_bucket_size: 64. Bumping the directive
	// in /etc/nginx/nginx.conf is idempotent and a no-op on healthy
	// installs, so we run it unconditionally at boot. Background
	// goroutine because reading nginx.conf + nginx -t can take a
	// second on a slow VPS and we don't want to delay HTTP listen.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		// Raise nginx's open-file-descriptor limits FIRST. A box hosting
		// hundreds of vhosts (each opening 2 log files) exceeds the default
		// 1024 soft limit, at which point `nginx -s reload` silently fails to
		// respawn workers — so every panel-issued config change (add domain,
		// issue SSL, attach domain) stops taking effect until a manual
		// restart. EnsureNginxFileLimits sets worker_rlimit_nofile +
		// systemd LimitNOFILE and, only if it had to change something,
		// restarts nginx once to apply. Idempotent no-op on healthy installs.
		if changed, err := agent.EnsureNginxFileLimits(ctx); err != nil {
			log.Warn().Err(err).Msg("nginx fd-limit ensure failed")
		} else if changed {
			log.Info().Msg("nginx fd-limits raised (worker_rlimit_nofile + LimitNOFILE) and nginx restarted")
		}
		if err := agent.EnsureNginxHealthy(ctx); err != nil {
			log.Warn().Err(err).Msg("nginx self-heal: still unhealthy after server_names_hash bump")
		} else {
			log.Info().Msg("nginx self-heal: config OK")
		}
	}()

	// Self-healing: if an admin pointed the panel at a custom domain
	// and an LE cert was issued, but the nginx vhost was never upgraded
	// to the SSL variant (happens when they clicked Update Domain on a
	// build that pre-dated the SSL-rewrite fix), restore the :443 block
	// now. Idempotent — bails out if the vhost already has listen 443.
	// Runs in a goroutine so a slow shell-out on the first request
	// doesn't delay server.Listen.
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		configService.ReconcilePanelDomain(ctx)
	}()

	// Start server
	addr := ":" + cfg.ServerPort
	if cfg.TLSCert != "" && cfg.TLSKey != "" {
		log.Info().Str("addr", addr).Msg("Starting HTTPS server")
		if err := app.ListenTLS(addr, cfg.TLSCert, cfg.TLSKey); err != nil {
			log.Fatal().Err(err).Msg("Server failed")
		}
	} else {
		log.Info().Str("addr", addr).Msg("Starting HTTP server")
		if err := app.Listen(addr); err != nil {
			log.Fatal().Err(err).Msg("Server failed")
		}
	}
}

func customErrorHandler(c *fiber.Ctx, err error) error {
	code := fiber.StatusInternalServerError
	if e, ok := err.(*fiber.Error); ok {
		code = e.Code
	}
	// Derive a machine-readable code from the resolved HTTP status instead
	// of always reporting INTERNAL_ERROR — a routine 404/401/403 was being
	// mislabeled as a 500-class failure, confusing clients that branch on
	// error.code and skewing log/alert triage.
	errCode := "INTERNAL_ERROR"
	switch code {
	case fiber.StatusBadRequest:
		errCode = "BAD_REQUEST"
	case fiber.StatusUnauthorized:
		errCode = "UNAUTHORIZED"
	case fiber.StatusForbidden:
		errCode = "FORBIDDEN"
	case fiber.StatusNotFound:
		errCode = "NOT_FOUND"
	case fiber.StatusMethodNotAllowed:
		errCode = "METHOD_NOT_ALLOWED"
	case fiber.StatusTooManyRequests:
		errCode = "RATE_LIMITED"
	}
	return c.Status(code).JSON(fiber.Map{
		"success": false,
		"error": fiber.Map{
			"code":    errCode,
			"message": err.Error(),
		},
	})
}
