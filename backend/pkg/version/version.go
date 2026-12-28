// Package version is the single source of truth for the product name and
// release number. The frontend fetches these over /api/v1/version and
// renders them in the WHM top bar so every surface — logs, health checks,
// UI, API responses — reads from the same constants.
//
// Bumping a release:
//   - patch fix        → bump Patch
//   - new feature      → bump Minor, reset Patch
//   - breaking change  → bump Major, reset Minor + Patch
//
// Anything more sophisticated (build SHA, channel) can be set via ldflags
// later without touching call sites.
package version

import "fmt"

const (
	// Name is the product name shown next to the version in the UI.
	Name = "Betazen Server Panel"

	// Major, Minor, Patch make up the semantic version. Update here; the
	// API response and frontend header pick it up automatically.
	//
	// 3.1.56 (2026-05-17) — In-panel "How to use" guides.
	//
	// Two new pages, same component shape:
	//   - cpanel /help ("How to use the panel") — vendor-facing.
	//     Walks login → domains → DNS → SSL → email → databases →
	//     Deploy Software → WordPress → File Manager → Terminal →
	//     Backups → Team → Security → FAQ. Each block deep-links to
	//     the matching sidebar surface so help and action live one
	//     click apart. No API calls, no auth-scoped data — purely
	//     static content rendered from a typed sections array.
	//   - whm /help ("Owner Guide") — owner-facing. Same shape with
	//     content tailored to running WHM: vendors, packages, server
	//     settings, software/runtimes, transfer, monitoring, DNS at
	//     scale, mail issues, firewall + shell, maintenance tools.
	//
	// Left-nav + search across all sections, sticky on desktop, wraps
	// horizontally on mobile. Search matches section labels, intros,
	// block titles, and step text — every piece of content is reachable
	// without scrolling through unrelated chapters. Sidebar entries
	// added under Account (cpanel) and Developer (whm) using the
	// existing BookOpen lucide icon already imported next to API Docs.
	//
	// No backend changes — pure frontend feature. Both apps rebuild
	// clean; the dist size grows by ~30 kB gzipped per app.
	//
	// 3.1.60 (2026-05-17) — Live per-domain progress for bulk SSL
	// issuance.
	//
	// Replaces the synchronous "POST and wait 10 minutes" UX of the
	// WHM SSL page's "Issue / Reissue 27 Certificates" flow with a
	// job-id + poll model. Pre-3.1.60 the operator stared at a
	// "Reissuing 27..." spinner for the whole batch — no idea
	// which domain was running, which had succeeded, or whether
	// the server was even still working. Now:
	//
	//   1. POST /ssl/letsencrypt/bulk returns 202 Accepted with
	//      { job_id, total, status: queued } within ~50ms — the
	//      handler spawns a detached goroutine for the actual
	//      certbot loop.
	//   2. The goroutine walks the de-duped domain list, stamping
	//      current_domain before each call and writing the row
	//      outcome (success / failed + action + cert id / error)
	//      to Mongo as each certbot run finishes.
	//   3. Frontend polls GET /ssl/bulk-jobs/:id every 1.5s. The
	//      "Issue / Reissue" modal swaps to a live-progress view:
	//      progress bar, current-domain indicator with spinning
	//      dot, per-row table that fills in real time (pending →
	//      running → done), Cancel button.
	//   4. On terminal status (completed / cancelled / failed),
	//      polling stops; the modal stays open so the operator can
	//      review per-row outcomes before closing.
	//
	// Cancellation: POST /ssl/bulk-jobs/:id/cancel flips a flag the
	// detached goroutine checks between rows. In-flight certbot
	// calls run to completion (forcing them mid-write could leave
	// half-written cert files); already-issued rows are preserved.
	//
	// Boot-time recovery: a "running" row whose updated_at is older
	// than 10 minutes is marked failed at server startup
	// (RecoverStaleRunningJobs), so a server crash mid-job doesn't
	// leave the WHM page showing a forever-spinning progress bar.
	//
	// Detached context: the goroutine uses context.Background()
	// with a hard 45-minute cap, so closing the modal / refreshing
	// the page / losing network doesn't kill an in-flight 27-cert
	// run. The operator can refresh the SSL page and the modal
	// re-attaches to the same job_id via poll.
	//
	// New model: SSLBulkJob (in ColSSLBulkJobs collection) carries
	// status, total, success/failed/issued/reissued counts,
	// progress %, current_domain pointer, full per-row items[],
	// wildcard/reissue flags, cancel_requested flag, started_at /
	// finished_at / updated_at timestamps.
	//
	// VALIDATION
	//
	// 11 new unit tests (ComputeBulkJobProgress matrix) lock the
	// rounding behaviour the frontend's progress bar reads. The
	// goroutine-level integration needs a live Mongo so it's
	// covered by manual smoke after deploy rather than unit
	// tests.
	//
	// FILES TOUCHED
	//   - backend/internal/models/ssl.go (+SSLBulkJob, +SSLBulkJobStatus*, +IssueLetsEncryptBulkStartResponse)
	//   - backend/internal/database/collections.go (+ColSSLBulkJobs)
	//   - backend/internal/services/ssl_bulk_job_service.go (NEW — 360 lines)
	//   - backend/internal/services/ssl_bulk_job_service_test.go (NEW)
	//   - backend/internal/handlers/ssl_handler.go (+poll +cancel handlers, +202 response)
	//   - backend/internal/routes/whm_routes.go (+poll/cancel routes)
	//   - backend/internal/routes/cpanel_routes.go (+poll/cancel routes)
	//   - backend/cmd/server/main.go (+boot-time stale-row recovery)
	//   - frontend/apps/whm/src/pages/SSLPage.tsx (live-progress modal + polling effect + Cancel)
	//
	// 3.1.59 (2026-05-17) — Daily apex-domain WHOIS refresh + richer
	// expiry warnings + dashboard filter pills.
	//
	// Adds a daily-running WHOIS refresh cron that walks every apex
	// domain in the panel, re-pulls registrar / purchased-on /
	// expires-on / nameservers via the existing RDAP-then-whois
	// pipeline, and persists the result. Runs BEFORE the existing
	// expiry-notification sweep so that sweep operates on fresh data
	// — pre-3.1.59 the panel would email "5 days left" on a domain
	// the vendor renewed weeks ago, OR silently miss the warning if
	// expires_on was never set in the first place.
	//
	// Apex-only filter — subdomains share their parent's registration,
	// so RDAP-ing them wastes quota and some TLD RDAP servers refuse
	// subdomain queries outright. IsApexDomain (pure helper in
	// domain_whois_cron.go) uses a PSL-free topological check: a row
	// is apex iff no SHORTER form of its name exists in the panel's
	// domains collection. Works for ccTLD-nested names (acme.co.uk)
	// without any external data source.
	//
	// Bucket ladder expanded from {30, 21, 14, 7, 5, 3, 2, 1} to
	// {60, 45, 30, 15, 7, 5, 4, 3, 2, 1} — operators on registrars
	// that take a month to process bulk renewals need the 60-day
	// heads-up to even queue the renewal in time.
	//
	// Email template now surfaces every registrar detail: Registrar,
	// Purchased on (new), Expires on, Days left, Auto-renew, AND
	// every Nameserver (new). Vendors diagnosing "I renewed but the
	// site still doesn't resolve" can spot a stale-nameservers issue
	// in the warning email itself without logging in.
	//
	// Dashboard "Domains expiring soon" widget gets a filter-pill
	// row: clickable badges for {60, 45, 30, 15, 7, 5, 4, 3, 2, 1}
	// days with cumulative count badges. Per-row details now show
	// Purchased on, Expires on, Nameservers inline (no second
	// fetch).
	//
	// New endpoint: GET /domains/expiring/buckets — returns the
	// canonical bucket ladder + per-bucket count for the caller's
	// tenant scope. Drives the filter-pill row.
	//
	// VALIDATION
	//
	// 15 new unit tests across two packages:
	//   * IsApexDomain rule matrix (9 tests) — apex, subdomain, deep
	//     subdomain, ccTLD apex, ccTLD subdomain, subdomain-when-apex-
	//     missing, case-insensitive, trailing-dot, invalid names
	//   * ExpiryBuckets ladder shape + defensive copy (2 tests)
	//   * BuildDomainExpiry template (4 tests) — every-detail
	//     happy path, blank-fields-hidden, hostile-string escape,
	//     urgent-subject-at-boundary
	//
	// FILES TOUCHED
	//   - backend/internal/services/domain_whois_cron.go (NEW)
	//   - backend/internal/services/domain_whois_cron_test.go (NEW)
	//   - backend/internal/services/notifier_service.go (buckets, NotifyDomainExpiry)
	//   - backend/internal/services/domain_service.go (+ExpiringBucketCounts)
	//   - backend/internal/handlers/domain_handler.go (+ExpiringBuckets)
	//   - backend/internal/routes/whm_routes.go (+route)
	//   - backend/cmd/server/main.go (+WHOIS-refresh pass in sweep loop)
	//   - backend/pkg/mailer/notifications.go (Registered/Nameservers in template)
	//   - backend/pkg/mailer/notifications_test.go (NEW)
	//   - frontend/apps/whm/src/pages/DashboardPage.tsx (filter pills, details)
	//
	// 3.1.58 (2026-05-17) — Tenant-scope guard on AddService.
	//
	// AddService now refuses any request whose primary_domain or any
	// alias_domain isn't a panel-registered domain owned by the
	// project's linked vendor (proj.User). The WHM Add Service modal
	// already enforces this client-side by filtering the dropdown to
	// d.user === project.user — but the v3.1.57 bulk-upload path AND
	// any direct API caller (programmatic /external) bypass that UI
	// filter. Pre-3.1.58 a doctored CSV could:
	//
	//   * attach a service to a hostname not registered in the panel
	//     (install files land under a synthetic sp-<slug> user with
	//     no certbot path, vhost dangles)
	//   * attach a service to a domain owned by a DIFFERENT vendor
	//     (install_dir resolves under /home/<other-vendor>/, breaking
	//     SSL issuance + leaking the vhost across tenant boundaries)
	//
	// The new check fires for every project with proj.User set (i.e.
	// every project provisioned since the 3.1.27 user-pinning hoist).
	// Legacy projects without a linked vendor keep the old fallback
	// so their next AddService doesn't suddenly fail.
	//
	// Rules enforced (assertProjectDomainOwnership in
	// project_service.go):
	//
	//   * primary_domain must be registered in the panel
	//   * primary_domain.user must equal proj.User
	//   * every alias_domain must be registered + owned by proj.User
	//   * if req.User is supplied, it must equal proj.User (a service
	//     can't legitimately span two vendor /home dirs)
	//   * on success, req.User is pinned to proj.User
	//
	// Surfaces in the bulk-upload modal's row table as a per-row error
	// without aborting the batch — the operator can fix the offending
	// rows in their spreadsheet and re-upload only those.
	//
	// VALIDATION
	//
	// 9 unit tests in project_tenant_domain_guard_test.go covering
	// every rule (happy path, primary unregistered, primary cross-
	// tenant, alias unregistered, alias cross-tenant, req.User
	// override refused, legacy escape hatch, case-insensitivity,
	// blank-alias skip). The guard is a pure function with an
	// injected ownerLookup so the tests don't need a Mongo handle.
	//
	// FILES TOUCHED
	//   - backend/internal/services/project_service.go (+guard +helper)
	//   - backend/internal/services/project_tenant_domain_guard_test.go (NEW)
	//
	// 3.1.57 (2026-05-17) — Deploy Software: Bulk Upload Services.
	//
	// Adds a "Bulk upload" button to the Deploy Software project
	// detail drawer that accepts a CSV or .xlsx file and dispatches
	// each row through the EXACT same AddService pipeline the
	// single-row form posts — clone, framework preset apply,
	// install + build, port allocation, systemd unit, nginx vhost,
	// Let's Encrypt SSL. Partial success is normal: one bad row
	// (port clash, build failure, missing primary_domain) does NOT
	// abort the others; the response carries a per-row result
	// table the modal renders so the operator sees exactly which
	// rows need fixing.
	//
	// Why a dedicated parser file: replicating any part of
	// AddService (a 460-line pipeline) in a "batch_create" method
	// would be a maintenance landmine. The bulk path converts each
	// row into the same *models.AddServiceRequest the form posts
	// and hands it to AddService unchanged. Port-conflict, subpath-
	// uniqueness, preset defaulting, vhost reconciliation, SSL
	// issuance — all behave identically across both paths.
	//
	// Columns (canonical / aliases tolerated): name, role,
	// framework, subpath, path_prefix, primary_domain, port,
	// alias_domains, install_cmd, build_cmd, start_cmd,
	// runtime_version, git_branch, env_vars, user. Alias and
	// env-var lists use SEMICOLON as separator (CSV's comma
	// collides with field boundaries). Blank role + known
	// framework → role derived from preset (IsStatic → frontend;
	// else backend). Blank install/build/start cmds + framework
	// preset → AddService fills them in.
	//
	// Transfer compatibility: bulk-added services write to
	// project_services with the same models.ProjectService BSON
	// shape as manually-added ones, so syncProjectServices in
	// transfer_panel_records.go carries them across servers
	// identically — no transfer-side change needed. A regression
	// test (TestBuildBulkServiceRequest_TransferCompat) locks
	// that property so a future engineer can't add a column to
	// the bulk parser without also threading it through the
	// AddServiceRequest + ProjectService schema the transfer
	// importer reads.
	//
	// FILES TOUCHED
	//   - backend/internal/services/project_bulk_service.go    (NEW)
	//   - backend/internal/services/project_bulk_parser_test.go (NEW)
	//   - backend/internal/handlers/project_handler.go          (+BulkAddServices, +BulkAddServicesTemplate)
	//   - backend/internal/routes/whm_routes.go                 (+bulk + template routes)
	//   - frontend/apps/whm/src/components/BulkUploadServicesModal.tsx (NEW)
	//   - frontend/apps/whm/src/pages/DeploySoftwarePage.tsx    (+Bulk upload button + modal wiring)
	//
	// 3.1.55 (2026-05-12) — Vue + Express fullstack preset.
	//
	// Adds a third Vue preset to Deploy Software:
	//
	//   vue-express : Vue 3 (Vite-built static frontend) + Express
	//                 (node backend on $PORT serving /api/*). Pick
	//                 service role=fullstack so the panel wires
	//                 BOTH the static root (dist/) AND the /api
	//                 proxy to the backend port. Mirror of the
	//                 existing fullstack pattern that
	//                 buildRecoveryVhostSpec already supports.
	//
	// Scaffold ships a complete runnable fullstack project:
	//   - package.json with "type": "module" (server.js uses ESM
	//     `import express`)
	//   - vite.config.js with a /api proxy to localhost:3000 so
	//     `npm run dev` can talk to Express locally
	//   - index.html + src/main.js + src/App.vue (SFC that
	//     fetch()es /api/hello on mount and renders the JSON
	//     reply)
	//   - server.js — Express that reads $PORT from env and
	//     exposes /api/hello
	//
	// VALIDATION
	//
	// 1 unit test pins the preset shape + scaffold sanity (package.json
	// is valid JSON, has both `vue` + `express` deps, server.js reads
	// $PORT and exposes /api/*, vite.config.js has the /api dev proxy).
	// 1 smoke-tagged end-to-end test scaffolds the preset, runs
	// `npm install` (99 packages, 19s) + `npm run build` (Vite 5.4.2,
	// 9 modules, 924ms, 54 KB bundle), then ACTUALLY boots
	// `node server.js` on a free port and asserts GET /api/hello
	// returns 200 with the scaffold's marker JSON.
	//
	// Run with:
	//   go test -tags=smoke \
	//     -run TestVueExpressPreset_RealNpmBuildAndBoot \
	//     -v ./internal/services/...
	//
	// FILES TOUCHED
	//   - backend/internal/services/app_presets.go
	//     (+vue-express entry, ~120 lines including scaffold)
	//   - backend/internal/services/app_presets_vue_test.go
	//     (+TestVueExpressPreset_ShapeAndScaffold)
	//   - backend/internal/services/app_presets_vue_smoke_test.go
	//     (+TestVueExpressPreset_RealNpmBuildAndBoot)
	//
	// 3.1.54 (2026-05-12) — Vue support in Deploy Software.
	//
	// Two new framework presets registered in app_presets.go:
	//
	//   * vue-vite : Vue 3 + Vite (static SPA, IsStatic=true,
	//                StaticDir=dist) — mirror of react-vite. Same
	//                npm install / npm run build / nginx-serves-dist/
	//                shape. Scaffold: package.json (vue 3.4 + vite
	//                5.4 + @vitejs/plugin-vue 5.1), vite.config.js
	//                loading the Vue plugin, index.html that loads
	//                src/main.js, src/App.vue as a valid SFC with
	//                <template> + <script setup>.
	//
	//   * nuxt     : Nuxt 3 (Vue SSR, AppType=node, DefaultPort=3000)
	//                — mirror of nextjs. Build runs `npm run build`,
	//                start execs `node .output/server/index.mjs`
	//                (Nuxt 3's self-contained Nitro node server).
	//                Reads $PORT from systemd env. Scaffold:
	//                package.json (nuxt 3.13 + vue 3.4 + vue-router
	//                4.4), nuxt.config.ts pinning the node-server
	//                preset, app.vue root component.
	//
	// Frontend dropdown: no change needed — DeploySoftwarePage.tsx
	// fetches presets dynamically from /api/v1/whm/apps/presets, so
	// both new entries auto-appear in the "Framework preset" select.
	//
	// VALIDATION
	//
	// 3 unit tests pin preset shape + scaffold sanity, 2 sub-cases
	// added to TestResolveServiceAppType for the framework→app_type
	// mapping. One real-build smoke test under the `smoke` build tag
	// actually runs `npm install` + `npm run build` against the
	// scaffold in a temp dir and asserts dist/index.html +
	// dist/assets/*.js are produced. Passed locally with Node 24 +
	// npm 11 (Vite 5.4.2, 9 modules transformed, 810ms build).
	//
	// Run the smoke test with:
	//   go test -tags=smoke -run TestVueVitePreset_RealNpmBuild \
	//     -v ./internal/services/...
	//
	// RUNTIME REQUIREMENTS ON THE VPS
	//
	// Same as the existing React + Vite / Next.js presets — Node.js
	// 18+ (the panel's existing Node runtime via /usr/local/n
	// covers this). No new system packages, no extra apt installs.
	// Vite + Vue + Nuxt all come from npm.
	//
	// FILES TOUCHED
	//   - backend/internal/services/app_presets.go (+ ~120 lines)
	//   - backend/internal/services/project_helpers_test.go (+2 cases)
	//   - backend/internal/services/app_presets_vue_test.go (NEW)
	//   - backend/internal/services/app_presets_vue_smoke_test.go (NEW)
	//
	// 3.1.53 (2026-05-12) — diagnostic CLI for post-transfer mailbox
	// login failures. Operator-facing tool for the
	// "I can't log into email/webmail after the transfer" report.
	//
	// NEW: bzpanel diag-mail-login <email> (aliases: diag-mail,
	// mail-diag). Pure read-only. Walks every link in the IMAP-login
	// chain for a specific mailbox and prints a PASS/FAIL checklist:
	//
	//   1. Mongo: mailbox row exists in `mailboxes` collection
	//   2. Mongo: password hash field non-empty + has {SCHEME} prefix
	//   3. Mongo: domain row exists; reports dom.User
	//   4. Computes expected maildir path the way RebuildMailboxMaps does
	//   5. /etc/dovecot/users: line for the email
	//   6. /etc/postfix/virtual_mailbox_maps: line for the email
	//   7. /etc/postfix/virtual_mailbox_domains: domain declared
	//   8. Filesystem: maildir directory exists, owned uid:gid 5000,
	//      cur/new/tmp subdirs present
	//   9. systemctl: dovecot active
	//  10. systemctl: postfix active
	//
	// First FAIL is almost always the root cause — printed in the
	// order dovecot processes them, so a missing Mongo row shadows
	// downstream checks etc. Each FAIL line includes the exact
	// remediation command.
	//
	// USED FOR
	//
	// Operator pastes:
	//     bzpanel diag-mail-login alice@cholun.com
	// after a transfer when their IMAP/webmail client returns "auth
	// failed" / "connection refused" / "user unknown". Within seconds
	// they see WHERE in the dovecot+postfix+mongo+filesystem chain
	// the breakage is. No more "is it Mongo? is it dovecot? is it
	// postfix? is it the maildir?" guessing.
	//
	// CONTEXT
	//
	// Pre-3.1.50 a transfer of N mailboxes silently dropped N-1 of
	// them (mailbox-dedup bug, fixed in 3.1.50). Pre-3.1.51 the
	// surviving mailbox had no old mail because RemoteBackupEmail
	// missed the panel's primary /var/vmail path (fixed in 3.1.51).
	// Operators with v3.1.47 still in production hit BOTH bugs and
	// see "can't log in to my mailbox" because their specific
	// mailbox is one of the N-1 dropped rows. diag-mail-login makes
	// this self-evident: "[FAIL] mongo: mailbox row exists — no row
	// in mailboxes collection — re-run after deploying v3.1.50+".
	//
	// FILES TOUCHED
	//   - backend/cmd/bzpanel/main.go (+1 dispatch case, +1 usage
	//     block, +cmdDiagMailLogin function)
	//
	// 3.1.52 (2026-05-12) — Deploy Software project + service ObjectIDs
	// no longer regenerate during a server transfer. Pre-3.1.52 every
	// transfer minted fresh _ids for projects + project_services,
	// silently breaking:
	//
	//   * GitHub webhooks — URL embeds the project _id
	//     (/api/v1/deploy/webhooks/project/<id>); after migration the
	//     old hex 404'd and `git push` no longer triggered auto-deploy.
	//   * The documented External API at
	//     /api/v1/external/deploy/projects/<id>/services/<svc>/* —
	//     scripted CI deploys + curl-based domain links broke without
	//     warning.
	//   * Operator dashboards / scripts that copy-pasted the per-project
	//     and per-service "id: 6a02f3..." badges shown in the WHM
	//     Deploy Software UI.
	//
	// FIX
	//
	// New helper preserveSourceOIDOrFresh in transfer_panel_records.go:
	// for projects + project_services, try the source's hex _id first;
	// fall back to a fresh ObjectID only on the (astronomically rare)
	// _id collision against an existing destination row, with a loud
	// warn log so the operator knows what happened.
	//
	// chooseDestinationID is the pure decision function (no Mongo) so
	// the policy is regression-tested:
	//   - empty hex          → fresh
	//   - invalid hex        → fresh
	//   - valid hex, free    → preserved
	//   - valid hex, taken   → fresh + warn
	//
	// SCOPE
	//
	// Fixes the user-reported case (Deploy Software). Three other
	// collections still regenerate _id through the generic
	// insertDeduped path: apps (most operator-facing of the three),
	// project_deployments (history records — less critical), and
	// packages (admin catalog — internal). Apps webhook URL uses a
	// separate webhook_id field so app GitHub webhooks survive
	// today, but the app's _id IS exposed in API responses + the WHM
	// Apps page. Follow-up if operators report similar pain there.
	//
	// FILES TOUCHED
	//   - backend/internal/services/transfer_panel_records.go
	//     (preserveSourceOIDOrFresh + chooseDestinationID helpers,
	//     wired into syncProjectsForTransfer + syncProjectServices)
	//   - backend/internal/services/transfer_panel_records_id_preserve_test.go
	//     (5 tests, including a regression case pinned to the
	//     screenshot's actual _id 69f9e50d82545a13b595e29f)
	//
	// 3.1.51 (2026-05-12) — CRITICAL: "Email Accounts & Data" transfer
	// silently dropped EVERY OLD MESSAGE for every panel-managed
	// domain. Fix shipped end-to-end.
	//
	// THE BUG (two halves)
	//
	// Operator question: "also old mail details will be transfer?"
	// Answer pre-3.1.51: no — even with the wizard checkbox ticked,
	// not a single Maildir message moved across.
	//
	// Half 1 — source-side (agent/transfer.go:RemoteBackupEmail).
	// Searched only /home/<owner>/mail/<domain>/ and the legacy
	// /var/mail/vhosts/<domain>/. The panel actually stores Maildirs
	// at /var/vmail/<domain>/<localpart>/ (see EmailService.
	// getMaildirPath at email_service.go:256). Result: when neither
	// of the two checked paths existed, the script took the
	// "no SRC found → emit empty tarball" branch and shipped a
	// zero-message archive across.
	//
	// Half 2 — destination-side (agent/backup.go:RestoreEmail).
	// Hardcoded `tar -xzf ... -C /var/mail/vhosts`. Even on the rare
	// install where the source archive HAD content, the destination
	// extracted it to /var/mail/vhosts/<domain>/ — Dovecot reads
	// from /var/vmail/<domain>/<user>/ on every Betazen install, so
	// the messages landed somewhere nothing on the destination ever
	// reads. Inboxes appeared empty post-transfer.
	//
	// SHIPS THIS VERSION
	//
	// 1. RemoteBackupEmail — search order is now:
	//      /var/vmail/<domain>/         (panel default, most common)
	//      /home/<owner>/mail/<domain>/ (panel + linux-owner case)
	//      /var/mail/vhosts/<domain>/   (legacy cPanel fallback)
	//
	// 2. RestoreEmail — extracts to /var/vmail/, ensures the dir
	//    exists, chowns vmail:vmail, applies u+rwX,g+rX so dovecot
	//    can read the dropped Maildirs. Empty archives (source had
	//    no mail for that domain) are now treated as success.
	//
	// FILES TOUCHED
	//   - backend/internal/agent/transfer.go (RemoteBackupEmail rewrite)
	//   - backend/internal/agent/backup.go   (RestoreEmail rewrite)
	//
	// COMBINED IMPACT WITH v3.1.50
	//
	// v3.1.50 fixed the mailbox-account dedup (Mongo + dovecot/users +
	// postfix maps); v3.1.51 fixes the actual mail-message tarball.
	// Together, "Email Accounts & Data" finally delivers what the
	// wizard label promises: every mailbox row + every old message +
	// IMAP login that works post-transfer with the original password.
	//
	// 3.1.50 (2026-05-12) — CRITICAL fix: bulk-uploaded mailboxes
	// (and ALL mailboxes with multiple-per-domain) silently dropped
	// during server transfer.
	//
	// THE BUG
	//
	// Operator report: "Bulk upload email work properly but one
	// server change, it will not to create and not work — excel
	// upload server change not work."
	//
	// Translation: bulk Excel/CSV upload writes mailboxes correctly
	// to source's Mongo, but after a server transfer only a fraction
	// of those mailboxes appear on the destination — most are
	// silently lost.
	//
	// ROOT CAUSE
	//
	// transfer_panel_records.go:227-230 had the WRONG field name in
	// the natural-key dedup function for the mailboxes sync. The
	// Mailbox model (models/email.go:10) stores the address in field
	// `email` (bson:"email") — but the dedup code queried field
	// `address`:
	//
	//   prepare:    a, _ := doc["address"].(string)             // always nil
	//   naturalKey: bson.M{"address": doc["address"]}            // always {address: null}
	//
	// MongoDB treats `{address: null}` as matching documents where
	// the field is null OR missing entirely. Every previously-
	// inserted mailbox doc has the field MISSING (it uses `email`,
	// not `address`). So:
	//
	//   1. Destination starts empty → query returns ErrNoDocuments
	//      → first mailbox inserted with field `email` (no address)
	//   2. Second mailbox attempted → query `{address: null}` now
	//      matches the previously-inserted doc (because it has no
	//      `address` field) → FindOne returns success → dedup says
	//      "already exists" → SECOND MAILBOX SKIPPED, no error log
	//   3. Third, fourth, ... → all skipped same way
	//
	// Result: every transfer dropped all-but-one mailbox per
	// destination Mongo. Bulk-uploaded sets (where the operator may
	// have 50+ mailboxes per domain) lost 49 silently. Hand-created
	// sets with multiple mailboxes per server hit the same shape
	// but the operator usually noticed the loss — bulk upload made
	// it most visible because operators trust the count to match.
	//
	// AGGRAVATING SECONDARY BUG
	//
	// resource_service.go:908 had the same field-name mismatch on a
	// different surface — projecting `["address", ...]` for the
	// tenant-resource API. Result: the WHM tenant overview returned
	// mailbox docs without the email field, so the UI showed empty
	// "Address" cells under each tenant. Same pattern at line 910
	// for forwarders projecting `destination` (singular) when the
	// model uses `destinations` (plural).
	//
	// SHIPS THIS VERSION
	//
	// 1. transfer_panel_records.go:224-241 — dedup queries the
	//    correct field `email`. After fix, every mailbox in the
	//    source's Mongo correctly transfers to destination, and
	//    re-running the transfer is now idempotent (the second run
	//    finds the previously-inserted rows by their actual key
	//    and skips them properly instead of skipping everything
	//    after the first).
	//
	// 2. resource_service.go:907-910 — projection includes the
	//    canonical model field names (`email` for mailboxes,
	//    `destinations` + `keep_copy` for forwarders). Tenant
	//    resource API now returns full mailbox + forwarder data.
	//
	// VALIDATION
	//
	// scripts/_smoke_bulk_transfer_local.py — runs ON the
	// destination VPS after a transfer. Snapshots Mongo mailbox
	// count, samples a few addresses from source's bulk upload
	// set, confirms ALL of them landed on destination (not just
	// one). Pre-3.1.50 reports "1 of N landed"; post-3.1.50
	// reports "N of N landed".
	//
	// NO MIGRATION NEEDED — fix activates on next transfer; existing
	// destination Mongo state is untouched. Operators with already-
	// dropped mailboxes can re-run the transfer (now idempotent and
	// correct) to bring the missing ones across.
	//
	// 3.1.49 (2026-05-12) — close the post-transfer IP-rewrite gap.
	//
	// THE BUG
	//
	// "After transfer, DNS and zone IP update on old server where ip1
	// change to ip2" — operator's report. Post-transfer, the
	// destination panel's own A records / SPF tokens / domains.server_ip
	// rows / dns_zones.server_ip rows were sometimes still pointing
	// at the SOURCE IP. External resolvers hit the wrong box for half
	// their queries; mail bounced SPF, HTTP went to the old VPS, and
	// the operator had to manually run "Reassign IP" through the
	// WHM UI to clean up.
	//
	// AUDIT
	//
	// Two transfer paths in the codebase:
	//
	//   1. Full-wizard path (transfer_service.go) — CALLS
	//      ConfigService.ReassignServerIP at line 3489 ✓
	//   2. Panel-records-only path (transfer_panel_records.go) —
	//      DID NOT call ReassignServerIP ✗
	//
	// The panel-records-only path is the one operators use for
	// re-running a transfer after a partial failure or for syncing
	// just the Mongo state without redoing rsync. Without the
	// destination-side IP sweep, every record imported into the
	// destination's pdns from the source's pdns kept the source's
	// A-record values + SPF ip4: tokens.
	//
	// repointSourceDNSToDestination at panel_records.go:416 already
	// rewrites the SOURCE side (source's pdns → destination IP) but
	// nothing rewrote the DESTINATION side (destination's pdns +
	// Mongo + .env + nginx vhost) until the operator manually
	// triggered Reassign IP through the UI.
	//
	// SHIPS THIS VERSION
	//
	// 1. transfer_panel_records.go — calls
	//    s.configSvc.ReassignServerIP(ctx, host, s.serverIP) right
	//    after RunAllRehydrates and right before the summary log.
	//    Mirror of the full-wizard wiring at transfer_service.go:3489.
	//    ConfigService is already wired into TransferService at
	//    main.go:185 (transferService.SetConfigService) so no boot-
	//    order change needed. Per-area counts (a_records, spf, etc.)
	//    surface in the panel-records summary log so the operator
	//    sees what was rewritten without diffing the system after.
	//
	// 2. NEW bzpanel reassign-ip CLI subcommand. Aliases:
	//    ip-reassign, rewrite-ip. Usage:
	//        bzpanel reassign-ip [<old-ip>] <new-ip>
	//    Auto-detects old IP from `hostname -I` if omitted. Same
	//    code path the WHM /api/v1/whm/config/reassign-ip endpoint
	//    + the post-transfer auto-sweep both call. Last-mile fix
	//    for operators who notice stale IP records on the
	//    destination box outside of a transfer (manual zone
	//    imports, third-party DNS dumps, etc.).
	//
	// FILES TOUCHED
	//   - backend/internal/services/transfer_panel_records.go
	//     (+50 lines around line 456: destination-side IP sweep
	//     after RunAllRehydrates)
	//   - backend/cmd/bzpanel/main.go
	//     (+1 dispatch case, +1 usage block, +cmdReassignIP function)
	//   - backend/pkg/version/version.go (this entry)
	//
	// END-TO-END IP REWRITE NOW LOOKS LIKE
	//
	//   panel-records sync ends
	//     ├─ RunAllRehydrates (mailboxes, forwarders, ssh, dns,
	//     │   mysql, ftp, wp) — destination filesystem in sync
	//     ├─ repointSourceDNSToDestination — SOURCE pdns A+SPF
	//     │   rewritten to DESTINATION IP (closes split-brain
	//     │   when both panels' NSs are in the live delegation)
	//     └─ ConfigService.ReassignServerIP — DESTINATION pdns
	//         A+SPF + Mongo domains.server_ip + dns_zones.server_ip
	//         + /opt/serverpanel/.env + nginx vhost rewritten;
	//         NS+SOA re-stamped with canonical dns1-dns4.
	//
	// Both directions of the IP-rewrite gap closed in one place,
	// auto-runs at end of every transfer (no operator action
	// required), idempotent, and exposed as both an HTTP endpoint
	// and a CLI subcommand for ad-hoc use.
	//
	// 3.1.48 (2026-05-10) — five MORE post-transfer rehydrate fixes
	// (SSH keys, DNS, MySQL access, FTP accounts, WordPress
	// wp-config) + a unified RunAllRehydrates orchestrator. Same
	// shape as the v3.1.37 (forwarders) and v3.1.47 (mailboxes)
	// fixes: Mongo rows synced cleanly to the destination on
	// transfer, but the matching destination-side filesystem /
	// service state was NEVER rebuilt — leaving operators with
	// rows visible in the panel UI but the underlying feature
	// completely dead.
	//
	// AUDIT (panel-records-only path of transfer_panel_records.go)
	//
	// Eight collections sync to destination Mongo; only TWO had
	// rehydrate before this version (mailboxes from 3.1.47,
	// forwarders from 3.1.37). The other five were silently broken
	// for every operator who re-ran the transfer in panel-records-
	// only mode (or whose first transfer's full file-rehydrate
	// step partially failed).
	//
	// SHIPS THIS VERSION
	//
	// 1. NEW transfer_rehydrate.go — five Rebuild*FromMongo methods
	//    on the relevant services + a standalone RebuildFTPAccounts
	//    function (FTP rebuild is db-only, no service deps):
	//
	//      * SSHKeyService.RebuildAuthorizedKeysFromMongo
	//        Walks ssh_keys, groups by user, atomically rewrites
	//        /home/<user>/.ssh/authorized_keys (or /root/.ssh/
	//        authorized_keys for root) with the right permissions
	//        + ownership.
	//        Pre-3.1.48 symptom: developers / team SSH "permission
	//        denied (publickey)" post-transfer despite their key
	//        appearing in the panel's Users → SSH Keys page.
	//
	//      * DNSService.RebuildPowerDNSFromMongo
	//        Walks dns_zones + dns_records, calls `pdnsutil
	//        list-zone` to probe for missing zones, `pdnsutil
	//        create-zone` for any missing, then `pdnsutil
	//        replace-rrset` per (zone, name, type) group with TTL
	//        + multi-value. Honours MX priority + SRV
	//        priority/weight/port. Final `rectify-all-zones` +
	//        `systemctl reload pdns`.
	//        Pre-3.1.48 symptom: NXDOMAIN on every transferred
	//        zone — mail SPF auth fails 50% of the time, HTTPS
	//        cert validation breaks, nameserver delegation broken.
	//
	//      * DatabaseService.RebuildMySQLAccessFromMongo
	//        Walks databases + db_users + db_access_hosts. CREATE
	//        DATABASE IF NOT EXISTS + CREATE USER IF NOT EXISTS +
	//        ALTER USER (refresh password) + GRANT ALL per
	//        (user, host) tuple. mysqlEscape() escapes single
	//        quotes + backslashes for safe SQL string literal use.
	//        Final FLUSH PRIVILEGES.
	//        Pre-3.1.48 symptom: app connections fail
	//        "Access denied for user '<name>'@'<host>'" — the
	//        database row + user row exist in panel UI but the
	//        actual MySQL/MariaDB has neither.
	//
	//      * RebuildFTPAccountsFromMongo (standalone — db only)
	//        Walks ftp_accounts, runs `pure-pw userdel` (silently)
	//        then `pure-pw useradd` with stdin-piped password
	//        confirmation (UID/GID 5000, the panel convention).
	//        Final `pure-pw mkdb` to compile the .pdb Pure-FTPd
	//        actually reads.
	//        Pre-3.1.48 symptom: FTP login "authentication
	//        failed" silently for every transferred account.
	//
	//      * WordPressService.RewriteWordPressConfigsFromMongo
	//        Walks wordpress_installs, for each one rewrites the
	//        wp-config.php DB_NAME / DB_USER / DB_PASSWORD /
	//        DB_HOST=localhost via four sed -i invocations
	//        (single OR double-quoted patterns, matches both
	//        php styles). Skips installs whose wp-config.php
	//        doesn't exist on disk (file-transfer step would
	//        have created it).
	//        Pre-3.1.48 symptom: every transferred WordPress site
	//        loaded "Error establishing a database connection"
	//        because wp-config.php still pointed at the source's
	//        DB_HOST (often a different LAN IP).
	//
	// 2. UNIFIED ORCHESTRATOR — TransferService.RunAllRehydrates
	//    calls every Rebuild method on its matching wired service
	//    in sequence, returns AllRehydratesResult with per-area
	//    counts + a Skipped[] list of areas whose service isn't
	//    wired. Each call is best-effort; one failed area logs
	//    its error + continues to the next so the operator gets
	//    the full per-area breakdown in one round-trip.
	//
	// 3. WIRED INTO transfer_panel_records.go — at the end of the
	//    panel-records sync (after every Mongo collection has
	//    landed), calls RunAllRehydrates and adds the per-area
	//    healed counts to the transfer-job stats so the operator
	//    sees `rehy_ssh_keys_healed:12, rehy_dns_zones_healed:8,
	//    rehy_mysql_healed:5, …` alongside vhosts_healed and
	//    apps_restarted in the recovery summary.
	//
	// 4. NEW POST /api/v1/whm/transfer/rehydrate-all (gated on
	//    server.manage). Manual-recovery endpoint for an operator
	//    who notices "feature dead post-transfer" and wants to
	//    re-run the rehydrate without re-running the wizard.
	//    Returns the same AllRehydratesResult shape the transfer
	//    job logs.
	//
	// 5. NEW `bzpanel heal-after-transfer` CLI subcommand
	//    (aliases `rehydrate-after-transfer`,
	//    `post-transfer-heal`). Constructs a TransferService with
	//    the 5 db-only services wired + calls RunAllRehydrates.
	//    Prints the per-area breakdown + a "next steps" hint.
	//    SSH-only recovery surface for when the panel itself
	//    isn't reachable.
	//
	// HOW TO RECOVER 187.127.157.108 (the destination box from
	// the in-flight transfer-test session) without re-running the
	// wizard:
	//
	//   ssh root@187.127.157.108
	//   cd /opt/serverpanel && sudo bzpanel deploy   # pull v3.1.48
	//   sudo bzpanel heal-after-transfer             # ONE shot for ALL areas
	//
	// 3.1.47 (2026-05-10) — fix: server transfer left mailbox
	// Postfix/Dovecot maps EMPTY on the destination (mirror of the
	// v3.1.37 forwarder rehydrate fix, applied to mailboxes).
	//
	// User report: "Bulk upload email work properly but one server
	// change, it will not to create and not work — excel upload
	// server change not work". I.e. mailboxes bulk-uploaded on the
	// SOURCE work fine, but after running the server-transfer
	// wizard to a NEW server (set up here as
	// 187.127.156.87 → 187.127.157.108), the transferred mailboxes
	// appear in the destination panel UI but inbound mail bounces
	// "user unknown in virtual_mailbox_maps" + IMAP login fails for
	// every transferred address.
	//
	// AUDIT
	//
	// transfer_panel_records.go syncs the email_mailboxes Mongo
	// collection from source → destination, but pre-3.1.47 there
	// was NO equivalent of the v3.1.37 forwarder
	// `RebuildVirtualAliasMaps()` for mailboxes. The destination's
	// /etc/dovecot/users + /etc/postfix/virtual_mailbox_maps + …
	// /virtual_mailbox_domains were NEVER rebuilt from the freshly-
	// imported Mongo rows. The wizard's per-domain file-rehydrate
	// step in transfer_service.go DID write those files when the
	// full file-transfer step ran, but the panel-records-only
	// re-run path silently skipped it.
	//
	// FIX (mirror of v3.1.37 forwarder pattern)
	//
	// 1. NEW EmailService.RebuildMailboxMaps(ctx) — walks every
	//    Mongo mailbox row, atomically rewrites:
	//      * /etc/dovecot/users (one line per mailbox; uses the
	//        transferred password hash so IMAP auth works
	//        immediately)
	//      * /etc/postfix/virtual_mailbox_maps (one `email
	//        domain/localpart/` line per mailbox)
	//      * /etc/postfix/virtual_mailbox_domains (one `<domain>
	//        OK` line per unique domain, sorted for diff-friendly
	//        churn-free output)
	//    Then runs `postmap` on both Postfix files + reloads
	//    Postfix + Dovecot ONCE. Atomic file replace via .tmp + mv
	//    so a crash mid-run doesn't leave a half-written file
	//    visible to either daemon. Idempotent — running twice
	//    produces byte-identical output. Returns the mailbox count.
	//
	// 2. WIRED INTO transfer_panel_records.go right after the
	//    email_mailboxes syncByDomain pass — same shape as the
	//    forwarder rehydrate that follows it. Soft-skip + warn
	//    when EmailService isn't wired (slim test harness).
	//    Operator can recover via `bzpanel heal-mailboxes` or POST
	//    /api/v1/whm/email/mailboxes/rehydrate post-hoc.
	//
	// 3. NEW POST /api/v1/whm/email/mailboxes/rehydrate handler +
	//    route (gated on vendor_owner role since it touches
	//    Dovecot + Postfix config). Same code path the transfer
	//    recovery calls; surfaced as a WHM admin endpoint so an
	//    operator who notices "transferred mailboxes don't
	//    deliver" can reconcile in one click without SSH.
	//
	// 4. NEW `bzpanel heal-mailboxes` (alias `repair-mailboxes`,
	//    `rehydrate-mailboxes`) CLI subcommand for SSH-only
	//    recovery when the panel itself isn't reachable. Calls
	//    EmailService.RebuildMailboxMaps directly via
	//    database.Connect — no HTTP round-trip needed. Distinct
	//    from existing `heal-mail` which only DEDUPES the existing
	//    files (doesn't rebuild from Mongo).
	//
	// 5. NEW scripts/_smoke_transfer_mailboxes_local.py — stdlib-
	//    only diagnostic the operator pastes after `ssh root@
	//    <destination>`. Snapshots the Mongo mailbox count, samples
	//    10 addresses, checks BEFORE/AFTER rehydrate hit-rates in
	//    /etc/dovecot/users + virtual_mailbox_maps, calls the
	//    rehydrate endpoint, re-checks. Surfaces the gap explicitly
	//    so the operator sees how many mailboxes were broken
	//    pre-rehydrate.
	//
	// HOW TO RECOVER AN ALREADY-TRANSFERRED BOX (no need to re-run
	// the wizard):
	//
	//   ssh root@187.127.157.108
	//   cd /opt/serverpanel && sudo bzpanel deploy   # pull v3.1.47
	//   sudo bzpanel heal-mailboxes                  # one-shot rebuild
	//   sudo python3 scripts/_smoke_transfer_mailboxes_local.py  # verify
	//
	// 3.1.46 (2026-05-10) — REAL fix for the bulk-upload "file is
	// required" error: strip the axios `Content-Type:
	// application/json` default when the body is FormData.
	//
	// User report (screenshot): tried Bulk Upload Forwarders from
	// the panel UI itself with a real CSV picked + clicked Upload —
	// got the new error toast from v3.1.45 ("file is required —
	// POST as multipart/form-data..."). The toast was correctly
	// pointing at the symptom, but the UI was supposed to be SAFE
	// from that bug after the v3.1.41 fix dropped per-call
	// `headers: { "Content-Type": "multipart/form-data" }`. So the
	// v3.1.41 fix was incomplete.
	//
	// ROOT CAUSE
	//
	// Every axios instance in the panel sets a global default of
	// `Content-Type: application/json`:
	//   * frontend/packages/api-client/src/client.ts (shared)
	//   * frontend/apps/whm/src/lib/api.ts (per-app)
	//   * frontend/apps/cpanel/src/lib/api.ts (per-app)
	//
	// That default is correct for every JSON-bodied call (avoids
	// per-call header boilerplate). BUT it ALSO wins for FormData
	// bodies — and a multipart body with `Content-Type:
	// application/json` makes Fiber's parser refuse the request
	// with "file is required" because there's no boundary marker
	// to find each form field. The v3.1.41 fix dropped the per-
	// call header but the instance default still overrode the
	// browser's auto-set, so the bug stayed for every site.
	//
	// FIX (one-liner per axios instance)
	//
	// Each request interceptor now detects `config.data instanceof
	// FormData` and deletes the Content-Type header from the
	// request config before the request goes out. axios + the
	// browser then auto-set the correct
	// `multipart/form-data; boundary=…` header together with the
	// random boundary marker. JSON-bodied requests are unchanged
	// (FormData check is false; default still applies).
	//
	// Three sites:
	//   1. frontend/packages/api-client/src/client.ts — shared
	//      client used by branding / version / WordPress / etc.
	//   2. frontend/apps/whm/src/lib/api.ts — WHM SPA's own
	//      per-page api wrapper (mailbox bulk, forwarder bulk,
	//      domains bulk, file manager, backups restore upload).
	//   3. frontend/apps/cpanel/src/lib/api.ts — same on cpanel.
	//
	// One interceptor = every FormData upload in the entire panel
	// gets the right Content-Type. No per-page changes needed
	// (every existing `api.post(url, fd)` call just works after
	// the deploy).
	//
	// 3.1.45 (2026-05-10) — better "file is required" error message
	// on the bulk-upload endpoints + new local smoke test for the
	// v3.1.44 keep_copy fix.
	//
	// User report: hit the bulk-forwarder upload endpoint via Postman
	// with a JSON body `{ "file": {} }` and got the existing flat
	// "file is required (multipart field 'file')" message — clear
	// enough to identify the missing field but not what they did
	// wrong. Most operators making this mistake send JSON instead of
	// multipart, OR forget to switch the Postman field type from Text
	// to File, OR set Content-Type: multipart/form-data without the
	// boundary (the same bug the v3.1.41 frontend fix addresses for
	// the panel UI). The new error string names all three failure
	// modes + the curl + Postman + axios fix patterns inline so the
	// next operator sees the answer in the response body.
	//
	// Plus: scripts/_smoke_bulk_forwarders_local.py — stdlib-only
	// reproducer the operator pastes after `ssh root@<vps>`. Builds
	// the EXACT CSV from the user's report (4 rows, all
	// keep_copy=TRUE, multi-destination), POSTs as multipart, then
	// per-row asserts:
	//   * Mongo email_forwarders carries the row with keep_copy:true
	//   * /etc/postfix/virtual_alias_maps line has the SOURCE
	//     appended after the destinations (the v3.1.44 keep_copy
	//     fix — pre-3.1.44 this didn't happen and forwarded mail
	//     vanished from the source mailbox)
	//   * postmap .db is fresh (mtime < 60s)
	// Self-cleans before exit.
	//
	// 3.1.44 (2026-05-10) — fix: forwarder `keep_copy` ("Keep a copy
	// in this account") was a no-op everywhere. The flag was stored
	// in Mongo + shown as a UI checkbox + carried through the bulk
	// CSV/XLSX template + propagated by transfer-recovery — but
	// `applyForwarderToPostfix` and `RebuildVirtualAliasMaps` BOTH
	// ignored it. Every line written to /etc/postfix/virtual_alias_maps
	// was always `source → joined destinations`, so toggling "Keep
	// a copy" in the panel had ZERO effect on actual mail routing
	// and operators who turned it on still saw forwarded mail vanish
	// from the source mailbox.
	//
	// User report: "Add bulk email forward, add keep original, original
	// not to save... find bugs and solve all issue".
	//
	// FIX
	//
	// New shared helper composeForwarderDestinations(source, dests,
	// keepCopy) returns the canonical destination list to write into
	// virtual_alias_maps. When keepCopy=true it appends the source
	// address to the destinations so Postfix delivers a copy back to
	// the source mailbox in addition to forwarding (cPanel "Keep a
	// copy in this account" semantics). Output is lower-cased,
	// trimmed, de-duped — so:
	//   * keepCopy=true with source already in destinations doesn't
	//     produce `bob@x.com, sales@x.com, sales@x.com`
	//   * mixed casing in operator input collapses to a canonical
	//     line (`Sales@…` + `sales@…` → one entry)
	//   * blank entries from a trailing comma in a CSV cell get
	//     dropped silently
	//
	// applyForwarderToPostfix now takes keepCopy bool and uses the
	// helper. Three callers updated to pass it through:
	//   * EmailService.CreateForwarder — passes fwd.KeepCopy from
	//     the request body. Single-row Add Forwarder modal now
	//     actually honours the checkbox.
	//   * Bulk-row executor (createOrUpdateForwarderRow) — passes
	//     `keep` from the parsed CSV column. Bulk uploads with
	//     `keep_copy=true` rows now honour the value per row.
	//   * RebuildVirtualAliasMaps — passes each row's fwd.KeepCopy
	//     when re-emitting the file from Mongo. Used by
	//     transfer-recovery + the WHM "Rehydrate forwarder maps"
	//     button + bzpanel heal-forwarders. Pre-3.1.44 these all
	//     stripped the keep-copy behaviour silently.
	//
	// New unit test file email_forwarder_compose_test.go pins 9
	// cases covering keep on/off, source-already-in-dests dedupe,
	// case + whitespace normalisation, blank-entry drop, and the
	// edge cases (empty source, empty dest list).
	//
	// No frontend / route changes — the field already flows through
	// the request body + form + bulk template; only the Postfix
	// write path was broken.
	//
	// 3.1.43 (2026-05-10) — new WHM "Mail Issues & Resolution" page
	// (in-panel mirror of scripts/_diag_mail_stack.py + 1-click
	// auto-heal for the safe scenarios + step-by-step playbook for
	// the rest).
	//
	// User asked: surface the diag + how-to-resolve table inside the
	// panel so an operator who notices "Roundcube can't reach
	// localhost:143" doesn't have to SSH in. Lands as a self-help
	// page at /whm/mail-issues with three layers:
	//
	//   1. STRUCTURED DIAGNOSTIC (backend service + handler + 2
	//      routes). New MailDiagnosticService.Diagnose returns a
	//      DiagnosticReport with one Check per row. Each Check
	//      carries:
	//        - id (stable, e.g. svc.dovecot, port.143)
	//        - group (Packages / Services / Ports / Configuration
	//          / Tooling)
	//        - status (pass / warn / fail)
	//        - problem_type (service_down, missing_package,
	//          port_not_bound, misconfiguration, data_integrity,
	//          missing_tool — UI-only category metadata)
	//        - symptom (human-readable: "Roundcube webmail shows
	//          'Connection to storage server failed — Could not
	//          connect to localhost:143: Connection refused'.
	//          IMAP/POP3 clients can't log in.")
	//        - detail (raw stderr / journal tail / postconf output)
	//        - resolution (ordered playbook steps, e.g. "Click
	//          Auto-fix to run X. If start fails, journal tail
	//          shows why. Common causes: cert missing → run
	//          bzpanel mail-ssl-sweep; config parse error → check
	//          /etc/dovecot/conf.d/10-ssl.conf; port in use → ss
	//          -ltnp 'sport = :143' shows the offender.")
	//        - fix_command (shown verbatim)
	//        - auto_fixable (when true the UI shows a per-row Fix
	//          button + the row is included in "Auto-fix all safe
	//          issues")
	//      Eleven checks ship: 4 packages, 3 services, 4 ports, 3
	//      configuration / tooling. Each populates symptom +
	//      resolution when it fails so the page reads like a
	//      curated knowledge base, not a dump of error strings.
	//
	//   2. SAFE 1-CLICK HEAL (POST /diagnostics/mail-stack/fix).
	//      Body: { ids: [...] }. Runs the per-check FixCommand for
	//      every id in the body — bounded to apt install,
	//      systemctl start/restart, postmap, postconf -e. Never
	//      `rm -rf`, never sed-on-a-config-file. Returns one
	//      FixResult per id with success bool + output so the UI
	//      shows green/red + the journal output inline. Auto-Fix-
	//      All scoops up every status≠pass + auto_fixable=true row
	//      in one batch.
	//
	//   3. WHM PAGE (apps/whm/src/pages/MailIssuesPage.tsx +
	//      route /mail-issues + sidebar entry under Server).
	//      Layout: header summary tiles (PASS / WARN / FAIL counts),
	//      "Auto-fix N safe issues" button, per-group cards (one
	//      Card per Group string with collapsible per-row details),
	//      and a static "Common Symptoms → Resolution" knowledge-
	//      base section at the bottom that maps support-ticket-
	//      style symptoms ("emails not sending", "outbound mail
	//      lands in spam") to the diagnostic check that catches
	//      them + the manual playbook to follow when 1-click fix
	//      can't reach it.
	//
	// Routes (whm_routes.go, gated on server.manage):
	//   GET  /api/v1/whm/diagnostics/mail-stack
	//   POST /api/v1/whm/diagnostics/mail-stack/fix
	//
	// Distinct from but complementary to scripts/_diag_mail_stack.py
	// (the SSH-pasted variant of the same checks) — the script is
	// the right tool when the panel itself won't start; the in-page
	// version is the right tool when the panel works but the mail
	// stack is misbehaving.
	//
	// 3.1.42 (2026-05-10) — DeleteMailbox hardening + bulk-delete
	// loop batching.
	//
	// User asked whether bulk mailbox delete could be causing or
	// compounding the current problems. Audit found four real bugs
	// in DeleteMailbox that compound during a bulk-delete loop:
	//
	//   1. NO PATH-SAFETY GUARD ON `rm -rf` — a malformed Mongo row
	//      whose `email` field was blank or missing the @-part made
	//      getMaildirPath return paths like `/var/vmail/` (just the
	//      prefix) or `/home/<user>/mail//` and `rm -rf` would
	//      happily nuke the entire tenant mail tree. New
	//      isSafeMaildirPath guard accepts EXACTLY two path shapes
	//      (`/var/vmail/<domain>/<localpart>` 5 components OR
	//      `/home/<user>/mail/<domain>/<localpart>` 6 components),
	//      rejects empty / `..` / blank-segment / trailing-slash /
	//      wrong-prefix / wrong-depth. New 17-case unit test
	//      (TestIsSafeMaildirPath) pins every failure mode so a
	//      future refactor can't silently widen the surface.
	//
	//   2. SED REGEX-META ESCAPE ONLY HANDLED `.` — a mailbox like
	//      `sales+leads@example.com` made sed interpret `+` as a
	//      quantifier and either match nothing (silent leak — entry
	//      stays in /etc/dovecot/users + virtual_mailbox_maps) or
	//      match the wrong line. Now uses postfixSedEscape (already
	//      handles `+ * ? ( ) | [ ] { } ^ $ /`).
	//
	//   3. SWALLOWED RunCommand ERRORS — every sed/postmap/rm/
	//      systemctl call ignored its return. A botched delete left
	//      Mongo clean but file state stale; the operator saw "OK"
	//      in the panel + still-routed mail in production. Now each
	//      step's failure is logged WARN with the email + step + err
	//      so journalctl shows the partial-failure trail. Also: the
	//      Mongo row delete is the LAST step + its error IS returned
	//      (was previously also swallowed via `_, err = …` followed
	//      by webhook fan-out + `return err` — the var assignment
	//      worked but the code path obscured intent).
	//
	//   4. PER-ROW POSTMAP + POSTFIX RELOAD IN A BULK LOOP —
	//      ConfirmBulkMailboxDelete called DeleteMailbox(id) in a
	//      serial loop. Each call ran `postmap` + `systemctl reload
	//      postfix`. A 50-mailbox bulk delete fired 50 reloads
	//      back-to-back; on a busy box Postfix occasionally failed
	//      to reload (kernel rate-limit) and the operator saw
	//      "deleted ok" in the panel + still-routed mail in
	//      production for the half-second window before the next
	//      reload won. Worst case the kernel killed the reload
	//      altogether and Postfix sat with a stale map until
	//      something else triggered a reload (fresh deploy, manual
	//      `systemctl restart`).
	//
	// Fix layout:
	//   * NEW isSafeMaildirPath(path) with TestIsSafeMaildirPath
	//     covering 17 attack/edge cases.
	//   * NEW DeleteMailboxBatched(id, skipReload) — same delete
	//     steps, skips per-row postmap + reload when called from
	//     a bulk loop.
	//   * NEW PostfixApplyMailboxDeleteFlush(ctx) — the one-shot
	//     postmap + reload the bulk loop calls AFTER all rows.
	//   * deleteMailbox shared impl carries every hardening above
	//     (path guard, regex escape, structured per-step logging,
	//     malformed-email refusal).
	//   * ConfirmBulkMailboxDelete now uses DeleteMailboxBatched
	//     inside the loop + flushes once at the end. A 50-mailbox
	//     bulk delete now does ONE reload, not 50.
	//
	// No frontend / route changes — the public DeleteMailbox
	// signature is unchanged so single-row delete handlers keep
	// working without edits.
	//
	// Related to but distinct from the user-reported "Connection to
	// localhost:143 refused" Roundcube error (which is the Dovecot
	// daemon being DOWN — not a delete-loop side-effect, but the
	// hardening here means a future bulk-delete typo can't take
	// the mail tree down WITH it).
	//
	// 3.1.41 (2026-05-10) — fix bulk mailbox / forwarder / domain /
	// file / backup uploads: drop the explicit
	// `Content-Type: multipart/form-data` header (no boundary) that
	// was silently breaking the multipart body on some axios versions.
	// Plus structured per-row logging in the bulk-mailbox service +
	// new diagnostic smoke test.
	//
	// User report (screenshot): "Bulk email create not to work — email
	// not to create". Reproduced via `scripts/_smoke_bulk_mailboxes.py`
	// (paramiko + admin OTP + minted JWT + multipart upload + Mongo /
	// dovecot / postfix verification — see file header for the full
	// coverage matrix).
	//
	// Root cause: every UI site that posted a FormData body via axios
	// passed `headers: { "Content-Type": "multipart/form-data" }` —
	// but a multipart body REQUIRES a `boundary=…` token in the
	// Content-Type header so the server's parser can find each form
	// field's start. axios + the browser auto-set the header WITH the
	// random boundary IFF you DON'T set the header yourself; passing
	// the bare type overrides their auto-set and the request lands
	// with no boundary, the server's `c.FormFile("file")` returns
	// "file is required (multipart field 'file')", and the row count
	// in the response is 0.
	//
	// On Chrome's modern XHR + recent axios this sometimes worked
	// because XHR re-fixes the Content-Type for FormData bodies even
	// when set by the caller, but the behaviour is environment-
	// dependent (older Safari, mobile WebView, the just-bumped
	// axios pulled in by vite-plugin-pwa's deps). Result: works on
	// the dev box, intermittent or zero-success on production.
	//
	// FIX (frontend, 7 sites)
	//   * apps/whm/src/pages/EmailPage.tsx — mailbox bulk upload +
	//     forwarder bulk upload.
	//   * apps/cpanel/src/pages/EmailPage.tsx — same two.
	//   * apps/whm/src/pages/DomainsPage.tsx — bulk domain upload
	//     (drops it on the BulkUploadDomainsModal `submit` callback).
	//   * apps/cpanel/src/pages/DomainsPage.tsx — same.
	//   * apps/whm/src/pages/FilesPage.tsx — file manager upload
	//     (10 GB cap, large multipart body where the boundary
	//     mismatch is the most catastrophic).
	//   * apps/cpanel/src/pages/FilesPage.tsx — same.
	//   * apps/whm/src/pages/BackupsPage.tsx — restore-from-upload.
	//   Same pattern in every place: drop `headers: { "Content-Type":
	//   "multipart/form-data" }` from the axios opts so axios + the
	//   browser auto-set the boundary together.
	//
	// FIX (backend logging)
	//   * email_bulk_service.go executeBulkMailboxRows now logs a
	//     per-row WARN with row + email + domain + err on every
	//     CreateMailbox failure, plus an INFO summary at the end with
	//     total / ok / failed / generated_passwords / domains_created.
	//     Pre-3.1.41 the only signal was the row's `error` string
	//     in the JSON response, which the UI sometimes hid behind a
	//     toast. Now `journalctl -u serverpanel -f` while uploading
	//     surfaces every row that hit doveadm-not-on-path /
	//     /etc/dovecot/users-not-writable / postmap-missing / etc.
	//
	// SMOKE TEST (scripts/_smoke_bulk_mailboxes.py)
	//   Paramiko-based reproducer that runs against a live VPS:
	//     1. Pre-flight: doveadm + postmap on PATH; /etc/dovecot/
	//        users + virtual_mailbox_maps writable; doveadm pw
	//        round-trip works.
	//     2. Seeds a test domain.
	//     3. Mints an admin JWT via OTP.
	//     4. Builds the EXACT CSV the WHM Bulk Upload modal would
	//        post (alice + bob).
	//     5. POSTs via curl `-F` (multipart with boundary, exactly
	//        like the browser's XHR after the v3.1.41 fix).
	//     6. Asserts response.successes == 2 + Mongo rows present
	//        + /etc/dovecot/users carries both lines + postfix
	//        virtual_mailbox_maps carries both + postmap .db is
	//        fresh + `doveadm auth test` succeeds against the
	//        auto-generated password.
	//   When all checks pass, the backend bulk path is healthy and
	//   any remaining UI breakage is the FormData / Content-Type
	//   issue this version's frontend fix addresses.
	//
	// 3.1.40 (2026-05-10) — bulk WHOIS / RDAP refresh on the Domains
	// page + bulk Force-HTTPS on the SSL page.
	//
	// User asked for two operator-facing bulk actions:
	//   1. "Forcefully check + upgrade registration details for all
	//      domains" — one click that re-runs WHOIS / RDAP for every
	//      domain in the panel and overwrites the panel's stored
	//      registrar / registration-date / expiry-date / nameserver
	//      fields with the live registry response. Fixes the "I
	//      added 50 domains six months ago and the expiry column is
	//      out of date" problem in one click instead of clicking the
	//      per-row "Edit registration" 50 times.
	//   2. "Forcefull HTTPS active for all domains" — one click that
	//      flips the force_ssl (HTTPS-only redirect) flag on every
	//      domain that has a live cert. Saves the operator from
	//      clicking the per-row toggle 92 times after a Let's
	//      Encrypt sweep.
	//
	// Both ride one new file (services/domain_bulk_refresh.go) that
	// shares the same target resolver + bounded worker pool because
	// the per-row work is so similar.
	//
	// SHARED MACHINERY (services/domain_bulk_refresh.go)
	//   * resolveBulkTargets(ctx, ids, all) — returns the Domain
	//     rows the caller can see, applying the standard CallerScope
	//     tenant filter when present. Refuses > 1000 rows in a
	//     single call so a typo in `all=true` can't lock the panel
	//     for half an hour.
	//   * Bounded parallelism: 5 workers (semaphore + sync.WaitGroup,
	//     each goroutine writes to its own pre-allocated index — no
	//     per-row mutex). Cap stops a 100-domain refresh from
	//     fanning out 100 simultaneous outbound RDAP connections
	//     and tripping rate limits.
	//   * Per-row 25-second timeout (context.WithTimeout) so one
	//     stuck TLD doesn't hold up the rest.
	//
	// 1. BULK WHOIS / RDAP REFRESH
	//    * Service: DomainService.BulkRefreshRegistration(ctx, ids,
	//      all). Calls existing WhoisLookup per domain, persists
	//      result via Mongo $set on registrar/registered_on/
	//      expires_on/nameservers + a new whois_synced_at timestamp.
	//      Blank fields are PRESERVED — we don't second-guess the
	//      registry by overwriting a present value with an empty.
	//    * Handler: DomainHandler.BulkRefreshRegistration. Body
	//      `{ ids?, all? }`.
	//    * Routes:
	//        - POST /api/v1/whm/domains/whois-refresh-bulk
	//          (gate: domain.manage)
	//        - POST /api/v1/cpanel/domains/whois-refresh-bulk
	//          (vendor scope inside the service)
	//    * UI: new "Recheck WHOIS" button in WHM DomainsPage header
	//      (between "Bulk Upload" and "Add Domain"). Confirms first
	//      because RDAP is slow (1–3 s × N). Result modal renders a
	//      per-row table with new registrar / expiry / NS-count /
	//      status. Domain list re-fetches automatically so the
	//      Expires column reflects the fresh values.
	//
	// 2. BULK FORCE-HTTPS
	//    * Service: DomainService.BulkForceSSL(ctx, ids, all,
	//      enable, ssl). Iterates the same target list, calls
	//      SSLService.ForceSSL per domain. Domains without a live
	//      cert (ssl_active=false) are SKIPPED with reason
	//      "no SSL cert — issue / reissue first" so an operator
	//      doesn't accidentally 502 an HTTP-only site by enabling
	//      HTTPS-only redirect on it.
	//    * Handler: SSLHandler.BulkForceSSL. Body
	//      `{ ids?, all?, enable }`. SSLHandler now carries an
	//      optional DomainService dep wired post-construction in
	//      main.go via SetDomainService — the bulk endpoint refuses
	//      with a 500 if it isn't wired (so an under-construction
	//      main.go can't ship a half-wired bulk action).
	//    * Routes:
	//        - POST /api/v1/whm/ssl/force-ssl-bulk
	//          (gate: ssl.manage via the parent group)
	//        - POST /api/v1/cpanel/ssl/force-ssl-bulk
	//          (vendor scope inside the service)
	//      Both registered BEFORE /:domain so Fiber doesn't parse
	//      "force-ssl-bulk" as a {domain} param.
	//    * UI: new "Force HTTPS for All" button on the WHM SSL page
	//      header (between "Upload Custom" and "Issue / Reissue").
	//      Confirms first; runs against `all=true`. Result modal
	//      renders per-row outcomes and counts skipped vs failed
	//      separately so the operator sees which domains need a cert
	//      issued before the next sweep.
	//
	// Tenant-scope flows through CallerScope on both flows — vendor
	// callers only see (and only mutate) their own domains. No OTP
	// gate on either: the matching single-row endpoints don't have
	// one (it's the same operator clicking 1 row vs 50, just less
	// repetitive), and neither flow is destructive — re-running the
	// same target set twice is idempotent.
	//
	// Pre-existing fix bundled in: WHM `App.tsx` imported
	// `@/pages/SslPage` but the file is `SSLPage.tsx`. Windows is
	// case-insensitive so the dev box never tripped, but `tsc`'s
	// case-sensitive parser caught it the moment we touched
	// SSLPage.tsx — fixed the import to match the on-disk casing
	// before the build.
	//
	// 3.1.39 (2026-05-10) — fix WHM "Login as vendor" impersonation
	// + new "Return to admin" banner in the User Panel.
	//
	// User report (screenshot): clicking the blue arrow icon on the
	// WHM Vendors page (the "Login as vendor" affordance) appeared
	// to do nothing — or worse, dropped the admin into a confusing
	// in-between state where the persisted admin Zustand store still
	// showed them as `vendor_owner` but the API rejected every call
	// because the `access_token` in localStorage now belonged to the
	// vendor. Audit pinned two coupled defects:
	//
	//   1. The handler wrote ONLY `localStorage.access_token` and
	//      hard-navigated to /whm. But each SPA persists its own
	//      auth state via Zustand-persist (WHM under `whm-auth`,
	//      User Panel under `cpanel-auth`) and on hydration calls
	//      `setAuthToken(state.accessToken)` — OVERWRITING whatever
	//      was in localStorage.access_token with the persisted
	//      admin value. The impersonation token died on the next
	//      page load.
	//
	//   2. Even if (1) had worked, the WHM SPA's LoginPage rejects
	//      every non-`vendor_owner` role and bounces to
	//      /user-panel/login — but at that bounce point the User
	//      Panel SPA boots cleanly with a STALE cpanel-auth (or
	//      none), so the impersonation token is silently dropped
	//      and the admin sees the User Panel login screen.
	//
	// Fix (frontend-only):
	//
	//   * `handleImpersonate` in apps/whm/src/pages/VendorsPage.tsx
	//     now writes the User Panel SPA's persisted Zustand store
	//     directly (key `cpanel-auth`, exact persist shape with
	//     state.{user, accessToken, refreshToken, isAuthenticated}
	//     + version: 0) and ALSO writes `localStorage.access_token`
	//     for the api-client. Hard-navs to /user-panel/dashboard.
	//     The cpanel SPA boots cleanly as the vendor — no LoginPage
	//     bounce, no token loss.
	//
	//   * Stash for "Return to admin" expanded: in addition to
	//     `admin_restore_token` + `admin_restore_refresh` (already
	//     there), the handler now stashes the entire WHM persisted
	//     Zustand state under `admin_restore_whm_auth` and the
	//     admin's display name under `admin_restore_name`. Without
	//     the WHM-store stash, restoring would set the access token
	//     but leave the WHM SPA thinking nobody is logged in (its
	//     own store is the source of truth for `user` +
	//     isAuthenticated).
	//
	//   * New `<ImpersonationBanner />` component mounted at the
	//     top of cpanel/DashboardLayout. Reads
	//     `admin_restore_name` from localStorage on mount; renders
	//     an amber strip "Impersonating — every action is
	//     audit-logged as <admin>" with a "Return to admin" button.
	//     Click restores all four stash keys (whm-auth, access_token,
	//     refresh_token, admin_restore_*), clears the cpanel-auth +
	//     admin_restore_* stash, and hard-navs to /whm/vendors so
	//     the admin lands exactly where they pressed the original
	//     "Log in as vendor" button. Banner is hidden when no stash
	//     is present — costs nothing in the normal vendor login flow.
	//
	// Backend untouched. The 15-minute impersonation token + the
	// `impersonated_by` JWT claim + the audit-log integration all
	// work as designed in v3.1.38; the bug was entirely frontend
	// state-handoff between the two SPA bundles.
	//
	// 3.1.38 (2026-05-10) — bulk email forwarder UI lands on both
	// surfaces (Email page → Forwarders tab).
	//
	// v3.1.37 shipped the backend (template + upload + export + OTP
	// delete + Postfix transfer rehydrate). v3.1.38 wires the UI:
	//
	//   * Per-row checkbox column on the Forwarders table (with a
	//     filter-aware "select all visible" header checkbox). Same
	//     selectedForwarderIDs Set survives pagination — operator
	//     can pick row 3 on page 1 + row 7 on page 2 + bulk-delete
	//     both, exact mirror of the mailbox bulk pattern.
	//   * Four new bulk-action buttons in the Forwarders header:
	//       - Bulk Upload   (opens CSV/XLSX file-picker modal +
	//         template download links + per-row result table on
	//         success).
	//       - Export CSV / Export XLSX (JWT-aware blob download via
	//         the same `saveBlob` helper the mailbox export uses;
	//         downloads SELECTED rows when any are checked, else
	//         every visible row).
	//       - Delete N (only renders when ≥1 forwarder is selected)
	//         — opens the OTP-gated bulk-delete modal.
	//   * Bulk delete modal — three-step flow (request → confirm
	//     with 6-digit code → result table) identical in shape to
	//     the mailbox bulk-delete modal so the operator's mental
	//     model carries over. Up to 5 wrong codes per request;
	//     shows the source list under a `<details>` so a careful
	//     operator can sanity-check what's about to be deleted
	//     before confirming.
	//   * Bulk upload modal — file picker + CSV/XLSX template
	//     download + result table that distinguishes "created" vs
	//     "updated" (the upload is idempotent; same source
	//     overwrites destinations, surfaced as `updated` per row).
	//
	// Surface differences (whm vs cpanel):
	//   - Same component shape on both, just different button
	//     variants (the cpanel page already uses `<Button
	//     variant="secondary">` etc.; the WHM page uses raw
	//     className overrides).
	//   - cpanel template download omits the `user` column in the
	//     instructions copy because the backend force-overrides to
	//     the authenticated caller (see v3.1.37 backend logic);
	//     WHM keeps the column docs since admins pick the owner.
	//
	// 3.1.37 (2026-05-07) — bulk email forwarders + Postfix-aware
	// transfer rehydrate.
	//
	// User asked for the bulk forwarder surface (template, upload,
	// export, delete-OTP) AND verification that server-transfer
	// carries forwarders cleanly. Audit found the bulk surface
	// missing entirely and a real transfer gap: forwarder Mongo rows
	// were synced but `/etc/postfix/virtual_alias_maps` (the file
	// Postfix actually reads) wasn't touched, so a destination
	// inherited 50 forwarder rows that silently dead-lettered every
	// inbound mail to them until the operator manually re-typed each
	// one. Customers reported "I'm not getting forwarded mail" days
	// after the cutover.
	//
	// SHIPS THIS VERSION
	//
	// 1. Bulk forwarder surface (matches mailbox bulk shape):
	//    * GET  /email/forwarders/bulk-upload/template?format=csv|xlsx
	//      WHM variant: source, destinations, keep_copy, user
	//      cPanel variant: source, destinations, keep_copy
	//      (the `user` column is dropped because vendor-side rows
	//      are auto-attached to the caller's tenant via CallerScope).
	//    * POST /email/forwarders/bulk-upload — multipart `file`,
	//      returns BulkForwarderUploadResponse with per-row outcome
	//      table. `destinations` accepts comma OR semicolon
	//      separation (Outlook copy-paste compatibility). Idempotent
	//      on duplicate `source` — same source = OVERWRITE the
	//      destinations + keep_copy fields (cPanel "edit" semantics)
	//      so re-uploading the same file is a no-op rather than a
	//      unique-index violation.
	//    * GET  /email/forwarders/export?format=csv|xlsx&ids=&all=
	//      No OTP gate — destinations are visible in the same panel
	//      page already, the bulk download is a convenience not an
	//      escalation surface. The mailbox export gates because it
	//      can include AES-decrypted PASSWORDS; forwarders have no
	//      analogous secret column.
	//    * POST /email/forwarders/bulk-delete/request-otp
	//    * POST /email/forwarders/bulk-delete/confirm
	//      Two-step OTP flow identical to mailbox bulk-delete. Uses
	//      a separate ColBulkForwarderOTP collection so a future
	//      retention sweep can target each surface independently
	//      and so the row shape carries forwarder-specific fields
	//      (forwarder_ids, sources) without overloading the mailbox
	//      row. WHM gates with RequireRole("vendor_owner") for
	//      defence-in-depth; cPanel relies on CallerScope tenant
	//      filtering at the service layer (matches the mailbox
	//      bulk-delete pattern).
	//    * POST /email/forwarders/rehydrate (WHM owner-only) —
	//      one-shot heal: rewrites virtual_alias_maps from every
	//      Mongo forwarder row + postmap + reload. Same code path
	//      transfer recovery calls (see #2).
	//
	// 2. Transfer rehydrate gap fix.
	//    `transfer_panel_records.go` already synced
	//    ColForwarders rows but never rebuilt
	//    `/etc/postfix/virtual_alias_maps` — destination Postfix
	//    inherited zero forwarder routing. Now after the syncByDomain
	//    pass on forwarders, we call `EmailService.
	//    RebuildVirtualAliasMaps(ctx)` which rewrites the file from
	//    scratch using EVERY forwarder row in the destination's
	//    Mongo, runs `postmap`, and reloads Postfix once. Idempotent
	//    — running it twice produces the same file. Logged to the
	//    transfer job alongside vhosts_healed and apps_restarted so
	//    the operator sees "rebuilt N forwarder map entries" in the
	//    recovery summary. Soft-skip + warn when EmailService isn't
	//    wired (slim test harness path); the operator can reconcile
	//    via `POST /api/v1/whm/email/forwarders/rehydrate` post-hoc.
	//
	// 3. CreateForwarder + DeleteForwarder hardening (silent fixes).
	//    * CreateForwarder now lowercases + trims source +
	//      destinations + domain at the create boundary so every
	//      downstream Mongo lookup (the bulk delete OTP resolver,
	//      the export filter, this version's idempotent re-upload
	//      detector) keys off a canonical form. Pre-3.1.37 a typed
	//      `Alice@example.com` source would refuse to match any
	//      lowercase query — same class of bug v3.1.29 fixed for
	//      mailboxes.
	//    * Postfix write is now idempotent: sed-removes any prior
	//      line for the same source key, then appends the fresh
	//      one. Pre-3.1.37 every CreateForwarder call appended
	//      blindly so re-creates accumulated duplicate rows in
	//      virtual_alias_maps; postmap silently picked the LAST
	//      one but the file grew unbounded over time.
	//    * Bulk uploads run postmap + Postfix reload ONCE at the
	//      end, not per-row, via a new
	//      `PostfixApplyForwardersFlush` helper — a 100-forwarder
	//      upload no longer reloads Postfix 100 times.
	//    * `postfixSedEscape` escapes `+` and other regex
	//      metacharacters (not just `.`) so a source like
	//      `sales+leads@example.com` doesn't accidentally match
	//      `sales-leads@example.com` during sed-based cleanup.
	//
	// SMOKE TEST
	// `python scripts/_smoke_bulk_forwarders.py` (paramiko + admin
	// OTP + minted JWT) exercises every flow above end-to-end on
	// the live VPS:
	//   1. Template download (CSV + XLSX) — asserts headers + ZIP
	//      signature.
	//   2. Bulk upload of 2 fresh rows — asserts response counts
	//      AND Mongo state AND virtual_alias_maps lines AND
	//      postmap .db file mtime within 30 s.
	//   3. Re-upload same file — asserts idempotency (2 updates,
	//      no Mongo row count change).
	//   4. CSV export — asserts both forwarders appear.
	//   5. Bulk delete OTP flow — wrong code increments attempts,
	//      right code returns successes=2 + Mongo + Postfix clean.
	//   6. Rehydrate endpoint — wrecks virtual_alias_maps with sed,
	//      hits POST /forwarders/rehydrate, asserts the wrecked
	//      lines are back. Same code path transfer recovery uses.
	//
	// 3.1.36 (2026-05-07) — frontend build degrades gracefully when
	// vite-plugin-pwa is missing from a stale node_modules.
	//
	// User report (third deploy attempt): the v3.1.34 bump that added
	// vite-plugin-pwa kept hard-failing the VPS deploy because the
	// operator's hand-typed deploy block runs `npx turbo build`
	// directly without the `npm install` that v3.1.34's lockfile
	// requires. The v3.1.35 patch made `bzpanel deploy` install +
	// build, but the operator's notes still pasted the same legacy
	// command sequence — so the bzpanel-driven path is healed but
	// the manual path still bombs with ERR_MODULE_NOT_FOUND on
	// vite-plugin-pwa.
	//
	// Defence-in-depth fix: vite.config.ts in both apps now does a
	// dynamic `await import("vite-plugin-pwa")` inside an async
	// defineConfig() and wraps it in try/catch. If the plugin is
	// installed, we get the full PWA flow (manifest + sw.js +
	// workbox + offline runtime caching). If it isn't, we log a
	// console warning pointing at the npm-install fix and build the
	// SPA WITHOUT the plugin — the panel still works, just degraded
	// to a non-PWA web app until the operator reconciles
	// node_modules. No more hard-stop deploys from a stale
	// node_modules; the next `bzpanel deploy` (or any `npm install`)
	// re-enables the PWA features automatically.
	//
	// Belt-and-braces: new top-level `npm run build:deploy` script
	// in frontend/package.json that runs `npm install --no-audit
	// --no-fund --prefer-offline && turbo run build` in one shot,
	// so an operator who prefers a hand-typed deploy block has a
	// stable command to copy without remembering the install step:
	//
	//   cd /opt/serverpanel/frontend && sudo npm run build:deploy
	//
	// Both `bzpanel deploy` (v3.1.35) and `npm run build:deploy`
	// (this version) and the graceful-fallback config (this version)
	// fix the same class of bug from three different angles.
	//
	// 3.1.35 (2026-05-07) — bzpanel rebuild now installs + builds the
	// frontend too (no more "Cannot find package" after dep bumps).
	//
	// User report from the v3.1.34 deploy: `npx turbo build` on the
	// VPS exploded with `Cannot find package 'vite-plugin-pwa'`
	// because node_modules/ on the box still pointed at the previous
	// lockfile's closure. The committed package-lock.json had the new
	// dep but `npm install` was never run. cmdRebuild built the Go
	// binaries fine but skipped the frontend entirely — every Go-only
	// patch had been working, every dep-bump patch silently broke.
	//
	// Fix lands in cmdRebuild (cmd/bzpanel/main.go): a frontend pass
	// that runs BEFORE the Go binaries —
	//   1. `npm install --no-audit --no-fund --prefer-offline` to
	//      reconcile node_modules with the lockfile. Cheap when
	//      nothing changed (npm's content-addressed cache +
	//      --prefer-offline skip the registry round-trip on no-op).
	//   2. `npx turbo build` to emit dist/ for both SPAs. Turbo's
	//      pipeline cache makes this a no-op when neither the source
	//      tree nor node_modules/ changed.
	// We run frontend first so an npm/build failure aborts BEFORE
	// we overwrite a working bzpanel binary. ENOENT on /frontend is
	// a soft-skip (slim/Docker installs that ship only the compiled
	// binaries are still valid). Missing `npm` in PATH is a hard
	// error with a pointer at install.sh / a Node symlink.
	//
	// Operators who have ALREADY hit this on the live box can
	// recover with one paste:
	//
	//   cd /opt/serverpanel/frontend && sudo npm install --no-audit \
	//     --no-fund && sudo npx turbo build && \
	//     sudo systemctl restart serverpanel
	//
	// After this patch ships, `bzpanel deploy` is once again the
	// "ship everything" one-shot it claimed to be in v3.0.29.
	//
	// 3.1.34 (2026-05-07) — PWA install + offline guard + online status.
	//
	// User asked for: install-as-app, online/offline indicator, block
	// login + actions when offline, "all modern features". Lands as a
	// coordinated upgrade across both SPAs (whm + cpanel) and the Go
	// static-server.
	//
	// PWA INSTALL
	//   * vite-plugin-pwa wired into both apps with mode generateSW
	//     (Workbox-backed). manifest.webmanifest + sw.js +
	//     workbox-<hash>.js + registerSW.js are emitted to dist/ on
	//     every build. Names + scopes match the served path:
	//       - WHM:        scope=/whm/        start_url=/whm/
	//       - User Panel: scope=/user-panel/ start_url=/user-panel/
	//     so Chrome / Edge accept them as installable. Dual-app means
	//     an installer gets two distinguishable launcher icons.
	//   * registerType: "autoUpdate" — service worker self-updates
	//     without prompting, so a deploy lands on next reload.
	//   * navigateFallback: index.html for SPA routes; denylist on
	//     /api/, /webmail/, /docs/ so authenticated API calls + the
	//     external Roundcube mount + the static docs tree never get
	//     served from the cached SPA shell.
	//   * runtimeCaching for the public no-auth meta endpoints
	//     (/api/v1/version, /api/v1/branding, /api/v1/public-settings)
	//     via StaleWhileRevalidate so the chrome (panel name + logo +
	//     version badge) renders correctly even while the device is
	//     offline. Authenticated /api/* responses are deliberately
	//     NOT cached — stale dashboard data is worse than a clean
	//     offline state.
	//   * pwa-icon.svg shipped per app (different motif so an
	//     installer can tell whm + user panel apart on their
	//     launcher); used for both manifest icons + apple-touch-icon
	//     so iOS Add-to-Home-Screen also gets a real icon.
	//   * theme-color, color-scheme, viewport-fit=cover,
	//     apple-mobile-web-app-* meta tags added to both index.html.
	//
	// OFFLINE GUARD
	//   * New shared @serverpanel/ui module `onlineStatus.ts` exports
	//     useOnlineStatus() (navigator.onLine + online/offline event
	//     listeners), usePingableServer() (stricter variant — also
	//     polls a public endpoint to catch captive-portal cases),
	//     useInstallPrompt() (captures beforeinstallprompt + exposes
	//     a programmatic prompt trigger), and OfflineError class for
	//     typed error checks at axios catch sites.
	//   * New <OfflineOverlay /> component paints a full-screen
	//     z-[60] modal block whenever navigator.onLine flips false.
	//     Sits above the mobile drawer (z-50) and Modal (z-50) so
	//     nothing in the panel can be clicked while offline. Mounted
	//     at the top of every flow that fires HTTP: DashboardLayout
	//     (whm + cpanel) AND LoginPage (whm + cpanel), so even the
	//     unauthenticated login form is gated.
	//   * <OnlineStatusBadge /> renders a red pulsing "Offline" pill
	//     in the TopBar when offline (and nothing when online by
	//     default — pass alwaysVisible to keep a green "Online"
	//     indicator on screen).
	//   * @serverpanel/api-client now short-circuits axios requests
	//     in the request interceptor when navigator.onLine === false,
	//     throwing an error with code: "ERR_OFFLINE" and isOfflineError:
	//     true. No 30 s timeouts, no spinners forever, no generic
	//     "Network Error" toast that's indistinguishable from a real
	//     5xx — the OfflineOverlay fires immediately and existing
	//     callers' .catch handlers can branch on err.isOfflineError
	//     to render a specific message.
	//
	// MODERN FEATURE GRAB-BAG
	//   * <InstallAppButton /> in the TopBar — uses useInstallPrompt
	//     to show a brand-coloured "Install app" chip ONLY when the
	//     browser fires beforeinstallprompt AND the page isn't
	//     already standalone. Tapping triggers the native install
	//     dialog (Chrome / Edge / Android). iOS users see nothing
	//     here (Safari doesn't fire the event); they install via
	//     Share → Add to Home Screen, supported by the apple-touch-
	//     icon meta tag we added.
	//   * Dark color-scheme meta so the address bar matches the
	//     panel's dark theme even before the SPA's Tailwind kicks in.
	//   * viewport-fit=cover so iOS notch / home-indicator areas
	//     paint with the panel's background instead of leaving a
	//     white safe-area band.
	//
	// GO STATIC-SERVER (cmd/server/main.go)
	//   Real bug uncovered while building: the existing SPA mount
	//   (`app.Get("/whm/*", sendWHMIndex)`) caught EVERYTHING under
	//   /whm/ — including the new /whm/sw.js, /whm/manifest.webmanifest,
	//   and /whm/pwa-icon.svg. Browsers refuse to register a service
	//   worker served as text/html, so the PWA would build cleanly
	//   but never install. Fix: explicit handlers for sw.js,
	//   registerSW.js, manifest.webmanifest, pwa-icon.svg, and the
	//   hashed workbox-<hash>.js (via Fiber's `+` glob) registered
	//   BEFORE the catchall on both /whm/* and /user-panel/* mounts.
	//   sw.js + registerSW.js get Cache-Control: no-store +
	//   Service-Worker-Allowed: / so a deploy actually replaces the
	//   running SW instead of waiting 24 h for the HTTP cache to
	//   expire. workbox-<hash>.js gets a year cache (immutable —
	//   filename changes on every build). Belt-and-braces directory-
	//   traversal guard rejects any "/" inside the matched segment.
	//
	// Out of scope (tracked for follow-up): branding-driven dynamic
	// manifest. Right now the manifest is static-built so the
	// installer icon is the bundled pwa-icon.svg, not an operator-
	// uploaded logo. Hooking the runtime branding endpoint into a
	// dynamically-generated manifest needs a small Go endpoint plus
	// a manifest URL rewrite — deferred so this patch ships clean.
	//
	// 3.1.33 (2026-05-07) — Mobile drawer hardening: ESC closes,
	// viewport-resize closes, aria-hidden tracks viewport correctly.
	//
	// Self-audit of v3.1.32 surfaced three real bugs in the mobile
	// drawer that the smoke test wouldn't catch:
	//
	//   1. ESC didn't close the drawer. Modal in the same package
	//      already closes on Escape, so users who'd discovered the
	//      shortcut elsewhere in the panel hit a dead key here. Now
	//      the Sidebar attaches a keydown listener while mobileOpen
	//      is true, mirroring Modal's pattern.
	//
	//   2. Body scroll lock leaked across viewport resize. Sequence:
	//      open drawer on a phone-width window → resize the browser
	//      to desktop. The Sidebar visually docks (md:translate-x-0
	//      wins) but mobileOpen stayed true in React state, so the
	//      `document.body.style.overflow = "hidden"` cleanup never
	//      ran and the docked desktop layout became un-scrollable
	//      until you explicitly closed the drawer (which you can't
	//      see, because it's docked). Fix: matchMedia listener on
	//      `(min-width: 768px)` calls onMobileClose() the instant
	//      the viewport crosses up past md while the drawer is
	//      logically open. The host's setMobileNavOpen(false) flips
	//      the prop on next render, the body-lock cleanup fires,
	//      scroll restored.
	//
	//   3. aria-hidden was attached unconditionally to the off-screen
	//      drawer, which on first reading would have hidden the
	//      DOCKED desktop sidebar from screen readers too (because
	//      the host always passes mobileOpen=false on desktop —
	//      there's no hamburger to flip it). Fix: new isMobile
	//      useState backed by a `(max-width: 767px)` matchMedia
	//      listener. aria-hidden is now `isMobile && !mobileOpen` —
	//      so AT users get the docked nav above md, and hide it on
	//      mobile only when actually off-screen. Also covers the
	//      Tab-key focus-into-off-screen-drawer trap that audits
	//      flag.
	//
	// SSR-safe: the isMobile useState initialiser checks `typeof
	// window` so server-side rendering returns false and the layout
	// converges on client-mount when matchMedia fires sync(). Both
	// matchMedia useEffects use the addEventListener API with the
	// addListener fallback for Safari < 14 (same shim other parts
	// of the panel use).
	//
	// 3.1.32 (2026-05-07) — Mobile-friendly chrome: Sidebar slides
	// in as an off-canvas drawer below md (768 px), TopBar gets a
	// hamburger + flex-wrap, badges + footer collapse gracefully on
	// phones, pagination buttons hit a 36 px touch target.
	//
	// User report: the panel was effectively unusable on a phone —
	// the 256 px Sidebar was always docked left so on a 360 px viewport
	// the main content area shrank to ~100 px wide. Audit pinned the
	// fixed-width docked Sidebar as the dominant defect (every page
	// inherited the broken layout) plus a constellation of smaller
	// issues that compounded the bad first impression.
	//
	// Fix lands entirely in the shared @serverpanel/ui chrome so both
	// SPAs (whm + cpanel) get it for free with no per-page changes:
	//
	//   * Sidebar — new `mobileOpen` + `onMobileClose` props. Below
	//     md the aside is fixed-positioned and translates off-screen
	//     by default (-translate-x-full); the host layout flips
	//     mobileOpen=true on hamburger tap to slide it back in
	//     (translate-x-0 + 200 ms ease-out). A black/60 backdrop
	//     paints over the underlying page; tapping the backdrop OR
	//     a nav row OR the new X button (visible only on mobile)
	//     closes the drawer. Body scroll is locked while the drawer
	//     is open so the page underneath doesn't scroll behind the
	//     overlay. Above md the Sidebar stays statically docked
	//     (md:static md:translate-x-0) — desktop UX is bit-identical
	//     to pre-3.1.32.
	//
	//   * TopBar — new `onMenuClick` prop renders a hamburger button
	//     to the left of the page title, visible only below md. The
	//     header itself drops the fixed h-16 in favour of py-3 +
	//     flex-wrap so badges (server IP, version) can flow onto a
	//     second line on narrow phones instead of clipping. The
	//     server-IP and version badges hide entirely below sm
	//     (640 px) so the title + user chip both fit on a 360 px
	//     viewport without truncation piling up. The user-name
	//     label hides below sm too (icon-only chip remains).
	//
	//   * DashboardLayout (whm + cpanel) — both layouts now host a
	//     `mobileNavOpen` useState. Auto-closes on every route
	//     change (covers deep-link / back-button cases that
	//     wouldn't go through the Sidebar's row-tap close path).
	//     Main content padding scales p-3 → sm:p-6 so phone
	//     viewports get tighter gutters. min-w-0 on the right-hand
	//     flex column so a long-content child can't push the
	//     hamburger off the screen.
	//
	//   * Table pagination — buttons bumped from `px-2 py-1` to
	//     `min-w-9 min-h-9 px-2.5 py-1.5` (36×36 px hit area, just
	//     under the WCAG 2.5.5 AAA target of 44×44 but above the
	//     practical 28-px floor that mobile users miss-tap on).
	//
	//   * cpanel DashboardPage — stat-card grid changed from
	//     `md:grid-cols-2` (768 px breakpoint) to `sm:grid-cols-2`
	//     (640 px) so tablets break to two columns earlier. Quick
	//     Actions grid now stacks to one column on phones
	//     (`grid-cols-1 sm:grid-cols-2`) instead of forcing two
	//     130-px-wide buttons.
	//
	// Out of scope for 3.1.32 (tracked for follow-up): per-page
	// `grid grid-cols-2/3/5` instances inside form modals (Apps,
	// Databases, Deploy Software wizard) — those touch ~15 files
	// and need a focused page-by-page sweep. The Modal itself is
	// already responsive (w-full + mx-4 + max-w-* cap), so phone
	// users at least see the form; the field columns just don't
	// stack yet.
	//
	// 3.1.31 (2026-05-06) — Deploy Software link-domain API: SSL now
	// actually covers the linked alias domain (www + cname + cert SAN
	// list + structured failure signal in the response).
	//
	// User report: connecting a domain to a Deploy Software service
	// via the API succeeded with 200 OK, but `https://<linked-domain>`
	// served the wrong cert and `https://www.<linked-domain>` fell
	// through to the panel's catch-all 404. Audit pinned two coupled
	// defects:
	//
	//   1. www / cname AUTO-ALIAS APPLIED ONLY TO THE PRIMARY.
	//      `buildMergedVhostSpec` (project_helpers.go) added
	//      `www.<primary>` and `cname.<primary>` to spec.Aliases —
	//      the v3.1.11 fix for konsultkaro.com — but the loop ran
	//      ONLY over the primary domain. Every LINKED alias got
	//      stored in alias_domains + landed in nginx server_name as
	//      `<alias>` ALONE, with no www / cname variant. So linking
	//      `shop.example.com` to a service whose primary was
	//      `myapp.com` produced a vhost with server_name
	//      `myapp.com www.myapp.com cname.myapp.com shop.example.com`
	//      — and `https://www.shop.example.com` SNI-routed to the
	//      panel default vhost, returning the wrong cert. The cert
	//      SAN list missed the same names because IssueLetsEncryptMulti
	//      reads spec.Aliases verbatim. Mirror loop fixed: every
	//      alias now gets www.<a> + cname.<a> implicitly, with a
	//      guard against `www.www.X` recursion when the caller
	//      already passed a www-prefixed alias. Same auto-alias
	//      contract the primary has had since v3.1.11 — just
	//      consistently applied.
	//
	//   2. CERTBOT FAILURE WAS STDERR-ONLY. `reconcileVhostFor`
	//      caught a non-zero certbot exit and logged it to stderr,
	//      then returned nil (success). The link/unlink-domain API
	//      passed that nil straight up to the consumer — 200 OK with
	//      an unmodified service object. An integrator whose new
	//      alias's DNS hadn't yet propagated had ZERO signal that
	//      `https://<alias>` would serve the wrong cert. The vhost
	//      was already in HTTPS-with-stale-cert mode (because hadCert
	//      was true on the existing primary cert), so the failure
	//      mode was silent.
	//
	//      Fix: new transient (`bson:"-"`) fields on
	//      models.ProjectService — `SSLWarning` (human-readable
	//      explainer when the alias isn't covered) and
	//      `SSLCoveredDomains` (parsed SAN list from
	//      /etc/letsencrypt/live/<primary>/fullchain.pem). Populated
	//      by new `agent.LetsEncryptCertSANs` (parses openssl x509
	//      output) + new `reconcileVhostForAliasChange` wrapper that
	//      runs the standard reconcile then verifies the live cert
	//      covers `targetDomain` via wildcard-aware SAN matching.
	//      AddAliasWithProject + RemoveAliasWithProject stamp the
	//      result onto the returned service object — so an integrator
	//      reading the API response sees:
	//
	//        {
	//          "id": "...", "alias_domains": ["shop.example.com"],
	//          "ssl_covered_domains": ["myapp.com", "www.myapp.com",
	//                                  "cname.myapp.com"],
	//          "ssl_warning": "alias shop.example.com linked + nginx
	//                          vhost updated, but the Let's Encrypt
	//                          cert for myapp.com does NOT yet cover
	//                          shop.example.com (last certbot run
	//                          failed). Most common cause: DNS for
	//                          shop.example.com is not yet resolving
	//                          to this server's IP. Once DNS is in
	//                          place, hit Reissue on the SSL page."
	//        }
	//
	//      The alias is still persisted + still in the vhost
	//      server_name (so the HTTP-01 challenge works once DNS
	//      lands) — the warning just tells the integrator to wait
	//      for DNS + reissue, instead of leaving them to wonder why
	//      the browser shows a name-mismatch error.
	//
	// Smoke test (scripts/_smoke_alias_link.py) now also asserts that
	// `www.<alias>` + `cname.<alias>` land in the nginx server_name
	// line and that the API response carries the new ssl_warning /
	// ssl_covered_domains fields.
	//
	// 3.1.30 (2026-05-06) — Deploy Software link/unlink-domain API:
	// :id path param now enforced + tenant guard + 404/403 status codes.
	//
	// User asked for a deep audit + smoke test of the alias linking
	// API. The audit pinned three coupled defects that combined to
	// the same symptom — a permissive surface that returned 200 + the
	// service object even when the caller had no business touching it:
	//
	//   1. PATH PARAM IGNORED. The route is
	//      `POST /api/v1/external/deploy/projects/:id/services/:svc/
	//      link-domain` — but the LinkDomain / UnlinkDomain handlers
	//      pulled `:svc` and dropped `:id` on the floor. So a caller
	//      could POST to ANY project ID + ANY svc ID and the handler
	//      would happily mutate the service as long as :svc resolved.
	//      `:id` was effectively documentation. Same defect on the
	//      panel-side AddAlias / RemoveAlias handlers (they take the
	//      same `:id`/`:svc` route shape from whm/cpanel routes).
	//
	//   2. NO CALLERSCOPE GUARD IN THE SERVICE LAYER.
	//      ProjectService.GetService used `bson.M{"_id": oid}` with no
	//      tenant_id filter — a vendor token holding `deploy:link`
	//      could fetch ANY service across tenants. AddAlias /
	//      RemoveAlias both ran straight off that unscoped GetService,
	//      so the same vendor could MUTATE another tenant's vhost
	//      (link a domain they own onto a competitor's service, or
	//      remove an alias from a competitor's service entirely).
	//      ListAllServices already had the tenant_id filter so the
	//      list endpoint was safe — only the per-id mutating endpoints
	//      were exposed. No corresponding flaw on the panel JWT path
	//      because vendors there can't reach `/whm/projects/...` at
	//      all (RBAC blocks the route), but the cpanel route was
	//      reachable by every tenant-scoped role and was therefore
	//      vulnerable too.
	//
	//   3. WRONG / UNHELPFUL STATUS CODES. Every failure landed as
	//      400 BadRequest with a flat error string. An integrator
	//      pointing at the wrong project ID couldn't tell that from
	//      a malformed JSON body or a duplicate-alias rejection,
	//      since all three returned the same shape. Worse, an
	//      integrator hitting the cross-tenant case got a clean 200
	//      because of (2).
	//
	// Fix lands in three layers, each individually sufficient to
	// close the cross-tenant escape but layered for defence-in-depth:
	//
	//   * SERVICE LAYER. New shared guard
	//     `assertCanLinkAliasOnService(ctx, projectIDHex, svcID,
	//     domain, mustOwnDomain)` runs at the top of every alias
	//     mutation. Resolves the service, verifies it lives under
	//     `:id` (when supplied), loads the project, and — when the
	//     caller is tenant-scoped — asserts (a) the project's
	//     tenant_id matches the caller's tenant and (b) the linked
	//     domain belongs to the caller's tenant via
	//     CallerScope.AssertOwnsDomain. New AddAliasWithProject /
	//     RemoveAliasWithProject methods take `:id` explicitly;
	//     legacy AddAlias / RemoveAlias still exist for in-process
	//     callers (transfer replays) and route through the same
	//     guard with `projectIDHex == ""` (skips only the project-id
	//     consistency check; tenant + domain checks still apply).
	//
	//   * SENTINEL ERRORS. Five named values
	//     (ErrServiceNotFound / ErrProjectNotFound /
	//     ErrServiceProjectMismatch / ErrCrossTenantProject /
	//     ErrLinkedDomainNotOwned) — handlers map them to status
	//     codes via `errors.Is`. ErrServiceProjectMismatch is 403
	//     not 404 deliberately so the API doesn't leak that the
	//     service exists under a different ID — same threat-model
	//     reasoning the GitHub web UI uses for repos behind a 404
	//     vs 403.
	//
	//   * HANDLER LAYER. Both programmatic and panel handlers now
	//     pass `:id` to the *WithProject methods, share a tiny
	//     mapAliasErr helper, and translate sentinels to 404 / 403
	//     so an integrator can finally tell the four failure modes
	//     apart from the response code alone — no parsing the error
	//     string.
	//
	// Behaviour change worth flagging: tenant-scoped callers can no
	// longer link a domain that isn't a registered Domain in the
	// panel. Pre-3.1.30 you could pass ANY string and the handler
	// would write it into alias_domains; nginx happily accepted the
	// vhost. Now the AssertOwnsDomain check requires the domain to
	// be in `cs.TenantDomains()` (i.e. registered to a user in your
	// tenant). Vendor_owner / unscoped internal callers bypass this
	// check, matching pre-existing semantics for every other "owns
	// the domain?" gate in the panel.
	//
	// Smoke test (paramiko-based, run on dev box with VPS creds):
	// `python scripts/_smoke_alias_link.py` — exercises the happy
	// path (link → list → unlink) plus the four guarded failure
	// modes (wrong project id, cross-tenant svc, unknown domain,
	// unowned domain) and asserts the new status codes. See header
	// of the script for required env.
	//
	// 3.1.29 (2026-05-06) — Mailbox webmail-link API: case-insensitive
	// lookup + absolute URL + sharper 404 + matching response shape.
	//
	// User report (screenshot toast): "mailbox not found" on the
	// External webmail-link API even when the mailbox visibly existed
	// in the panel. Live trace pinned three independent bugs that
	// stacked to produce the same symptom and confused the diagnosis:
	//
	//   1. CASE SENSITIVITY. CreateMailbox stored req.Email verbatim
	//      (Mongo `email` field carried whatever case the operator
	//      typed). GenerateWebmailToken + GetMailboxByAddress queried
	//      via `bson.M{"email": addr}` — no $regex, no toLower. So a
	//      mailbox row keyed `Admin@konsultkaro.com` would 404 every
	//      `/mailboxes/admin@konsultkaro.com/webmail-link` call (and
	//      vice versa). Address-form mailbox APIs (GET stats, DELETE,
	//      webmail-link) all funnelled through the same broken
	//      lookup, so a single mismatched-case row knocked out three
	//      endpoints. Email RFC says local-part case is "preserved
	//      but ignored" — every other auth path in the panel already
	//      lowercases (login email, transfer self-heal); this lookup
	//      didn't.
	//
	//      Fix lands at both ends of the pipe:
	//        * CreateMailbox now `req.Email = strings.ToLower(strings
	//          .TrimSpace(req.Email))` so every NEW row is canonical.
	//        * findMailboxByEmail (new shared helper) tries an exact
	//          match first (cheap, hits the unique index) and only
	//          falls back to a case-insensitive regex on miss — so
	//          existing pre-3.1.29 mixed-case rows are still findable
	//          without rewriting the collection.
	//        * The webmail SSO heal path (syncDovecotPasswordLine,
	//          /etc/dovecot/users sed, doveadm auth test) keys off
	//          mailbox.Email from the resolved row instead of the
	//          caller-supplied address — guarantees the hash file uses
	//          the SAME case that Roundcube will pass at IMAP login.
	//        * GenerateWebmailToken's "mailbox not found" error now
	//          includes the address that was searched, so the next
	//          time this surfaces in a toast the operator can spot
	//          the typo / case drift at a glance.
	//
	//   2. RELATIVE URL IN API RESPONSE. The OpenAPI 3.1 spec
	//      (docs/api/openapi.yaml lines 659–684) advertises
	//      `{ url, expires_in }` and a URL with format `uri`. The
	//      handler returned `{ token, url }` where `url` was the bare
	//      path `/webmail/sso.php?token=…`. An external integrator
	//      calling the panel through nginx couldn't hand the URL to
	//      a browser without first scraping the panel hostname out
	//      of their own request — the API was strictly less useful
	//      than `printf` over the token. URL is now built from
	//      c.BaseURL() so it carries the request's own scheme + host
	//      + port (works through any proxy that sets the standard
	//      X-Forwarded-* headers, which Fiber's BaseURL respects).
	//
	//   3. MISSING expires_in. The token's TTL (300 s, enforced by
	//      sso.php's ts check) was a magic number with no surface in
	//      the response. Consumers who cached the URL had no programmatic
	//      way to know when to re-mint — they either guessed and got
	//      sporadic 401s, or re-minted on every click and wasted a
	//      Mongo lookup + dovecot sync per impression. Now exposed as
	//      `expires_in: 300`, matching the spec exactly.
	//
	//   4. WRONG STATUS CODE. "mailbox not found" returned 400
	//      Bad Request, indistinguishable from a malformed body in
	//      consumer logs. Now 404 Not Found, matching the resource-
	//      addressing semantic the rest of the External API uses
	//      (GET /domains/{name} 404s on miss, etc.).
	//
	// JWT-driven panel webmail (POST /api/v1/whm/email/webmail-token)
	// gets the same fixes for free — handler also lowercases the
	// inbound email and translates "mailbox not found" → 404 so the
	// in-panel toast reads correctly instead of "Internal error".
	//
	// 3.1.28 (2026-05-06) — File Manager upload cap raised from
	// 500 MB to 10 GB (per file).
	//
	// User asked for 10 GB so operators can drop in full website
	// tarballs / database dumps / video assets via the File Manager
	// without falling back to scp/sftp. The previous 500 MB cap
	// kicked any real-world hosting workload off the panel.
	//
	// Three layers needed to agree, all bumped:
	//
	//   1. Frontend client guard (FilesPage.tsx, both WHM + cpanel) —
	//      MAX_UPLOAD_BYTES = 10*1024*1024*1024. UI label + reject
	//      toast text updated. Saves the operator a slow upload that
	//      would otherwise end in a 413.
	//
	//   2. Backend Fiber BodyLimit (cmd/server/main.go) — bumped to
	//      10 GB. fasthttp streams large multipart bodies to the OS
	//      temp dir, so this doesn't pin 10 GB of RAM per upload —
	//      just disk space at /tmp.
	//
	//   3. nginx client_max_body_size (install.sh, three vhost
	//      blocks: HTTP fallback, HTTP→HTTPS redirect, the SSL
	//      vhost) — bumped to 10G. client_body_timeout +
	//      send_timeout raised from 600s → 3600s so a 10 GB upload
	//      on a 5 MB/s home connection (~33 minutes) doesn't hit
	//      the cutoff mid-stream.
	//
	// Existing-install caveat: install.sh changes only land on
	// fresh installs. Operators on a live box need to bump
	// `/etc/nginx/sites-enabled/serverpanel` from 500M to 10G and
	// reload nginx — otherwise nginx 413s before the request ever
	// reaches the backend's new BodyLimit. One-liner:
	//
	//   sudo sed -i \
	//     -e 's/client_max_body_size 500M;/client_max_body_size 10G;/' \
	//     -e 's/client_body_timeout 600s;/client_body_timeout 3600s;/' \
	//     -e 's/send_timeout 600s;/send_timeout 3600s;/' \
	//     /etc/nginx/sites-enabled/serverpanel \
	//     && sudo nginx -t && sudo nginx -s reload
	//
	// Future work: chunked / resumable uploads (tus.io) would let
	// >10 GB and unreliable-connection scenarios work without
	// raising the cap further. That's a UI rewrite of the upload
	// component, scoped out of this patch.
	//
	// 3.1.27 (2026-05-06) — Deploy Software: hoist `branch` from
	// per-service to the project level.
	//
	// User report (screenshot): every Add Service modal asked the
	// operator to type a branch, but the new shared-clone layout
	// (one .git per project, every service is a subdir) means
	// services CANNOT legitimately track different branches —
	// they share one working tree. Collecting the field per service
	// was redundant in the best case and an inconsistency footgun
	// in the worst (operator types main on service #1, master on
	// service #2 → silent confusion when Pull only fetches one).
	//
	// Branch is now a project-level field:
	//
	//   * Project model gains GitBranch (bson git_branch).
	//   * ProvisionProjectRequest + CreateProjectRequest +
	//     UpdateProjectRequest carry it.
	//   * Wizard's Basics step has a single "Branch" input next to
	//     Repository URL (default "main").
	//   * Add Service modal — Branch input removed (inherits).
	//   * Edit Service modal — Branch shown read-only with a
	//     pointer to Edit Project for changes.
	//   * Edit Project modal — Branch input added next to
	//     Repository URL.
	//
	// Backend behaviour:
	//   * Provision propagates the project-level branch to every
	//     service row so legacy reads of svc.GitBranch stay in
	//     sync; the per-row field becomes a derived mirror.
	//   * AddService inherits from project when the request omits
	//     git_branch.
	//   * Update on the project mirrors the new branch onto every
	//     service in one UpdateMany; next Pull / runDeploy on the
	//     shared clone checks out origin/<new> via inPlaceSync.
	//   * loadProject heals existing projects on first read: when
	//     Project.GitBranch is empty AND services exist, copies
	//     the FIRST service's branch (sorted by _id, deterministic)
	//     onto the project doc and persists. Operator never has to
	//     run a migration.
	//   * AddServiceRequest.GitBranch is no longer
	//     `validate:"required"` — provisioning sites either pass
	//     the propagated value, or the AddService inherit-fallback
	//     fires.
	//
	// Server transfer: GitBranch is a bson field on the Project
	// doc, which the transfer pipeline already exports + imports
	// via RemoteMongoExport(ColProjects). No transfer-side code
	// change needed; the new field travels automatically.
	//
	// 3.1.26 (2026-05-06) — Deploy Software Primary-domain picker is
	// now a searchable dropdown (both WHM + cPanel surfaces).
	//
	// User report with screenshot: the Add Service modal's "select a
	// domain" plain <select> rendered every registered domain in a
	// long scrollable list. On the production VPS the list ran 25+
	// entries deep including look-alike subdomain trees
	// (api.restro.easycrm4u.com, company.restro.easycrm4u.com, …,
	// wl-vrndor.web.restro.easycrm4u.com). Picking the right one
	// without typo'ing required scrolling + scanning, which scaled
	// badly past ~10 domains and was already painful at 25.
	//
	// Switched both PrimaryDomainSelect components (WHM
	// DeploySoftwarePage + cPanel DeploySoftwarePage) to the existing
	// SearchableSelect from @serverpanel/ui — same type-ahead picker
	// the panel already uses for vendor / mailbox dropdowns. Type
	// "wl-vrndor" → list narrows to two; pick.
	//
	// Behaviour preserved:
	//   * Empty list → same "No domains registered yet" guard.
	//   * Stored value not in the live list → still renders with a
	//     "(not registered)" hint so editing an existing service
	//     after the source domain was deleted doesn't silently
	//     wipe the field.
	//   * onChange semantics unchanged — caller still gets the
	//     domain string.
	//
	// Backend untouched. No new tests needed; the SearchableSelect
	// component itself is already covered by the existing UI
	// package's tests.
	//
	// 3.1.25 (2026-05-06) — cPanel mailbox bulk-upload template
	// shrunk to the 4-column minimum operators actually need.
	//
	// User feedback after 3.1.24: vendors uploading the cPanel email
	// bulk template still saw `email | domain | password | …` and
	// felt obligated to type the domain — even though the server
	// already derives it from the email's @part for vendor uploads
	// (since 3.1.17). The unnecessary column was operator-confusing
	// noise: when the typed `domain` cell didn't match the email's
	// @part, the parser silently preferred the email's @part anyway.
	//
	// 3.1.25's cPanel email bulk template is now exactly:
	//
	//   email | password | quota_mb | send_limit_per_hour
	//
	// Server-side derivations:
	//   * domain    ← email.split("@")[1]   (always; the typed
	//                                        `domain` cell, if
	//                                        present in legacy CSVs,
	//                                        is ignored)
	//   * tenant    ← validated via CallerScope.AssertOwnsDomain on
	//                 the derived domain — rows whose email belongs
	//                 to a domain the vendor doesn't own fail with
	//                 a clear error
	//   * user/owner ← auto-resolved from the matching Domain row's
	//                  `user` field (the vendor who owns that
	//                  domain). The mailbox lands under the right
	//                  /home/<vendor>/mail/<domain>/<localpart>
	//                  tree without the operator picking anything.
	//
	// WHM admin template unchanged — admins still pick owner per row
	// via the `user` column; the auto-create-missing-domain hook
	// (3.1.23) still keys off it.
	//
	// XLSX cPanel variant gains an inline "Domain auto-derived"
	// instruction so an Excel-savvy operator sees the rule without
	// reading API docs. The CSV variant has the same 4-column shape;
	// no inline note (CSV doesn't support row styling).
	//
	// Backward compat: legacy CSVs that still include `domain` and/or
	// `user` columns parse cleanly — the parser ignores unrecognised
	// cells and the cPanel handler force-overrides `user` regardless.
	//
	// New tests: TestMailboxTemplateCpanelShape pins the cPanel
	// variant to exactly [email, password, quota_mb,
	// send_limit_per_hour] and asserts neither 'domain' nor 'user'
	// can leak in. TestMailboxTemplateWHMShape pins the full WHM
	// variant.
	//
	// 3.1.24 (2026-05-06) — Bulk-upload templates are now surface-
	// aware: cPanel/User-Panel downloads omit the `user` column.
	//
	// User feedback after 3.1.23: vendors downloading the bulk-upload
	// XLSX template saw a `user` column and assumed they had to fill
	// it in (some left it blank, some typed their own username).
	// The backend already force-overrides the row's `user` field to
	// the authenticated caller on cPanel uploads — including the
	// column in the served template was just operator-confusing
	// noise, and an empty cell could trip up tooling that validates
	// "required" columns positionally.
	//
	// What changed:
	//   * Domain bulk template — BulkUploadCSVTemplate(omitUser bool)
	//     and BulkUploadXLSXTemplate(omitUser bool). When called from
	//     /api/v1/cpanel/domains/bulk-upload/template, the `user`
	//     column is dropped entirely. When called from
	//     /api/v1/whm/... , the WHM operator-picks-owner shape stays.
	//   * Email bulk template — same surface-aware split. Mailbox
	//     template's WHM variant keeps the `user` column for the
	//     auto-create-missing-domain hook (3.1.23); cPanel variant
	//     drops it.
	//   * Surface detection lives in the handler:
	//       omitUser := strings.HasPrefix(c.Path(), "/api/v1/cpanel/")
	//     One-line check, no frontend change required.
	//   * XLSX cPanel variant adds an inline note row clarifying the
	//     auto-assignment policy ("every uploaded domain will be
	//     assigned to your logged-in account"). Excel-savvy operators
	//     get the rationale without reading docs.
	//
	// Backward compat: the parser was already lenient about an
	// absent `user` column (cell() returns "" when the header isn't
	// in the row, and the cPanel handler clobbers user= regardless),
	// so any existing CSVs/XLSXs from older template downloads keep
	// working. Existing tests updated to pass the new bool; new
	// sub-tests pin the cPanel variant's column shape.
	//
	// 3.1.23 (2026-05-06) — Bulk Email: cpanel UI parity + WHM
	// auto-create-domain on missing-domain rows.
	//
	// Two things this lands:
	//
	//   1. Cpanel/User-Panel parity with the WHM Email page's bulk
	//      operations (backend was already there since 3.1.17;
	//      vendor UI was missing). Per-row + select-all-visible
	//      checkboxes (filter-aware), toolbar with Bulk Upload /
	//      Export / Export-w/-Passwords / Delete-N, three modals
	//      (Upload, Delete OTP, Export-w/-Password OTP). Downloads
	//      route through axios responseType=blob so the JWT
	//      attaches — same fix v3.1.18 applied to WHM.
	//
	//   2. Domain availability gate on bulk upload. New
	//      bulkResolveDomain helper runs per row before CreateMailbox:
	//
	//         caller    | domain exists | domain missing
	//         ----------+---------------+-------------------
	//         WHM owner | check ok      | auto-create when row.user
	//         cpanel    | AssertOwns    | reject (out of tenant)
	//
	//      EmailService gains an EmailDomainCreator interface +
	//      SetDomainCreator wiring (interface to avoid the
	//      DomainService<->EmailService circular import). Auto-
	//      create defaults: PHP 8.2; everything else blank so
	//      DomainService.Create's resolveServerIP / nameservers
	//      fallback fires.
	//
	//      Result shape additions: BulkMailboxRowResult.DomainCreated
	//      bool, BulkMailboxUploadResponse.DomainsCreated counter.
	//      Template gains a `user` column (synonyms: user / owner
	//      / vendor / username). Cpanel uploads ignore the column.
	//
	// Tests: TestResolveMailboxHeader extended to cover the new
	// synonyms; new TestMailboxTemplateIncludesUserColumn pins the
	// column position so future refactors can't silently drop it.
	//
	// 3.1.22 (2026-05-06) — WHM Deploy Software "Primary domain"
	// dropdown now scoped to the project's vendor.
	//
	// User reported: "One add new service → Primary domain shows
	// all domain?? Fix it only show all domain for vendor". The
	// WHM admin's Add Service / Edit Service modals were rendering
	// EVERY domain on the box across every tenant — multiple
	// unrelated vendors' rows in one dropdown — making cross-tenant
	// mistakes one click away. (The create-project wizard already
	// filtered by vendor on step 2; only the inside-project
	// add/edit paths were unfiltered.)
	//
	// Why it matters: a project's files live under
	// /home/<project.user>/projects/<slug>/. Picking a domain owned
	// by some OTHER vendor would either fail to bind (LE issuance
	// can't write to /home/<other>/) or — worse — write a vhost that
	// points at the wrong tenant's home directory. Both modes are
	// avoidable by simply not offering the cross-tenant choice in
	// the dropdown.
	//
	// Fix: AddServiceModal + EditServiceModal in
	// apps/whm/src/pages/DeploySoftwarePage now receive
	// `availableDomains.filter((d) => !project.user || d.user === project.user)`
	// — i.e. only domains owned by the current project's vendor.
	// The `!project.user` short-circuit keeps legacy projects that
	// pre-date the user-stamping refactor working with the
	// unfiltered list (defensive default).
	//
	// AddServiceModal also gained a "no domains available for
	// <vendor>" amber banner when the filtered list is empty, so
	// the operator sees WHY the dropdown is empty + where to add
	// a domain (WHM → Domains → Add Domain) instead of staring at
	// a silently empty select.
	//
	// cPanel side: no change. The /api/v1/cpanel/domains endpoint
	// is already tenant-scoped at the service layer (ListOwn calls
	// CallerScope.AssertOwnsDomain), so a vendor's Deploy Software
	// dropdown has only ever shown their own rows.
	//
	// 3.1.21 (2026-05-06) — Webmail "Login failed for X" RCA + guards.
	//
	// Live diagnostic on the production VPS uncovered the actual
	// root cause of the persistent webmail SSO failure: MariaDB had
	// been manually stopped (`Normal shutdown (initiated by:
	// unknown)` in the journal) and never restarted. Roundcube needs
	// the `roundcube.users` table to insert the post-IMAP session
	// record — when MariaDB is unreachable, login() returns false
	// EVEN THOUGH IMAP auth succeeded, and sso.php's bare
	// "Login failed for <email>" page lights up. The Dovecot heal
	// path shipped in 3.1.19/3.1.20 wasn't wrong, just unrelated.
	//
	// Two structural guards added so this can't blindside the
	// operator next time:
	//
	//   1. GenerateWebmailToken pre-flight: probe the MariaDB socket
	//      (/run/mysqld/mysqld.sock) BEFORE issuing a token destined
	//      for sso.php. When the socket is missing, return an
	//      actionable error: "webmail database (MariaDB) is
	//      unavailable — Roundcube cannot create the user session
	//      even though IMAP auth would succeed. Run `systemctl
	//      start mariadb` on the server, then retry." The operator
	//      sees this in the panel toast immediately on click,
	//      skipping 30 minutes of journalctl/Roundcube-log
	//      spelunking.
	//
	//   2. Extended /api/v1/health: legacy `GET /api/v1/health`
	//      keeps its `{status: "ok"}` shape for existing uptime
	//      probes; `GET /api/v1/health?deps=1` adds a per-dependency
	//      breakdown (mariadb / dovecot / postfix / opendkim /
	//      nginx / pdns). Whole-box status flips to "degraded"
	//      when any dep is down, ready for a WHM-dashboard banner.
	//
	// What was NOT the bug, despite chasing it: the Dovecot users
	// file (line was correct, IMAP auth succeeds in journalctl —
	// `imap-login: Login: user=...` was being logged for every
	// failed sso.php click, immediately followed by a clean
	// "Disconnected: Logged out" once Roundcube's PHP died on the
	// MySQL connect failure). v3.1.19 + 3.1.20 hardened that path
	// regardless — drift-resilient now is still better than the
	// brittle awk rewrite.
	//
	// 3.1.20 (2026-05-06) — Webmail SSO heal: harder rewrite + verify.
	//
	// v3.1.19's auto-heal had a silent-fail mode. The in-place awk
	// rewrite (`$1==E{$2=H}`) only matched lines whose first colon-
	// delimited field exactly equalled the email — so an existing
	// /etc/dovecot/users line with stray whitespace, or a row whose
	// per-user line was never written in the first place (mailbox
	// row imported via transfer with no Dovecot file copied), would
	// pass through awk unchanged. The heal logged success but the
	// underlying drift was untouched, so Roundcube's next IMAP
	// login still hit Dovecot's "User not found" / "Password
	// mismatch" path and sso.php showed the same "Login failed for
	// X" wall.
	//
	// User reported the bug for an auto-created `admin@<subdomain>`
	// mailbox — the auto-create path in domain_service.go runs
	// CreateMailbox which writes a per-user line, but the mailbox
	// in the report was old enough that its line shape may have
	// pre-dated the per-user-write convention.
	//
	// 3.1.20 fixes:
	//
	//   1. syncDovecotPasswordLine switches to UNCONDITIONAL
	//      delete-then-append. We sed-delete any matching `^email:`
	//      line, then echo a fresh known-good line — same shape
	//      CreateMailbox uses. Can't drift, can't silently miss.
	//
	//   2. After the rewrite, run `doveadm auth test <email>
	//      <plaintext>` to VERIFY Dovecot accepts the credentials
	//      against the live passdb config. Same code path
	//      Roundcube's $rcmail->login() will exercise next, so a
	//      successful test virtually guarantees the upcoming SSO
	//      login works.
	//
	//   3. If the verify fails, GenerateWebmailToken returns a
	//      specific actionable error to the panel UI ("could not
	//      establish webmail credentials: ...") INSTEAD of issuing
	//      a doomed token. Operator sees a useful toast in the
	//      panel rather than landing on /webmail/sso.php's bare
	//      "Login failed" page with no clue what to do.
	//
	// The verify step also adds a safety net for the "encrypted_pass
	// decrypts to wrong plaintext" case (JWT_SECRET rotated mid-life
	// of the mailbox). The test fails, the user sees "reset the
	// password from the Edit modal" — actionable.
	//
	// 3.1.19 (2026-05-06) — Webmail SSO "Login failed for X" auto-heal.
	//
	// User reported clicking the "Open Webmail" arrow on a freshly-
	// created mailbox and getting "Login failed for <email>" on
	// /webmail/sso.php. Trace: token decoded fine, HMAC verified,
	// timestamp valid — Roundcube's $rcmail->login() reached
	// Dovecot IMAP and Dovecot rejected the credentials.
	//
	// Root cause is drift between the AES-encrypted plaintext
	// stored in Mongo (encrypted_pass) and the SHA512-CRYPT hash
	// stored in /etc/dovecot/users. Drift sources:
	//   * mailbox row imported via server transfer with a stale
	//     /etc/dovecot/users line on the destination
	//   * partial UpdateMailbox failure that updated Mongo but not
	//     the Dovecot file (or vice versa)
	//   * manual edit of /etc/dovecot/users by an admin debugging
	//     a different issue
	//   * mailbox row whose encrypted_pass post-dates the file's
	//     line (pre-3.0.33 row that never wrote the per-user line)
	//
	// Fix: GenerateWebmailToken now treats Mongo's encrypted_pass
	// as the source of truth and AUTO-HEALS /etc/dovecot/users
	// before issuing the SSO token. New helper
	// syncDovecotPasswordLine:
	//   1. Decrypts encrypted_pass under the panel's JWT_SECRET
	//   2. Hashes the plaintext via doveadm pw -s SHA512-CRYPT
	//   3. Rewrites the matching line via awk (preserves every
	//      field after the password — uid, gid, gecos, home,
	//      shell, userdb_mail) so the maildir path stays correct
	//   4. Falls back to APPENDING a fresh line for mailbox rows
	//      whose /etc/dovecot/users entry doesn't exist yet
	//
	// Heal failure is logged but NOT fatal — token still issues so
	// the click flow is unchanged in the worst case. The cost is
	// one doveadm pw + one bash awk per webmail click; both are
	// well under 50ms on the production VPS.
	//
	// Out of scope: this patch doesn't address scenarios where the
	// Mongo encrypted_pass itself decrypts to the WRONG plaintext
	// (e.g. the JWT_SECRET rotated since the mailbox was created).
	// Those still surface a clear error: "JWT_SECRET may have
	// rotated since this mailbox was created. Re-set the password
	// from the Edit modal."
	//
	// 3.1.18 (2026-05-06) — Email Bulk Upload "Download template" and
	// the plain Export button were 401-ing because the WHM EmailPage
	// used window.open() to fetch them. window.open creates a fresh
	// browser navigation that carries no Authorization header — the
	// JWT lives in localStorage, not a cookie, and only axios's
	// interceptor attaches it. Reproduction was visible: hitting
	// /api/v1/whm/email/bulk-upload/template?format=csv directly in
	// the address bar returned `{"code":"UNAUTHORIZED"}`.
	//
	// Fix: route both downloads through axios with responseType=blob,
	// then materialise the response as an object URL and trigger a
	// synthetic <a download> click. Same pattern the WHM Domains
	// page already uses for its export + template downloads. The
	// shared helper saveBlob handles Content-Disposition filename
	// extraction with a fallback so a future backend that forgets
	// the header still produces a sensible filename.
	//
	// Backend untouched — the 401 was purely a frontend missing-
	// header bug. The blob response also unwraps server-side error
	// JSON bodies (delivered as a Blob containing {"error":{"message":…}})
	// so an OTP miss / expired-token rejection surfaces an
	// actionable toast instead of "Export failed".
	//
	// 3.1.17 (2026-05-05) — Email Bulk Operations: export with
	// OTP-gated password reveal, CSV/XLSX bulk upload with auto-
	// generated passwords, OTP-gated bulk delete.
	//
	// Three new flows on the email surface, each mirroring a pattern
	// already proven on the domain bulk surface:
	//
	//   1. Bulk Export — GET /email/export?format=csv|xlsx&ids=…|all=true
	//      returns a flat dump of email, domain, username, quota_mb,
	//      used_mb, send_limit_per_hour, created_at. When the
	//      operator passes ?token=<otp>&code=<6-digit> obtained
	//      from the new POST /email/bulk-export/request-otp flow,
	//      the export ALSO carries an AES-decrypted `password`
	//      column. Password reveal is OTP-gated because every
	//      mailbox's plaintext lands in the file in one shot — a
	//      stolen session cookie shouldn't be enough to exfiltrate.
	//
	//   2. Bulk Upload — POST /email/bulk-upload accepts CSV / XLSX
	//      with one row per mailbox. Required column: email.
	//      Optional: domain (auto-derived from email), password
	//      (BLANK = server-generated 16-char ambiguity-free random,
	//      returned in the response so the operator can hand it
	//      out), quota_mb, send_limit_per_hour. Per-row failures
	//      don't abort the loop. Tenant scope enforced — a
	//      vendor_admin uploading a CSV with a sibling tenant's
	//      mailbox can't reach across.
	//
	//      A template is downloadable at GET
	//      /email/bulk-upload/template?format=csv|xlsx with two
	//      example rows + an instructions sheet (XLSX only)
	//      explaining the blank-password rule.
	//
	//   3. Bulk Delete — POST /email/bulk-delete/request-otp emails
	//      a 6-digit code to the admin's address; POST
	//      /email/bulk-delete/confirm validates token + code and
	//      runs DeleteMailbox in a loop, returning a per-row result
	//      table. Same OTP shape as the domain bulk-delete (10-min
	//      TTL, 5-attempt cap, hard-invalidate on miss-cap, code
	//      hashed at rest). vendor_owner-gated on WHM; tenant-
	//      scoped on cpanel.
	//
	// Server-transfer compatibility: the upload/export column shape
	// is identical across panel installs, so an operator can export
	// from one box and import to another. The `password` column
	// (when included) is the plaintext — the destination panel
	// re-encrypts under its own JWT_SECRET on first save.
	//
	// New collection: bulk_mailbox_otp (separate from
	// bulk_delete_otp so the schema can carry mailbox-shaped fields
	// + a `kind` discriminator distinguishing delete vs export
	// password-reveal).
	//
	// Tests: 7 cases pin the export column order (no-password and
	// with-password variants), header text contract, header synonym
	// resolution (handles "E-Mail" → email, "PWD" → password,
	// "Send Limit" → send_limit_per_hour), generated-password
	// alphabet invariant (no 0/O/I/l/1), OTP-kind discriminator
	// distinctness, brute-force-budget invariant.
	//
	// 3.1.16 (2026-05-05) — Deep audit of zone / mail / SSL / default-
	// mailbox / WHOIS at every domain create entry point. Six bugs
	// fixed; the response shape now carries the post-create status
	// the operator needs.
	//
	// User asked: "bulk upload and domain create time, deeply check
	// zone, mail setup, default mail create — upgrade. also get and
	// store whois on domain add through api/manual/upload — check,
	// upgrade and fix all bugs."
	//
	// Bugs found and fixed:
	//
	// 1. **Bulk-upload duplicated SSL issuance.** Pre-3.1.16
	//    DomainService.Create ran SSL with retry+SANs (www.<d> +
	//    cname.<d>) AND the bulk-upload row loop then ran
	//    s.ssl.IssueLetsEncrypt a second time, single-shot, with
	//    NO additional SANs. The redundant call was wasted on the
	//    happy path and could shrink the cert's SAN list on the
	//    rare reverse-order race. Now the bulk loop trusts
	//    Create's outcome — reads SSLActive off the returned doc
	//    and runs ForceSSL on top.
	//
	// 2. **ForceSSL gating in bulk-upload only fired when the
	//    redundant SSL succeeded.** If Create's SSL succeeded but
	//    the redundant SSL hit a transient failure, force-https
	//    was skipped — leaving https:// flag-off even though the
	//    cert was on disk. Now ForceSSL keys off SSLActive on the
	//    returned domain doc, not the redundant call's outcome.
	//
	// 3. **CreateZone errors were swallowed.** apex `pdnsutil
	//    create-zone` failures left the domain row stamped active
	//    with NO DNS authority on the box; mail setup (chained
	//    inside CreateZone) never ran; LE later failed HTTP-01
	//    silently. Now the error lands in setup_warnings + a
	//    structured zerolog Error so the operator sees it in
	//    journalctl AND the bulk-upload result row.
	//
	// 4. **Mail setup errors were stderr-only.** SetupSubdomainMail
	//    (subdomain branch) and the implicit setupMailServer call
	//    inside CreateZone (apex branch) printed to stderr and
	//    proceeded. Bulk-upload happily reported "domain created"
	//    even when outbound mail would be unsigned + inbound would
	//    bounce. Now each failure path warns into the per-row
	//    setup_warnings list with a "run bzpanel heal-mail" hint.
	//
	// 5. **admin@<domain> auto-mailbox password was discarded.** The
	//    create flow generated a 16-char password, used it to create
	//    the mailbox, then dropped the variable. The mailbox
	//    existed but the operator could NEVER log in — there was
	//    no path to the password short of running `bzpanel
	//    admin-password` to reset it. Now the password is stamped
	//    on the returned Domain's bson:"-" `admin_mailbox_password`
	//    field and surfaced in the bulk-upload row + the single-
	//    create response. UI shows it as a click-to-copy block
	//    with "save it now — the panel won't show it again".
	//
	// 6. **WHOIS fields gathered by preflight were thrown away.**
	//    RunPreflight already fetched registrar / registered_on /
	//    expires_on for every domain, but Create only stamped the
	//    DNS / IP fields onto the row. Operators who left the
	//    registrar fields blank on the Add Domain form (the common
	//    case) ended up with rows that had no expiry tracking and
	//    never showed in the dashboard's "expiring soon" widget.
	//    Now whois data fills any blank registrar / dates field on
	//    every create entry point — single Add Domain modal, the
	//    programmatic API, AND the Bulk Upload flow — because all
	//    three route through this Create. Operator-provided values
	//    still WIN over whois (the form's registrar/dates aren't
	//    overwritten when populated).
	//
	// Wire: new bson:"-" fields on Domain — SetupWarnings []string
	// + AdminMailboxPassword string — surfaced via JSON. The
	// BulkRowResult struct gains parallel fields: SetupWarnings,
	// AdminMailbox, AdminMailboxPassword. The shared
	// BulkUploadDomainsModal renders a 6th "Admin Mailbox" column
	// + a secondary expandable warnings row beneath any row with
	// non-empty setup_warnings.
	//
	// Backwards-compat: the new fields are bson:"-" + json:omitempty,
	// so existing API consumers see no change unless they read the
	// new keys. The single-create response keeps its Domain shape;
	// no caller needs to update unless they want the new visibility.
	//
	// 3.1.15 (2026-05-05) — Bulk Delete domains, WHM-only and gated
	// by an email-OTP confirmation step.
	//
	// User asked: "bulk delete (only for whm login) — after delete
	// click mail verify by otp, after verify delete". Pairs with the
	// v3.1.13 row-selection + export feature so the WHM admin can
	// now: select N rows → click Delete N Selected → request a
	// 6-digit code mailed to their address → enter the code →
	// server runs Delete in a loop and returns a per-row result table.
	//
	// New collection: `bulk_delete_otp` with the on-disk shape
	// {token, user_id, email, domain_ids, domain_names, code_hash,
	//  attempts, used, created_at, expires_at}. Separate from the
	// login OTP collection because the lifecycle is different
	// (carries the target id list, expires after 10 minutes,
	// one-shot per id-set).
	//
	// New endpoints (WHM only, gated by middleware.RequireRole
	// "vendor_owner" so even staff with `domain.manage` can't
	// trigger destructive bulk operations):
	//   POST /api/v1/whm/domains/bulk-delete/request-otp
	//        body: { ids: ["...","..."] }
	//        → mails 6-digit code, returns { token, email,
	//          domain_count, domain_names, expires_at, mailer_enabled }
	//   POST /api/v1/whm/domains/bulk-delete/confirm
	//        body: { token, code }
	//        → verifies code, runs DomainService.Delete in a loop,
	//          returns { total_rows, successes, failures, items[] }
	//          (mirrors BulkUpload's row-result shape)
	//
	// Security:
	//   * 6-digit numeric code (CSPRNG, rejection-sampled to keep
	//     the digit distribution uniform). Stored as sha256 hex.
	//   * 32-byte CSPRNG hex token bound to the (admin, ids) tuple.
	//   * 5-attempt cap per request; 6th wrong code hard-invalidates
	//     the row by setting Used=true.
	//   * 10-minute TTL on the OTP request.
	//   * Code marked Used BEFORE the destructive loop runs, so a
	//     concurrent retry can't double-fire the deletes.
	//   * vendor_owner role required at the route layer; UserID on
	//     the OTP doc cross-checked at confirm so a session swap
	//     can't reuse another admin's token.
	//   * 500-row sanity cap on the request to prevent a click-mistake
	//     from chewing through 10k deletes.
	//
	// Mailer fallback: when SMTP isn't configured the code is
	// printed to stderr (`journalctl -u serverpanel`) so a fresh-
	// install operator can still complete the flow. The
	// /request-otp response carries `mailer_enabled: false` in
	// that case so the modal surfaces the journalctl hint instead
	// of waiting for an email that never arrives.
	//
	// Frontend: new BulkDeleteDomainsModal in apps/whm/src/components
	// (deliberately NOT in @serverpanel/ui — User Panel doesn't
	// expose this surface; cPanel keeps its per-row trash icon as
	// the only delete path). Three-step UX: review → verify → result.
	// "Delete N Selected" button only shows when ≥1 row is checked,
	// in red so it's visually distinct from Bulk Upload / Add Domain.
	//
	// New tests in domain_bulk_delete_test.go:
	//   * generateBulkDeleteCode shape (6 digits) + uniqueness
	//     (10k draws, ≤200 collisions absorbs CI variance without
	//     hiding a biased RNG)
	//   * generateBulkDeleteToken shape (64 hex) + uniqueness (1000
	//     draws, ZERO collisions allowed — 32-byte entropy)
	//   * sha256 hex hash determinism + collision sanity
	//   * OTP email body shape: subject contains code, plaintext
	//     contains code + domain count + "+N more" suffix at the
	//     boundary, HTML body contains the code in monospace block
	//   * HTML escape pass: hostile names from Mongo's user.name
	//     field render escaped (no live <script> in the body)
	//
	// 3.1.14 (2026-05-05) — Hierarchical domain ordering: main domain
	// first, then its subdomains grouped immediately underneath.
	//
	// User asked: "at first, main domain then sub-domain — deeply
	// check and download". The exported CSV/XLSX (v3.1.13) and the
	// on-screen Domains table previously showed creation-time order
	// (mongo's `created_at desc`), so a child created later appeared
	// ABOVE its parent and a multi-tenant operator scrolling through
	// 50+ domains had to mentally re-group rows by zone.
	//
	// New behaviour: every domain list — WHM Domains table, cPanel
	// My Domains table, and the bulk-export CSV/XLSX — is sorted
	// by REVERSE-LABEL key. `app.example.com` becomes `com.example.app`
	// for comparison; a regular string sort over reversed keys
	// naturally clusters by zone with the apex (`com.example`) sorting
	// BEFORE its longer-suffix children (`com.example.app`,
	// `com.example.api`). Multi-level subdomains slot in under the
	// nearest registered parent in the same pass — no special-casing.
	//
	// Example output for a mixed list:
	//   another.com
	//   shop.another.com
	//   example.com
	//   api.example.com
	//   app.example.com
	//   users.example.com
	//   api.abc.users.example.com
	//
	// Implementation: SortDomainsHierarchical(in []models.Domain) and
	// SortExportableDomainsHierarchical(in []ExportableDomain) both use
	// sort.SliceStable so two rows that hash to the same key
	// (shouldn't happen — Mongo's domain index is unique — but
	// defensive) keep their pre-sort order. Mongo's CountDocuments
	// path is unchanged (the count is order-independent); the in-
	// memory re-sort runs on the result slice only.
	//
	// New tests: TestReverseLabelKey covers the comparison-key shape
	// (apex / subdomain / multi-level / case + whitespace tolerance);
	// TestSortDomainsHierarchical_ApexBeforeChildren is the headline
	// regression guard for the user-reported behaviour;
	// TestSortDomainsHierarchical_StableForDuplicates pins stability;
	// TestSortExportableDomainsHierarchical mirrors the contract on
	// the export shape so the two slices can't drift apart;
	// TestDomainLessHierarchical_TLDClustering covers the cross-TLD
	// case (.com rows cluster together, .in rows together).
	//
	// 3.1.13 (2026-05-05) — Domains page row selection + Export to
	// CSV / Excel.
	//
	// User asked: "select domain and export as excel/csv, add select
	// all". Pairs with the v3.1.9 Bulk Upload feature so the Domains
	// page now does both halves of the round-trip — operators can
	// select rows (or check Select All), click Export CSV / Export
	// Excel, edit in their spreadsheet, and re-import via Bulk Upload.
	//
	// New endpoints (mirrored on /whm and /cpanel):
	//   GET /domains/export?format=csv|xlsx&ids=<csv>&all=true
	//
	// `all=true` is a separate flag (not "ids empty means all") so a
	// JS bug that forgets to send the selection list can't accidentally
	// dump every tenant's domains. Empty ids + all=false → empty file.
	// On cPanel, FetchDomainsForExport applies CallerScope.AssertOwnsDomain
	// to every row even when all=true, so a vendor can only export
	// their own domains.
	//
	// Column shape matches the bulk-upload template byte-for-byte
	// (domain, user, php_version, disk_quota_mb, …, registrar,
	// registered_on, expires_on, auto_renew) plus two read-only review
	// columns at the end (ssl_active, status). The bulk-upload parser
	// silently ignores unknown columns, so re-uploading the unedited
	// export is a no-op — round-trip clean.
	//
	// Frontend: Domains table grows a leading checkbox column on both
	// WHM and User Panel surfaces. The header checkbox is a tri-state
	// "Select All Visible" — checked when every filtered row is
	// selected, indeterminate when only some are, unchecked otherwise.
	// New "Export CSV" / "Export Excel" buttons next to "Bulk Upload"
	// adapt their label to show the selection count
	// ("Export 12 (CSV)") so an operator can't mistake an all-export
	// for a selected-export. Selection clears on every fetchDomains
	// (post-add / post-delete / post-bulk-upload) so a stale id never
	// gets sent to the export endpoint.
	//
	// Shared: Column<T>.header in @serverpanel/ui Table widened from
	// `string` to `React.ReactNode` so the Select All checkbox can
	// render in the column heading. All existing string-header callers
	// stay unchanged.
	//
	// 3.1.12 (2026-05-05) — `bzpanel heal-www` one-shot heal for every
	// pre-3.1.11 domain on the box.
	//
	// User reported: "www not work for all other domain — how to
	// work?" after the v3.1.11 template fix landed but existing
	// installs still had the old vhost files + old certs (the v3.1.11
	// fix only affects NEW deploys). Manually running certbot +
	// editing nginx per domain doesn't scale past the second domain.
	//
	// New `bzpanel heal-www` (alias `repair-www`, bsp menu option 13)
	// walks every domain in the panel and:
	//
	//   1. Reads /etc/nginx/sites-available/<d>, scans every
	//      `server_name <d> ...;` line, sed-style adds `www.<d>` and
	//      `cname.<d>` if missing. Preserves indentation, all other
	//      operator-added aliases, and the trailing semicolon. Writes
	//      back only when something changed.
	//   2. If a Let's Encrypt cert exists for the domain, parses its
	//      current SAN list (`openssl x509 -text`). When `www.<d>` or
	//      `cname.<d>` is missing, runs `certbot certonly
	//      --force-renewal --webroot --cert-name <d> -d <d> -d
	//      <existing SANs...> -d www.<d> -d cname.<d>` so the new
	//      cert covers everything the old one did PLUS the missing
	//      names. Wildcard certs are skipped (their *.X SAN already
	//      covers the names).
	//   3. nginx -t once at the end + systemctl reload nginx if the
	//      test passed. nginx -t failure is reported, not catastrophic
	//      — the new vhost files stay in place, only the live reload
	//      is skipped.
	//
	// Idempotent: a re-run on an already-healed box prints
	// "every domain already covers www + cname — nothing to do".
	//
	// Skipped per-domain reasons surfaced in the summary so the
	// operator knows why a row was passed over: suspended (vhost is
	// the placeholder, separate concern), no-vhost-file (domain
	// row but no nginx config — orphan), wildcard-cert (already
	// covered by *.X). Per-domain failures don't abort the loop.
	//
	// One-command upgrade for an entire box stuck on pre-3.1.11
	// vhosts:
	//
	//   bzpanel deploy && bzpanel heal-www
	//
	// 3.1.11 (2026-05-05) — Deploy Software / reverse-proxy / static
	// vhost templates now cover `www.<domain>` + `cname.<domain>`,
	// fixing live-customer breakage where `https://www.<X>` returned
	// the panel's catch-all cert + 404 even though `https://<X>`
	// worked perfectly.
	//
	// User reported: "https://konsultkaro.com works but
	// https://www.konsultkaro.com doesn't — deeply check, how to
	// upgrade?". Public probe confirmed:
	//   * DNS for www CNAMEs to apex which resolves correctly
	//   * apex cert SAN list contains ONLY DNS:konsultkaro.com
	//     (no www, no cname)
	//   * SNI=www.<X> hands back the panel's own cert
	//     (panel.betazeninfotech.com) — meaning nginx had no
	//     server_name match for the www host and fell through to
	//     the catch-all default vhost
	//
	// The PHP-FPM templates (`vhostTemplate` / `vhostSSLTemplate`)
	// have always covered www. The bug lived in three OTHER vhost
	// builders that DIDN'T:
	//
	//   1. `reverseProxyTemplate` / `reverseProxySSLTemplate` (Deploy
	//      Software for Next.js / Node / Go reverse-proxied services)
	//      had `server_name {{.Domain}};` — bare apex only.
	//   2. `CreateStaticVhost` / `CreateStaticVhostWithSSL` (Deploy
	//      Software for static frontends — React, Vite, plain HTML)
	//      had `server_name %s;` — bare apex only.
	//   3. The Deploy Software SSL issuance via
	//      `IssueLetsEncryptMulti(primary, spec.Aliases, email)`
	//      ran with operator-supplied aliases only. www.<primary>
	//      was never automatically included, so the cert's SAN list
	//      was just the primary even when the operator deployed
	//      multiple domains.
	//
	// All three templates now cover `<d> www.<d> cname.<d>` and
	// `buildMergedVhostSpec` injects www + cname into `spec.Aliases`
	// implicitly — so on every fresh Deploy Software run, the cert
	// gets the right SAN set AND the vhost's server_name lines
	// match. Same shape the PHP-FPM template has always had + the
	// v3.1.10 cname alias bolted on.
	//
	// Heal path for existing domains: `SSLService.Reissue` (v3.1.8)
	// already had a "preserve existing SANs on reissue" guarantee.
	// Now it also ENSURES `www.<d>` + `cname.<d>` are present in
	// the additional_domains list, de-duped against operator-added
	// aliases. So a single click on the WHM/cPanel SSL Reissue
	// button heals any older domain to v3.1.11's SAN baseline
	// without the operator having to remember the alias names.
	// (Skipped for wildcards — their *.X SAN already covers it.)
	//
	// Upgrade instructions for `konsultkaro.com` (and any other
	// pre-3.1.11 Deploy Software domain with the same shape):
	//   1. Deploy this version (`bzpanel deploy`)
	//   2. Either: WHM → SSL → Reissue on the affected domain, OR
	//      Deploy Software → Redeploy on the affected app (which
	//      re-runs CreateProjectVhost + IssueLetsEncryptMulti
	//      against the fixed template + auto-aliases path)
	//   3. Verify with
	//      `openssl s_client -connect www.<d>:443 -servername www.<d> </dev/null | openssl x509 -noout -text | grep -A1 'Subject Alternative Name'`
	//      — the SAN list should now show `DNS:<d>, DNS:www.<d>,
	//      DNS:cname.<d>`.
	//
	// 3.1.10 (2026-05-03) — `cname.<domain>` flat alias auto-created
	// at every domain create entry point (apex, subdomain, multi-level
	// subdomain) and across every surface that creates domains
	// (WHM manual, User Panel manual, programmatic API token, Bulk
	// Upload CSV/XLSX).
	//
	// Why: third-party services (Vercel / Netlify / SaaS verifications,
	// "vanity URL" templates, dozens of others) routinely ask the
	// operator to "add a CNAME record at cname.<yourdomain> pointing
	// to <yourdomain>". Pre-3.1.10 every such request was a manual
	// DNS edit by hand on the WHM Records page — every install support
	// ticket that mentioned third-party CNAME verification was triaged
	// the same way. Now it lands at create time so the alias is ready
	// the moment the apex / subdomain comes up.
	//
	// What's added at create time, on every entry point:
	//   * apex `cname` CNAME → <apex>. (DNSService.CreateZone +
	//     agent.CreateDNSZone keep Mongo + pdnsutil in sync)
	//   * subdomain `cname.<subPart>` CNAME → <full>. — multi-level
	//     handled naturally by the existing subPart machinery: for
	//     `api.abc.users.X` (subPart=`api.abc.users`, parent=X), the
	//     record lands as `cname.api.abc.users` in the apex zone
	//     pointing at `api.abc.users.X.`
	//   * `cname.<domain>` added to the nginx vhost server_name list
	//     (HTTP + SSL templates + suspended placeholder) so HTTP-01
	//     challenges and browser visits don't fall through to the
	//     panel's catch-all default vhost
	//   * `cname.<domain>` added to the Let's Encrypt SAN list so
	//     `https://cname.<domain>` returns the right cert (no name
	//     mismatch). Same retry-with-backoff already covers DNS
	//     propagation for the new SAN.
	//
	// Single source of truth: every create path (manual on either
	// surface, API token, bulk upload) routes through
	// DomainService.Create — one patch covers all four.
	//
	// Domain.Delete extended to sweep the new `cname.<sub>` record
	// alongside the v3.0.41 cleanup set (subPart, www.subPart,
	// _dmarc.subPart, mail._domainkey.subPart) so re-creating a
	// subdomain doesn't see a leftover CNAME in the apex zone.
	//
	// `bzpanel heal-dns` extended to backfill `cname.<sub>` on
	// existing subdomain installs — domains created before 3.1.10
	// won't have the record by default; running `bzpanel heal-dns`
	// adds it idempotently. New `cname CNAMEs added` summary line
	// distinguishes the heal counter from the existing www-CNAME
	// counter.
	//
	// Apex domains created before 3.1.10 keep their original record
	// set; operators can add `cname` CNAME manually via WHM → DNS
	// Records, or wait for a future heal-dns extension to apex
	// zones. Behaviour for newly-created apexes is the desired
	// default.
	//
	// 3.1.9 (2026-05-03) — Bulk Upload Domains. New "Bulk Upload"
	// button next to "Add Domain" on both WHM and User Panel surfaces;
	// accepts CSV or XLSX with one row per domain, runs each through
	// the same DomainService.Create + Let's Encrypt + force-HTTPS
	// pipeline the single-domain form uses. Per-row failures don't
	// abort the loop — the response carries a result table the UI
	// renders with row number / domain / owner / success-or-error /
	// SSL outcome (issued / force-https / skipped) so the operator
	// can fix bad rows in the source spreadsheet without re-uploading
	// the good ones.
	//
	// On WHM the per-row `user` cell IS honored (platform-owner picks
	// any vendor). On the User Panel the cell is IGNORED — every row
	// is created under the authenticated caller's username so a
	// vendor can't reach outside their tenant via a doctored CSV.
	// Same scoping the single-create CPanelCreate already enforces.
	//
	// Header rows match case-insensitively across snake_case,
	// kebab-case, "Title Case", and concatenated forms — operators
	// editing in Excel/Google Sheets type "Domain Name" / "PHP Version"
	// without thinking and the parser still resolves them to the
	// canonical CreateDomainRequest fields. Trailing-blank rows from
	// Excel exports are skipped silently (not surfaced as "domain is
	// required" failures, which would drown out real errors in the
	// row-results table).
	//
	// New endpoints (mirrored on /whm and /cpanel):
	//   GET  /domains/bulk-upload/template?format=csv|xlsx
	//   POST /domains/bulk-upload (multipart: file, issue_ssl,
	//        force_ssl, php_default)
	//
	// File cap: 10 MB. xlsx parsed via xuri/excelize (pure-Go, no CGO).
	// CSV + XLSX templates are GENERATED FROM CODE — kept in lockstep
	// with CreateDomainRequest so a future struct field is one edit
	// in domain_bulk_service.go, not a forgotten static asset.
	//
	// SSL pass: best-effort per row. A row's domain is created even
	// when its Let's Encrypt issuance fails (DNS may not have
	// propagated yet on a brand-new registration, which would 404
	// the HTTP-01 challenge). The row result records that the SSL
	// step was skipped + why so the operator can re-issue from the
	// SSL page once `dig @1.1.1.1` resolves the new A record.
	//
	// Shared `BulkUploadDomainsModal` lives in `@serverpanel/ui` so
	// both apps share the file picker / template-download / result-
	// table UX. Caller passes submit + downloadTemplate callbacks
	// (network calls happen in the page, not the modal) — same
	// callback shape as the existing BulkTTLModal.
	//
	// New tests: TestNormaliseHeader / TestResolveHeader_* /
	// TestRowAllBlank / TestParseBool / TestAtoiSafe lock in the
	// header-aliasing + cell-coercion contract. TestBulkUploadCSV_*
	// and TestBulkUploadXLSX_HeaderParsing assert the full parser
	// path without needing a mongo (header-only files exercise the
	// routing + column-index map, validator failures cover the
	// validator→Create boundary, missing-domain-column surfaces a
	// helpful error not a silent zero-row response).
	//
	// 3.1.8 (2026-05-01) — SSL Reissue: force a fresh Let's Encrypt
	// certificate even when the current one isn't near expiry.
	//
	// Pre-3.1.8 there was no clean way to mint a new cert for a domain
	// the panel already had on disk. The "Issue Certificate" modal,
	// when run on already-SSL'd domains (Active SSL tab), short-
	// circuited inside SSLService.IssueLetsEncrypt — no certbot run,
	// no new cert. Operators who needed a fresh cert NOW (private key
	// exposure, broken SAN expansion, post-transfer cleanup) had to
	// manually delete the cert first then re-issue. The new Reissue
	// path eliminates that detour and adds the missing UI surface.
	//
	// What's new:
	//   * `agent.IssueLetsEncryptForced` — `certbot certonly
	//     --force-renewal --webroot ...` wrapper. Works for both fresh
	//     and existing-cert domains; new function (not a parameter
	//     change) so all existing callers keep their semantics.
	//   * `IssueLetsEncryptRequest.Reissue` and
	//     `IssueLetsEncryptBulkRequest.Reissue` — back-compat default
	//     false. Bulk response gains `issued`/`reissued` counters and
	//     each `items[].action` is "issued" or "reissued" so the UI
	//     can render a clean breakdown.
	//   * `SSLService.Reissue(ctx, domain)` — per-row entry point.
	//     Wraps IssueLetsEncrypt with Reissue=true, preserves the
	//     existing cert's wildcard + SAN list so the new lineage
	//     matches the old surface.
	//   * Mongo write switched from InsertOne to upsert with
	//     $setOnInsert on created_at — required because the
	//     ssl_certificates collection has a unique index on `domain`
	//     and a second InsertOne on reissue would fail with E11000.
	//   * Routes: POST /ssl/:domain/reissue on both WHM and cPanel
	//     (tenant scope enforced via service-layer AssertOwnsDomain).
	//   * Frontend: per-row "Reissue" button (RotateCw icon) on both
	//     SSL pages, plus a "Force reissue" toggle in the bulk modal
	//     that defaults to true. Modal title and primary button now
	//     read "Issue / Reissue Certificate".
	//
	// Side-effects on reissue match a fresh issue: nginx vhost
	// upgraded, mail-SSL retriggered async, ssl.issued webhook fired,
	// vendor notification sent.
	//
	// Tests: 4 contract tests pin the wire-shape default (Reissue
	// defaults to false on legacy clients), the issued+reissued sum
	// equals success, and the per-item Action field round-trips.
	//
	// 3.1.7 (2026-05-01) — Bootstrap TTLs lowered for fresh domains.
	//
	// Policy: every record the panel auto-creates when a brand-new
	// domain enters the system uses a deliberately short TTL so the
	// operator can re-point things in the first hours without being
	// trapped by resolver caches.
	//
	//   A / AAAA  → 30 seconds
	//   everything else (CNAME, NS, MX, TXT, SPF, DKIM, DMARC, …) → 60 seconds
	//
	// Pre-3.1.7 the bootstrap path used the historic 60s for A and
	// 3600s (1 hour) for everything else. That meant a freshly-added
	// domain whose mail server, IP, or relay needed re-pointing in
	// the first hour was stuck waiting out the cache before
	// third-party resolvers picked up the fix. Now the operator
	// edits land in resolver caches within a minute.
	//
	// Once the domain has settled (typically a few hours / a day),
	// the operator runs WHM → DNS → Bulk TTL update to lift TTLs
	// to a longer cache duration for stability.
	//
	// Sites updated:
	//   * services/dns_service.go::CreateZone — primary domain A,
	//     www CNAME, NS records.
	//   * services/dns_service.go::setupMailServer — mail A, MX,
	//     SPF TXT, DMARC TXT, DKIM TXT (both PowerDNS and Mongo
	//     paths).
	//   * services/dns_service.go::SetupSubdomainMail — subdomain
	//     MX, SPF, DMARC, DKIM (both PowerDNS and Mongo paths).
	//   * services/domain_service.go — subdomain Add Domain path:
	//     A + www.<sub> CNAME records on the parent zone.
	//   * agent/dns.go::CreateDNSZone — PowerDNS-side @ A, www
	//     CNAME, NS, SOA at the bootstrap TTL.
	//
	// Out of scope: existing domains keep whatever TTLs they have;
	// only fresh creates get the new policy. Re-IP / migration
	// paths in config_service.go intentionally untouched (they
	// retune existing zones, not bootstrap fresh ones).
	//
	// New helper: services.bootstrapTTLFor(rtype) — distinct from
	// the existing defaultTTLFor(rtype) which still returns 60/3600
	// for the inline-add form picker (operator manually adding a
	// record mid-life of a domain has different cache costs than a
	// fresh-domain bootstrap).
	//
	// Tests: 10-case TestBootstrapTTLFor_Policy locks in the policy
	// and asserts bootstrap TTLs are STRICTLY shorter than
	// defaultTTLFor for the form-picker case so a future flip can't
	// silently break the workflow.
	//
	// 3.1.6 (2026-05-01) — Full API reference doc.
	//
	// Adds docs/postman/API-Reference.md alongside the Postman
	// collection: every endpoint, every input field with type +
	// required + constraint + default, every output field with type +
	// description, every error code with its trigger condition.
	// Webhook payload contract documented per-event with a Node.js
	// HMAC-SHA256 verification example. Generated against the live
	// 3.1.6 model definitions so the doc and code stay in sync — when
	// the AllAPITokenScopes / AllWebhookEvents catalogues change, the
	// reference doc is the single place to update outside Go.
	//
	// 3.1.5 (2026-05-01) — Bulk TTL update. New "Bulk TTL update"
	// modal on both the WHM and User Panel DNS Zones pages: operator
	// picks one or more record types (A, AAAA, CNAME, MX, TXT, NS,
	// SRV, PTR, CAA, …), enters a TTL between 30 sec and 1 week, and
	// the backend retunes every matching record across every zone
	// the caller can see in one round-trip.
	//
	// Vendor scoping comes for free from the existing CallerScope:
	// vendor_owner sweeps every zone on the box; tenant-scoped roles
	// (vendor_admin / vendor_staff) only sweep their own domains.
	// Same handler serves both surfaces — no policy duplication.
	//
	// Implementation:
	//   * DNSService.BulkUpdateTTL iterates ListZones (already scoped),
	//     filters records by type set, runs ONE Mongo UpdateMany per
	//     zone, then calls reconcileRRSet for each affected (name,type)
	//     to push the change to PowerDNS.
	//   * SOA is rejected at the validation gate — its TTL is the
	//     zone's negative-cache duration (RFC 2308 §5) and shouldn't
	//     be mass-edited along with operator content.
	//   * Per-zone failure model: a stuck PowerDNS for one domain
	//     records its error against just that zone and the rest of
	//     the sweep proceeds.
	//   * Idempotent — running the same TTL twice is a no-op on the
	//     second call (Mongo matches nothing, reconcile sees no
	//     drift). Safe to retry.
	//
	// Routes:
	//   POST /api/v1/whm/dns/bulk-ttl    (gated on dns.manage)
	//   POST /api/v1/cpanel/dns/bulk-ttl (tenant-scoped via service)
	//
	// Tests: 11 cases pinning the validation gate (empty types,
	// whitespace types, SOA rejection, unknown-type rejection, TTL
	// bounds at 0 / negative / 30 / 604800 / 1 year, case-insensitive
	// type normalisation, allowlist invariants).
	//
	// Frontend: shared BulkTTLModal component in @serverpanel/ui keeps
	// the picker + TTL form identical on both panels — only the API
	// path and the scope-label string differ. Modal renders a per-zone
	// result table after submit (domain, # records updated, # rrsets
	// reconciled, status) so the operator can see at a glance which
	// zones got which updates.
	//
	// 3.1.4 (2026-05-01) — Postman collection + quick-start docs.
	//
	// Ships docs/postman/Betazen-Server-Panel.postman_collection.json
	// (36 requests across 7 folders, 25 collection variables) and
	// docs/postman/README.md. Test scripts auto-capture access_token /
	// api_token / webhook_signing_secret / mailbox_id across requests
	// so the operator runs the entire flow end-to-end without manual
	// paste — Login → Create Token → Create Domain → Issue SSL →
	// Create Mailbox → Generate Webmail Link → Link to Deploy Service
	// chains via collection variables.
	//
	// 3.1.3 (2026-05-01) — Deploy Software GitHub PAT no longer goes
	// missing on server transfer when the source's APP_ENCRYPTION_KEY
	// can't be read by a single grep.
	//
	// Pre-3.1.3 fetchSourceEncKey ran ONE command:
	//   grep '^APP_ENCRYPTION_KEY=' /opt/serverpanel/.env
	// `/opt/serverpanel/.env` is mode 600, owned by root. If the operator
	// configured the transfer wizard with a non-root SSH user (a wheel-
	// group account, a deploy user, anything sudo'd), the grep silently
	// returned empty — every project's PAT was then dropped on the
	// destination and `git pull` / auto-deploy broke for every Deploy
	// Software service post-cutover. Same shape silently broke webhook
	// signing-secret re-encryption.
	//
	// Now: fetchSourceEncKey probes four sources in one round-trip and
	// surfaces WHICH one succeeded (or all-empty) so operator-facing
	// logs explain the failure mode:
	//   1. /opt/serverpanel/.env (primary)
	//   2. /opt/serverpanel/backend/.env (legacy split layout)
	//   3. sudo -n cat /opt/serverpanel/.env (wheel-group SSH user)
	//   4. /proc/<panel-pid>/environ (running process holds the key
	//      even when .env was rotated post-boot)
	//
	// Plus three companion fixes:
	//
	//   * syncProjectsForTransfer dedup-skip on (slug, user) used to
	//     `continue` without ever touching an existing destination row.
	//     Re-running the transfer wizard after fixing source-side perms
	//     therefore couldn't recover a PAT-less destination project —
	//     operator had to delete + re-create. Now: when the existing
	//     destination row has no PAT and the freshly-grepped source key
	//     successfully re-encrypts the cipher, we backfill the row with
	//     the new cipher + masked preview. Counted in `patHealed`.
	//   * The "source key unreadable" warn log is now emitted from BOTH
	//     the projects path and the webhooks path (previously only the
	//     webhooks path warned). Includes the probe-tag suffix
	//     (`miss`/`miss-primary`/`ssh-error`/...) so the operator can
	//     pick the right fix without spelunking through service logs.
	//   * Pre-existing format-string bug in repointSourceDNSToDestination's
	//     bash heredoc (`%.$zone` was being parsed by fmt as a verb)
	//     fixed to `%%.$zone`. Caught by `go vet` while running the new
	//     PAT round-trip tests; harmless at runtime (fmt emitted
	//     `%!.($)` which bash treated as a non-matching parameter
	//     expansion suffix), but blocked the test suite.
	//
	// New tests in project_pat_reencrypt_test.go pin the contract:
	//   * Round-trip: ENCRYPT under src key → ReencryptPATForTransfer
	//     with src key string → DECRYPT under dst key returns the same
	//     plaintext (asserts both keys actually rotate the seal envelope
	//     and the destination key alone reads the new cipher).
	//   * Wrong source key → returns error, NOT silently-garbage cipher.
	//   * Empty inputs → (nil, nil) fast path so callers can skip without
	//     surfacing a spurious warning.
	//   * Destination key unset → refuses to encrypt (catches the boot-
	//     order regression where SetProjectService landed before
	//     APP_ENCRYPTION_KEY loaded).
	//
	// 3.0.44 (2026-04-29) — Home Page logo + favicon were silently
	// stripped by html/template's URL safety guard.
	//
	// Caught while writing end-to-end render tests for the GET / handler:
	// any data: URL passed to <img src=> or <link href=> was being
	// rewritten by Go's html/template to the placeholder "#ZgotmplZ"
	// (its safety stub for "I refuse to emit this"). BrandingService
	// stores logo + favicon as `data:image/...;base64,...` URLs, so
	// every operator who had uploaded a logo would have seen a broken
	// home page — no logo on the topbar, no favicon in the tab.
	//
	// Fix: wrap the data URLs in template.URL at the boundary so
	// html/template trusts them. The values are still validated upstream
	// (BrandingService.validateDataURL: image/* MIME, base64-encoded,
	// ≤256 KB), so the trust is justified at the upload handler, not
	// at the template.
	//
	// New tests that locked this in:
	//   * Five end-to-end /-handler tests covering preview/no-preview x
	//     enabled/disabled and the show_whm_login=false visibility flag.
	//     The logo+favicon assertion in the "enabled, public visit"
	//     test was what surfaced this bug.
	//   * Service-layer Save validation: empty-hero rejection when
	//     enabled, length-cap rejection for every operator-supplied
	//     field, default-payload invariants (Enabled=false on fresh
	//     install, login labels non-empty).
	//
	// 3.0.43 (2026-04-29) — Home Page preview path + draft banner.
	//
	// User reported "home page auto redirect /whm" after enabling the
	// page in 3.0.42. Two ergonomic gaps caused this:
	//
	//   1. The Preview link opened "/" in a new tab, which inherits
	//      session state. A logged-in vendor_owner navigating to /
	//      always hit the role redirect — they could never see their
	//      own home page without an incognito window.
	//
	//   2. If the operator toggled "Enable" in the form but didn't
	//      hit Save, the page on disk stayed disabled, so / kept
	//      bouncing to /whm/login — and there was no UI signal to
	//      tell them whether the page was actually live.
	//
	// Fixes:
	//
	//   * GET /?preview=1 ALWAYS renders the home page, regardless of
	//     auth role and the enabled flag. Used by the WHM admin's
	//     Preview link so an owner can review draft + published pages
	//     from inside the panel.
	//   * Preview responses set Cache-Control: no-store so an admin
	//     iterating on the form sees their last save immediately.
	//   * The renderer surfaces an orange "DRAFT — not yet published"
	//     banner whenever the page is shown via ?preview=1 with
	//     enabled=false, so the admin can't mistake a preview for the
	//     live state.
	//   * The WHM Home Page card grows a colour-coded "Published" /
	//     "Draft" status pill that explains in one line whether
	//     visitors at / will see the page right now.
	//
	// New tests: HTML-escaping coverage on the template (locks in that
	// operator-supplied HeroTitle / body paragraphs cannot inject
	// <script> tags), plus the draft-banner conditional render.
	//
	// 3.0.42 (2026-04-29) — Public Home Page at GET /, manageable from
	// WHM → Server Settings → Home Page.
	//
	// Pre-3.0.42, GET / was a role-based redirect only: authenticated
	// owners → /whm/, vendors/customers → /user-panel/, anyone else
	// (no JWT cookie / fresh visitor) bounced straight to /whm/login.
	// That last case was a UX cliff — operators selling hosting wanted
	// a brandable landing page where prospective vendors could read
	// "what is this" before being asked for credentials.
	//
	// New behaviour:
	//   * Authenticated visitors keep redirecting (unchanged).
	//   * Unauthenticated visitors get a server-rendered home page
	//     when the operator has enabled it. Disabled by default —
	//     fresh installs keep the old "/ → /whm/login" path until
	//     someone opts in.
	//
	// Render path is server-side (html/template, no SPA bundle) so
	// the page loads under 30ms with one DB read for the home_page
	// singleton + one for branding. Body text is operator-supplied
	// plain text; html/template auto-escapes everything, so a paste
	// of `<script>alert(1)</script>` lands as visible text on the
	// page, not an exec.
	//
	// Editing surface: new "Home Page" card on Server Settings.
	// Fields: enable toggle, hero title + subtitle, body (8 KB cap,
	// blank-line-separated paragraphs), vendor/admin login button
	// labels, show-admin-button toggle, footer text, support email.
	// Logo + favicon are reused from the existing Branding card so
	// the home page stays in lockstep with the rest of the panel.
	//
	// Backend storage: server_config singleton at `_id: "home_page"`,
	// parallel to the existing `_id: "branding"`. Public read at
	// /api/v1/home-page (parity with /api/v1/branding for a future
	// preview tab); admin GET/PUT at /api/v1/whm/config/home-page
	// gated on `server.manage`.
	//
	// 3.0.41 (2026-04-29) — Domain.Delete on a subdomain now cleans
	// up MX, SPF, DMARC, DKIM records too — not just A + www CNAME.
	//
	// Live test surface: created a 3-level subdomain hierarchy
	// (users / abc.users / api.abc.users.konsultkaro.in) on
	// production via the WHM API, confirmed every level wrote the
	// correct A record at the correct multi-label name in the
	// apex zone. Cleanup via DELETE returned 200 but mongo and
	// pdnsutil both still showed 9 leftover records: A and CNAME
	// were removed, but MX, TXT (SPF), TXT _dmarc.<sub>, and the
	// occasional DKIM TXT mail._domainkey.<sub> stayed behind.
	//
	// Cause: the Delete loop in domain_service.go only matched
	// `r.Type == "A" && r.Name == subPart` and the www CNAME.
	// SetupSubdomainMail writes the rest, and Delete didn't know
	// about them — orphans accumulated on every subdomain
	// recreate-then-delete cycle, with stale SPF (and stale
	// MX) on a server that had been transferred to a new IP.
	//
	// Fix: delete every record whose name matches one of
	//   subPart, www.subPart, _dmarc.subPart, mail._domainkey.subPart
	// regardless of type. Deliberately matches by EXACT name —
	// a "starts with subPart" rule would over-delete deeper
	// subdomain records (deleting `users.example.com` shouldn't
	// nuke `api.users.example.com`'s A record).
	//
	// 3.0.40 (2026-04-29) — Mail SSL fully automatic on fresh install
	// + on every "Add Domain". User asked: will it Just Work without
	// the operator running `bzpanel mail-ssl <domain>` per site?
	// Now: yes, eventually (within an hour of public DNS propagating).
	//
	// Three coordinated pieces:
	//
	//   1. New `bzpanel mail-ssl-sweep` command. Walks every panel-
	//      tracked domain; for each, runs cmdMailSSL (idempotent on
	//      already-wired sites via the v3.0.39 fast-path). Newly-
	//      eligible domains get their cert + SNI wiring on this
	//      pass; domains whose public DNS isn't ready yet are
	//      classified as "DNS not ready" and skipped — they'll be
	//      caught on a future sweep. Reports a tally so cron logs
	//      stay readable.
	//
	//   2. SSLService.IssueLetsEncrypt now spawns a background
	//      goroutine that shells out to `bzpanel mail-ssl <domain>`
	//      after the web cert lands. Detached context (2 min
	//      timeout) so the API response that triggered the issue
	//      isn't blocked. On fresh install, the call usually fails
	//      the DNS pre-flight (public DNS hasn't propagated the
	//      newly-added mail.<domain> A record yet) — that's fine,
	//      logged informationally, and the hourly sweep cron
	//      catches up.
	//
	//   3. install.sh writes /etc/cron.d/serverpanel-mail-ssl-sweep
	//      with an hourly run at minute 17. Logs go to
	//      /var/log/serverpanel-mail-ssl-sweep.log. Idempotent
	//      every hour; once a domain's public DNS for
	//      mail.<domain> aligns, the next sweep wires it within
	//      the hour.
	//
	// Operator experience after v3.0.40:
	//   * Fresh install → run install.sh → add domain via WHM →
	//     within ~1 hour, mail clients (Gmail / Outlook 365 /
	//     Thunderbird) connect with the panel-set mailbox password
	//     and authenticate normally with no manual mail-ssl step.
	//   * Existing install → `bzpanel deploy` → cron starts running
	//     hourly → all domains catch up over the next 1-2 hours.
	//   * Bulk import / restore from backup → operator can run
	//     `bzpanel mail-ssl-sweep` once manually for instant
	//     wire-up rather than waiting for the hourly cron.
	//
	// 3.0.39 (2026-04-29) — Server transfer carries mail SSL too.
	//
	// User asked: after server transfer from old → new, will mail TLS
	// keep working? Pre-3.0.39 answer: NO. The transfer pipeline
	// copied /etc/letsencrypt/live/<domain>/ but skipped
	// /etc/letsencrypt/live/mail.<domain>/, and even if it had, the
	// destination's Postfix sni-map / Dovecot local_name / nginx
	// helper vhost / renewal hook didn't transfer either. Operator
	// had to manually re-run `bzpanel mail-ssl <domain>` per
	// mail-bearing site after every migration.
	//
	// Two fixes:
	//
	//   1. agent.ExportSSLFromRemote now tars
	//      live/mail.<domain>/, archive/mail.<domain>/, and
	//      renewal/mail.<domain>.conf alongside the regular cert
	//      payload. `tar --ignore-failed-read` makes a missing
	//      mail.<domain> on the source a clean no-op.
	//
	//   2. transfer_service.go's SSL step copies those mail cert
	//      paths into /etc/letsencrypt/{live,archive,renewal}/ on
	//      the destination, then — if a fullchain.pem landed —
	//      shells out to `bzpanel mail-ssl <domain>` which detects
	//      the existing cert and runs the SNI wire-up only (skips
	//      DNS pre-flight + helper-vhost write + certbot, since
	//      those would all fail during transfer when public DNS
	//      still points at the source).
	//
	//   3. cmdMailSSL gains a fast-path early-return: if
	//      /etc/letsencrypt/live/mail.<domain>/fullchain.pem
	//      already exists with non-zero size, skip everything
	//      except the SNI wire-up (postfix sni-map upsert, dovecot
	//      local_name, postmap -F + reload, deploy hook). Makes
	//      the command idempotent for transfer + post-cert-renewal
	//      scenarios both.
	//
	// Net effect: post-transfer, mail clients (Gmail / Outlook 365 /
	// Thunderbird) connect to the destination's mail.<domain>:465
	// and see the same Let's Encrypt cert that was on the source —
	// no per-domain manual step required from the operator.
	//
	// 3.0.38 (2026-04-29) — Postfix SNI map column order fix.
	// `mail-ssl` was writing values as
	//     "<fullchain.pem>,<privkey.pem>"
	// but Postfix's SNI loader REQUIRES private key first then
	// certificate chain. Wrong order → handshake-time rejection:
	//     warning: error loading chain from SNI data for <host>: key not first
	//     warning: aborting TLS handshake
	// `openssl s_client -servername mail.<domain>` returned empty
	// "no peer certificate available" — which is what the user saw
	// when the v3.0.37 fix didn't quite stick. Swapped to
	//     "<privkey.pem>,<fullchain.pem>"
	// in postfixSNIUpsert and re-running mail-ssl now serves the LE
	// cert correctly via SNI.
	//
	// 3.0.37 (2026-04-29) — `bzpanel mail-ssl` postmap fix + renewal
	// hook. Production deploy of v3.0.36 surfaced two more bugs:
	//
	//   1. postmap was called WITHOUT the -F flag, so the .db
	//      stored the literal "/etc/letsencrypt/.../fullchain.pem"
	//      string as the value. Postfix's tls_server_sni_maps
	//      lookup expects base64-encoded PEM contents, so smtpd
	//      bailed at TLS handshake time with
	//          warning: malformed BASE64 value: /etc/letsencrypt/...
	//          warning: TLS library problem: callback failed
	//      Net effect: connection on 465 with SNI=mail.<domain>
	//      crashed before the cert was returned. Dovecot SNI was
	//      fine — its `local_name { ssl_cert = <... }` reads the
	//      PEM file directly, no base64 dance. Fix: use
	//      `postmap -F hash:/etc/postfix/sni-map` so postmap reads
	//      the file paths in the value column and embeds the PEM
	//      contents base64-encoded, which is what Postfix expects.
	//
	//   2. Renewals would have re-broken the SNI cert because the
	//      base64-embedded PEM in the .db wouldn't match the
	//      newly-issued cert on disk. cmdMailSSL now drops a
	//      certbot deploy hook at
	//      /etc/letsencrypt/renewal-hooks/deploy/bzpanel-mail-sni.sh
	//      that re-runs `postmap -F` + reloads postfix + dovecot
	//      after every successful renewal. Idempotent on
	//      re-issuance.
	//
	// 3.0.36 (2026-04-29) — `bzpanel mail-ssl` now writes an nginx
	// helper vhost for `mail.<domain>` BEFORE calling certbot.
	//
	// Production deploy of v3.0.35 surfaced the next bug: even with
	// public DNS pointing correctly at the panel, the certbot HTTP-01
	// challenge against `http://mail.iaj.cx/.well-known/...` returned
	// 404. Cause: nginx had no `server_name mail.<domain>` block on
	// port 80, so Let's Encrypt's GET fell through to the panel's
	// own vhost which has an explicit
	//     if ($host !~* ^(<panel>|<ip>)$) { return 404; }
	// guard. Customer-domain vhosts only know <domain> +
	// www.<domain>, never `mail.<domain>`.
	//
	// Fix: writeMailHelperVhost lays down
	// `/etc/nginx/sites-available/mail-<host>` (symlinked into
	// sites-enabled) with two responsibilities:
	//
	//   * serve /.well-known/acme-challenge/* from /var/www/certbot
	//     (issuance + every future renewal lands cleanly)
	//   * 301-redirect everything else to https://mail.<domain> so a
	//     human typing the URL in a browser doesn't hit a 404
	//
	// Run order in cmdMailSSL is now: DNS pre-flight → write helper
	// vhost → nginx -t → reload → certbot. The helper file is
	// idempotent — re-running on an already-configured domain
	// rewrites the same content and the symlink is left alone.
	//
	// 3.0.35 (2026-04-29) — Two follow-ups to the v3.0.34 mail-ssl
	// flow after a user hit "Couldn't connect to the server" in
	// Gmail's "Send mail as" wizard.
	//
	//   1. Mail Client Setup modal (WHM + cPanel) gains a
	//      port/encryption pairing table that calls out the
	//      mismatch causing the connect error: Gmail's "SSL"
	//      radio = implicit TLS = port 465; Gmail's "TLS" radio
	//      = STARTTLS = port 587. Picking SSL+587 or TLS+465
	//      makes Gmail try the wrong wire protocol on the wrong
	//      port → connect fails BEFORE auth is sent. Operators
	//      reading the setup modal now see the matching pairs
	//      explicitly.
	//
	//   2. `bzpanel mail-ssl <domain>` runs a public-DNS pre-flight
	//      via `dig +short @1.1.1.1 A mail.<domain>` and refuses
	//      to call certbot when the result doesn't match this
	//      server's public IP. Pre-3.0.35 certbot would still try,
	//      wait 30+ seconds for the HTTP-01 challenge to land
	//      on the wrong host, then produce a generic "unauthorized
	//      404" error — operators didn't see the actual cause
	//      (DNS pointing elsewhere) for one cycle. Now the
	//      command exits with a clearly-actionable message:
	//      "public DNS for mail.<domain> resolves to <X> but this
	//      server's IP is <Y> — update the A record at your DNS
	//      provider, wait for propagation, then re-run".
	//
	// Skipped silently when `dig` is unavailable — certbot still
	// produces its own (less friendly) error if DNS is wrong, so
	// the pre-flight is purely an early-feedback improvement.
	//
	// 3.0.34 (2026-04-29) — Mail TLS SNI: `bzpanel mail-ssl <domain>`
	// issues a Let's Encrypt cert for mail.<domain> and wires Postfix
	// + Dovecot SNI dispatch so strict clients (Gmail "Send mail
	// as", Outlook 365, modern Thunderbird) actually accept the
	// cert.
	//
	// User-reported symptom: Gmail's "Add another email address"
	// SMTP wizard returns "Authentication error. Check your username
	// and password" against mail.<domain>:465 even with the correct
	// password. Live VPS probe (port-465 openssl s_client) showed
	// Postfix returning the Ubuntu snake-oil cert: subject CN =
	// system hostname (srv1615717.hstgr.cloud), self-signed, SAN
	// covers only the bare hostname. Two failure modes for any
	// strict client connecting with SNI=mail.<customer-domain>:
	//
	//   * cert hostname mismatch (Gmail expects mail.iaj.cx, gets
	//     srv1615717.hstgr.cloud)
	//   * untrusted CA chain (self-signed)
	//
	// Gmail aborts the TLS handshake BEFORE issuing AUTH PLAIN, then
	// surfaces it as "Authentication error" — same shape as a real
	// auth failure, which is why the user thought their password
	// was wrong. Roundcube auto-login keeps working because it talks
	// to localhost:143 with TLS verification off.
	//
	// Real test confirmed underlying SASL works: AUTH PLAIN on 465
	// with FULL email + correct password returns "235 2.7.0
	// Authentication successful". AUTH PLAIN with bare local part
	// returns "535 SASL authentication failed sasl_username=admin"
	// — Dovecot's passwd-file is keyed on full email, so the local
	// part isn't a valid username. Most strict mail clients send
	// the full email as username; Gmail's wizard does too when its
	// "Username" field has the full address (the displayed value
	// in the screenshot was the local part because Gmail truncates
	// the field UI, not what's wired through SMTP).
	//
	// New `bzpanel mail-ssl <domain>` (and bsp menu option 12):
	//
	//   1. certbot certonly --webroot -d mail.<domain> using the
	//      panel's existing /var/www/certbot directory. Idempotent
	//      via --cert-name pinning so re-runs renew in place.
	//   2. /etc/postfix/sni-map gains "mail.<domain> <fullchain>,<privkey>"
	//      (replace-not-append on re-issue). postconf sets
	//      tls_server_sni_maps=hash:/etc/postfix/sni-map and clears
	//      smtpd_tls_chain_files so the per-SNI cert wins.
	//   3. /etc/dovecot/conf.d/99-panel-mail-sni.conf gains a
	//      `local_name mail.<domain> { ssl_cert ssl_key }` block
	//      (idempotent — existing block is replaced, not appended).
	//   4. postmap + reload postfix + reload dovecot.
	//
	// Mail Client Setup modal in WHM + cPanel now opens with an
	// amber callout listing the two gotchas that cause "auth fails
	// with right password" reports:
	//   1. Username MUST be the FULL email (not local part)
	//   2. Strict clients reject the snake-oil cert — point at
	//      `bzpanel mail-ssl <domain>`
	//
	// Pre-flight: mail.<domain> A record must point at this server
	// (or certbot HTTP-01 challenge times out). Multi-tenant safe —
	// each domain gets its own SNI entry, no cross-tenant cert
	// leakage.
	//
	// 3.0.33 (2026-04-29) — Mailbox auth fix: idempotent CreateMailbox
	// + new `bzpanel heal-mail` to dedupe /etc/dovecot/users and
	// /etc/postfix/virtual_mailbox_maps.
	//
	// User-reported symptom: webmail auto-login works (proves the
	// panel knows the mailbox password), but Outlook/Thunderbird
	// IMAP login + SMTP submission fail with the same email +
	// password. Live VPS probe found duplicate entries in
	// /etc/dovecot/users — `admin@usersbug.thewaapi.com` had 5
	// rows, each from a previous panel re-create. Dovecot logged
	// "User <email> exists more than once" and picked the FIRST
	// match, which still held the OLD password hash. Roundcube's
	// SSO bypasses passdb (HMAC-signed direct IMAP auth with the
	// current plaintext password), which is why it was the only
	// surface that worked.
	//
	// Why duplicates accumulated: pre-3.0.33 CreateMailbox blindly
	// appended a line via `echo $line >> /etc/dovecot/users` with
	// no dedupe. When a subdomain whose admin@<sub> mailbox already
	// existed got re-created, the second create's mongo INSERT hit
	// the unique-email index and rolled back — but the dovecot
	// users file write had already succeeded, so a duplicate row
	// stayed behind. Five test cycles → five rows.
	//
	// Fixes:
	//   * CreateMailbox now sed-removes any line for this email
	//     BEFORE appending. Same for /etc/postfix/virtual_mailbox_maps.
	//     The append is the ONLY canonical write path so the file
	//     can never accumulate duplicates from this code path again.
	//   * New `bzpanel heal-mail` (alias `repair-mail`) + bsp menu
	//     option 11. Reads /etc/dovecot/users, keeps only the LAST
	//     line per email (most recent password wins), atomic
	//     rename to write back, restores ownership/mode, reloads
	//     dovecot. Same for /etc/postfix/virtual_mailbox_maps with
	//     a postmap pass + postfix reload. Idempotent — already-
	//     clean files are a no-op.
	//
	// Operator action on installs that already accumulated stale
	// rows: `bzpanel deploy && bzpanel heal-mail`. After heal-mail
	// completes, IMAP/SMTP login with the panel-set password
	// authenticates immediately.
	//
	// 3.0.32 (2026-04-29) — Branding + Reports.
	//
	// Branding (panel name + logo + favicon). New singleton in
	// server_config keyed `_id: "branding"`, parallel to
	// PanelMailService. Public GET at /api/v1/branding lets
	// index.html / login pages render the configured chrome BEFORE
	// any auth token exists. Admin write at
	// /api/v1/whm/config/branding (server.manage). Image storage is
	// data: URLs in mongo (capped 256 KB / asset) — atomic, no
	// filesystem orphans, no nginx static-routing changes. Sidebar +
	// TopBar + login pages + browser tab all read the branding
	// config at boot and swap their chrome (with bundled defaults
	// when no config exists yet).
	//
	// Reports (top IPs / URLs / per-domain). New WHM page at
	// /reports backed by ResourceService.TrafficStatsByDomain.
	// Single-pass awk over nginx access logs emits TOTAL + per-IP
	// + per-URL counts; Go side sorts + trims to top 50 each.
	// Server-wide variant (no `?domain=`) also returns a
	// per-domain breakdown so an operator can see which sites
	// generate the most traffic. Per-domain variant scopes the
	// report to /var/log/nginx/<domain>-access.log. Endpoint:
	// GET /api/v1/whm/resources/traffic-stats?domain=<optional>
	// (server.view). Read-only — informational only.
	//
	// 3.0.31 (2026-04-29) — `parentZoneOf` flips from
	// most-specific-wins to APEX-WINS, the heal-dns command now
	// also prunes stale dns_zones, and `GetOrCreateZone` refuses
	// to silently mint Mongo rows for non-pdns zones.
	//
	// Live VPS reproduction (testing VPS 187.127.156.87):
	//
	//   dns_zones = { thewaapi.com,
	//                 api.usersbug.thewaapi.com }   ← orphan, no pdns SOA
	//
	//   POST /domains  domain=dev2.api.usersbug.thewaapi.com
	//   → 201 Created  (panel reports success)
	//   → 0 dns_records inserted (pdnsutil rejects rrset against
	//     a zone PowerDNS doesn't own; AddRecord rolls back)
	//
	// User's report at konsultkaro.com had the same shape,
	// landing the A record at name "dev" because their stale zone
	// existed in BOTH Mongo AND pdns (operator had also created
	// the subdomain as a primary at some point). Either way, the
	// outcome was wrong relative to what the operator typed.
	//
	// 3.0.31 fixes:
	//
	//   1. parentZoneOf walks shortest-suffix-first. The apex
	//      always wins because it's queried first; if it's a
	//      registered dns_zone, longer (and potentially stale)
	//      candidates aren't even examined. Net: stale subdomain
	//      dns_zones rows become a no-op for the lookup —
	//      operators can leave them in place or run heal-dns to
	//      tidy up. TestParentZoneOf_RobustToStaleSubdomainZones
	//      pins the user's exact konsultkaro.com / dev.api.users
	//      shape. Trade-off: legitimate subdomain delegations
	//      (operator manually delegated corp.example.com to its
	//      own SOA) lose the most-specific routing — they're a
	//      niche the panel UI doesn't drive, so the trade favours
	//      the common case.
	//
	//   2. heal-dns gains a stale-zones prune pass. Walks every
	//      dns_zones row, asks pdnsutil list-zone whether
	//      PowerDNS owns it; if not, deletes the orphan plus any
	//      dangling dns_records. Reports `stale dns_zones
	//      pruned: N` so the operator sees the cleanup scope.
	//      Pre-3.0.31 the manual recovery was a Mongo shell —
	//      most operators never ran it.
	//
	//   3. GetOrCreateZone now refuses to mint a Mongo dns_zones
	//      row when pdnsutil reports the zone doesn't exist.
	//      That's the leak path that originally created the
	//      stale rows in pre-3.0.24 days; closing it here means
	//      no future code path can accidentally re-introduce
	//      them. Heal-on-read still works: when pdns has the
	//      zone but Mongo doesn't, the row is created.
	//
	// Live verification: deployed via `bzpanel deploy`, repro'd
	// the bug with an injected stale dns_zone (`api.usersbug
	// .thewaapi.com`), confirmed the new logic routes to the
	// apex (`thewaapi.com`) and lands the A record at
	// "dev2.api.usersbug" — the right relative name.
	//
	// 3.0.30 (2026-04-28) — Three coupled fixes for "subdomain
	// created but A record missing + emails not sending" reports.
	// Diagnosed by SSH probe of the testing VPS:
	//
	//   1. AutoBootstrap accepted IP-shaped DOMAIN. config.go
	//      defaults DOMAIN to "localhost" but on IP-only deploys
	//      operators set it to the bare server IP (e.g.
	//      DOMAIN=187.127.156.87). Pre-3.0.30 AutoBootstrap took
	//      that string and produced FromAddr=admin@187.127.156.87.
	//      Postfix rejected every send with 501 5.1.7 Bad sender
	//      address syntax (RFC 5321 §4.1.2 forbids bare IPs in
	//      the email domain — needs the literal-IP `[1.2.3.4]`
	//      form). Net effect: every reset / OTP / notification
	//      mail dead-lettered and the journal filled with the
	//      same line every retry. Fix: new isUsableMailDomain
	//      gate rejects empty / "localhost" / IPv4 / IPv6 /
	//      bracketed-IP / single-label hosts. Resolution chain
	//      is now cfg.Domain → os.Hostname() → skip, with each
	//      step gated by the predicate.
	//
	//      Also heals stale auto-bootstrap docs in mongo: if an
	//      existing panel_mail config has FromAddr whose right-
	//      hand side fails the new predicate AND no operator-
	//      filled credentials exist (Username / Password /
	//      non-localhost Host), AutoBootstrap rewrites it on the
	//      next boot. Operator-owned configs are never touched.
	//
	//   2. Domain.Create swallowed AddRecord failures to stderr
	//      only. The runtime path that wrote the orphan
	//      subdomain rows (`app.thewaapi.com`, `api.lamdainfotech
	//      .thewaapi.com`) silently logged the AddRecord error
	//      and returned 201 to the caller — operator saw "site
	//      created" while DNS was never wired. AddRecord errors
	//      now also write a structured zerolog Error entry so
	//      `journalctl -u serverpanel` surfaces the cause.
	//      Duplicate-record errors are downgraded to debug
	//      because they're harmless.
	//
	//   3. New `bzpanel heal-dns` (alias `repair-dns`) and menu
	//      option 10. Walks every domain row, computes the
	//      correct parent zone via the same longest-suffix
	//      parentZoneOf-style walk the runtime now uses, checks
	//      whether an A record + www CNAME live at the right
	//      relative name, and inserts them when missing.
	//      Idempotent — already-correct records left alone.
	//      Reports `A added N / www added M / scanned X` so the
	//      operator sees the scope. Uses pdnsutil replace-rrset
	//      directly (matching how reconcileRRSet writes from the
	//      service layer) so PowerDNS picks the records up
	//      without needing a service restart, and reloads pdns
	//      once at the end.
	//
	// Live verification: deployed via `bzpanel deploy`, ran
	// `bzpanel heal-dns` against the testing VPS — orphan rows
	// from before v3.0.24 got their A + www CNAME backfilled
	// in one pass, panel mail config replaced admin@<ip> with
	// admin@<hostname>, Postfix accepted MAIL FROM, and a fresh
	// nested-subdomain create
	// (bzptest2.bzptest1.thewaapi.com) ALSO landed its A record
	// at the correct multi-level name with the new audit
	// logging firing in journalctl as expected.
	//
	// 3.0.29 (2026-04-28) — `bzpanel deploy` + `bzpanel rebuild`
	// subcommands close the gap that made every previous patch
	// invisible to users running the panel on a VPS.
	//
	// Diagnostic from the user's session: they reported "bsp not
	// work + login broken" across THREE consecutive patches. SSH
	// probe revealed the root cause — the bzpanel binary on disk
	// was v3.0.2 and the server binary was v3.0.21. Every git push
	// shipped to GitHub, but the auto-deploy GitHub workflow
	// targets a stale VPS_HOST secret on most installs, so the
	// running binaries never advanced. Operators only had a
	// six-step manual rebuild loop with a hardcoded versioned Go
	// path (/opt/go/<ver>/bin/go) — easy to miss, easy to forget.
	// They saw symptoms of every shipped bug because every shipped
	// fix was sitting unused on GitHub.
	//
	// Fix: collapse the rebuild loop into one bzpanel subcommand.
	//
	//   bzpanel rebuild   — re-build server + agent + bzpanel +
	//                       seed from /opt/serverpanel/backend and
	//                       systemctl restart serverpanel.
	//   bzpanel deploy    — git fetch --all + git reset --hard
	//                       origin/<current-branch> against
	//                       /opt/serverpanel, then chain into
	//                       rebuild. `git stash` first so any
	//                       hand-edits are saved, not lost.
	//                       Aliases: update, upgrade.
	//
	// findGoBin walks the canonical install.sh path
	// (/opt/go/<ver>/bin/go), the new stable symlink (3.0.29
	// install.sh creates /opt/go/bin/go), and PATH — so a fresh
	// install Just Works regardless of which Go version landed.
	//
	// install.sh now creates /opt/go/bin/go and /opt/go/bin/gofmt
	// as version-independent symlinks. Re-created on every
	// install.sh run so a Go upgrade refreshes the target.
	//
	// Interactive bsp menu gains options 8 (Deploy from GitHub) and
	// 9 (Rebuild from on-disk source), so an operator who SSH'd
	// in to chase a bug can ship the latest fix and then verify
	// it from the same menu.
	//
	// Live verification: deployed via `bzpanel deploy` on the
	// testing VPS (187.127.156.87), rotated admin password via
	// `bzpanel admin-password`, and confirmed BOTH lowercase
	// (`betazeninfotech@gmail.com`) and mixed-case
	// (`BetazenInfotech@Gmail.com`) login return HTTP 200 with a
	// valid JWT. The 3.0.28 auto-heal also fired on `bzpanel
	// info` — passive recovery confirmed.
	//
	// 3.0.28 (2026-04-28) — `bsp` admin-email + login regression fix.
	//
	// The 3.0.27 patch lowercased the typed login email before the
	// Mongo lookup so case variations would still match a properly-
	// stored row. That uncovered a long-standing latent bug in the
	// `bsp` / `bzpanel` admin CLI: cmdAdminEmail wrote the operator's
	// typed string to users.email VERBATIM at line 240. Pre-3.0.27
	// the bug was hidden because login also matched verbatim — typing
	// the SAME mixed-case at login worked. After 3.0.27, login lowers
	// typed input, so any mixed-case stored email became permanently
	// unloginable.
	//
	// User reproduction:
	//   1. ssh root@panel.example.com
	//   2. bsp → option 1 → New super admin email: Admin@x.com
	//   3. Mongo row lands {email: "Admin@x.com"}
	//   4. Type Admin@x.com (or admin@x.com) at the WHM login form
	//   5. AuthService.LoginWithUA does
	//        loginEmail = ToLower(req.Email) = "admin@x.com"
	//      then bson.M{"email": "admin@x.com"} doesn't match the
	//      mixed-case stored row → "invalid email or password"
	//
	// Fixes in this patch:
	//   * cmdAdminEmail now lowercases + trims newEmail before
	//     validation AND before write. Matches the global invariant
	//     auth_service.go has enforced for years.
	//   * cmdAdminPassword side-effect-heals the row: when the
	//     operator runs `bsp` option 2 to rotate password (the
	//     natural "I can't log in" recovery action), the email
	//     field is also lowered if it was mixed-case. Single
	//     atomic update.
	//   * cmdInfo + interactiveMenu run an idempotent
	//     healAdminEmailCasing pass on entry, so even a read-only
	//     `bsp info` invocation fixes a broken install on the spot
	//     and reports the change inline so the operator understands
	//     why login was failing and that it's now resolved.
	//   * findSuperAdmin's docstring updated to spell out that
	//     casing on the email field doesn't gate the lookup —
	//     role + is_super_admin are stable.
	//
	// 3.0.27 (2026-04-28) — Two related auth-pipeline bugs the user
	// reported as "WHM admin id/password setup login not work" +
	// "email also not to send":
	//
	//   1. Login was case-sensitive on email. Every CREATE/UPDATE
	//      path in the codebase already lowercases the email
	//      (UpdateMe, ForgotPassword, RequestOTP, Resend, …) but
	//      LoginWithUA queried `bson.M{"email": req.Email}` raw.
	//      An admin whose stored email is admin@betazeninfotech.com
	//      who typed Admin@BetazenInfotech.com on the login form
	//      got "invalid email or password" because the typed
	//      string never lowercased on its way to Mongo. The
	//      browser's `type=email` widget preserves case, so the
	//      safe fix lives at the service boundary. LoginWithUA
	//      now does loginEmail := strings.ToLower(strings.TrimSpace
	//      (req.Email)) before the FindOne. Mirrors the
	//      normalisation rule the rest of auth_service.go has
	//      enforced for years. TestLoginEmailNormalisation pins
	//      the rule with seven cases.
	//
	//   2. Mailer auto-bootstrap silently skipped on every fresh
	//      install. config.go defaults DOMAIN to "localhost", and
	//      AutoBootstrap's pre-3.0.27 first line was
	//          if panelDomain == "" || EqualFold(panelDomain, "localhost") { return nil }
	//      Net effect: panel boots → mailer config doc never
	//      created → AuthService.ForgotPassword / RequestOTP fall
	//      into the "mailer disabled" branch and dead-letter the
	//      reset link / OTP code into journalctl. Operators saw
	//      "I clicked Forgot Password but no email arrived".
	//      AutoBootstrap now resolves FromAddr through a fallback
	//      chain: cfg.Domain → os.Hostname() → skip. install.sh
	//      runs `hostnamectl set-hostname <fqdn>` early, so on
	//      every install.sh-provisioned VPS the hostname is a
	//      usable mail domain even when the operator forgot to
	//      export DOMAIN. The local Postfix relay (127.0.0.1:25)
	//      that install.sh provisions accepts mail with a
	//      hostname-based From, so reset/OTP mail flows
	//      end-to-end the moment the panel boots — no
	//      manual SMTP wiring required.
	//
	// 3.0.26 (2026-04-28) — User Panel Email page reaches per-row
	// parity with the WHM Email page. Three actions ported:
	//
	//   * View Details — modal showing email/domain header, quota
	//     usage with a coloured bar, send-limit-per-hour, the
	//     SSL/TLS IMAP/POP3/SMTP cheat-sheet (with non-SSL
	//     collapsible), and created/updated dates. Two pivot
	//     buttons jump straight to Edit Configuration or Mail
	//     Client Setup so the operator doesn't re-find the row.
	//   * Edit Configuration — quota / send-limit / new password.
	//     Empty password leaves the existing one alone (the
	//     backend's UpdateMailbox treats omitted/empty as a no-op).
	//   * Mail Client Setup — read-only IMAP/SMTP cheat-sheet plus
	//     a short Outlook / Thunderbird / Gmail / Apple Mail
	//     how-to. Hardcoded values derived from the mailbox's
	//     domain — no backend call needed.
	//
	// Open Webmail and Delete already existed in the User Panel
	// page; the row icon order now matches WHM byte-for-byte
	// (Eye → Edit → Settings → Send-test → Webmail → Trash) so
	// muscle memory carries over.
	//
	// Backend already exposed the endpoints at /api/v1/cpanel/email/:id
	// (GET / PUT / DELETE) and /email/webmail-token, so this is
	// frontend-only.
	//
	// 3.0.25 (2026-04-28) — Locks in the 3.0.24 subdomain fix with a
	// side-by-side regression test (TestParentZoneOf_BugDivergence)
	// that runs the user's exact input — abc.abc.xyz.qwe.com — through
	// BOTH predicates the old and new code use:
	//
	//   * OLD predicate (queries `domains`, where panel-tracked
	//     subdomain rows live): parent = abc.xyz.qwe.com → A record
	//     name = "abc". That's the bug the user reported verbatim.
	//   * NEW predicate (queries `dns_zones`, the source of truth for
	//     "this domain has its own DNS authority"): parent = qwe.com
	//     → A record name = "abc.abc.xyz". That's the expected
	//     outcome.
	//
	// The test asserts BOTH branches produce their respective
	// outcomes AND that they diverge — so any future change that
	// silently re-points findParentDomain back at the wrong
	// collection (or that flattens the two collections together)
	// trips a clear, named failure instead of regressing to the
	// "label = abc only" symptom in the field.
	//
	// 3.0.24 (2026-04-28) — Subdomain create no longer slices the
	// label down to the first segment when an intermediate panel
	// subdomain happens to share the suffix.
	//
	// User reproduction: panel has qwe.com as a primary domain. An
	// earlier op already created abc.xyz.qwe.com as a subdomain (so a
	// row landed in `domains` for resource counting; no separate
	// dns_zones entry — the A record lives inside qwe.com). User then
	// creates abc.abc.xyz.qwe.com. The pre-3.0.24 findParentDomain
	// queried `domains`, found abc.xyz.qwe.com first (most-specific
	// match wins), computed
	//   subPart = TrimSuffix("abc.abc.xyz.qwe.com", ".abc.xyz.qwe.com")
	//           = "abc"
	// and called dns.AddRecord(zone="abc.xyz.qwe.com", name="abc"),
	// which auto-created an orphan dns_zones row in Mongo and then
	// asked pdnsutil replace-rrset against a zone PowerDNS doesn't
	// own. Net effect: the operator saw "label = abc only" / a
	// failure to actually serve abc.abc.xyz.qwe.com.
	//
	// Fix: findParentDomain now queries dns_zones instead of domains.
	// dns_zones is the source of truth for "this domain has its own
	// DNS authority". An operator-set subdomain that lives only as a
	// record under its parent's zone correctly does NOT count as a
	// parent for any deeper FQDN. A delegated subdomain zone
	// (operator explicitly CreateZone'd it with its own SOA + NS)
	// keeps winning, because most-specific wins is preserved — and
	// landing app.corp.example.com inside corp.example.com is what
	// the delegation requires.
	//
	// Same broken matcher was used by DomainService.Delete and
	// classifyDomainType (preflight); both inherit the fix
	// automatically.
	//
	// Pure parentZoneOf helper extracted from findParentDomain so the
	// most-specific-first iteration is unit-testable without a Mongo
	// round-trip. Seven test cases lock in: user-reported scenario,
	// delegated-subdomain-wins, no-parent, two-label-too-short,
	// trailing-dot-normalisation, lookup-order, empty/whitespace.
	//
	// Server transfer pipeline checked too — it doesn't use
	// findParentDomain (records walk source-server zones via pdnsutil
	// and stay in their declared zone, domain rows are upserted
	// directly into ColDomains), so transfer is unaffected. As a
	// side-benefit, the fix means POST-transfer state where a
	// transferred subdomain row would have re-triggered the bug on
	// the destination is also safe now.
	//
	// 3.0.23 (2026-04-28) — Password generator + show/hide toggle now
	// available on every "set a password" field across both SPAs.
	//
	// Pre-3.0.23 only 3 of 25 password inputs had a Generate button:
	// the WHM and User Panel "Create Database User" forms, plus the
	// User Panel WordPress admin password during install. Operators
	// creating team members, mailboxes, vendors, WP users, HTTP Basic
	// Auth credentials, manual-mode WP DBs, and DB-owner password
	// rotations were typing weak passwords by hand because there was
	// no in-place way to mint a strong one. Worse, the show/hide eye
	// toggle was inconsistent — two pages had it, the other 23 didn't.
	//
	// New shared component @serverpanel/ui ➜ PasswordInput bundles:
	//   * the input (type swaps password ↔ text on toggle)
	//   * an eye / eye-off button to reveal what was typed
	//   * a key-round button that fills the field with a 16-char
	//     cryptographically random password (crypto.getRandomValues
	//     over a 70-char alphabet, no shell-quoting-prone chars) and
	//     auto-reveals so the operator can copy it before submitting
	//
	// generatePassword() is also exported as a plain function for
	// non-component sites that want the same generator without the
	// UI shell.
	//
	// 14 fields gained the generator (every place we MINT a credential
	// — mailbox, team member, vendor, vendor reset, WP admin user,
	// WP user, manual DB password, DB owner rotate, DB-user add,
	// HTTP Basic Auth across both surfaces).
	//
	// 8 external-credential fields (Git PAT in apps/deploy software,
	// SSH/SFTP backup destination, SMTP relay, server-migration
	// source) get the same component with hideGenerator=true: the
	// dice button stays off because generating a random string here
	// would produce one the upstream service rejects, but the show/
	// hide eye toggle still helps when operators paste a long token.
	//
	// Login forms intentionally untouched: no generator on a login
	// password field.
	//
	// 3.0.22 (2026-04-28) — WordPress install pipeline upgrade. Five
	// interlocking fixes for a flow that operators reported as
	// "WordPress not installing properly":
	//
	//   1. Placeholder index.html shadowed index.php after install.
	//      Domain creation drops a default index.html at
	//      /home/<u>/domains/<d>/public_html. nginx + Apache both rank
	//      index.html above index.php, so even a fully successful wp
	//      core install kept serving the placeholder — operators saw
	//      "I clicked Install, the URL still shows the placeholder, so
	//      the install must have failed." InstallWordPress now removes
	//      index.html / index.htm / default.html from the install root
	//      before wp core download runs.
	//
	//   2. wp core download silently ignored --version and --locale.
	//      The install wizard sent both fields (version dropdown,
	//      locale dropdown), but the backend's InstallWordPressRequest
	//      didn't have the JSON tags to receive them. Operators
	//      picking WP 6.4 / hi_IN got the latest English build instead.
	//      Fields are wired through agent.InstallWordPressOptions to
	//      wp-cli's --version and --locale flags.
	//
	//   3. Shell quoting was per-arg ad-hoc — only --dbpass got
	//      single-quoted in the wp config create call, leaving
	//      --dbname / --dbuser / --dbhost open to break when manual
	//      mode supplied a value with shell-interpreted characters.
	//      Same story for wp core install: --title='%s' style
	//      single-quoting broke when the operator's site title or
	//      admin password contained an apostrophe (O'Brien). Every
	//      dynamic value is now POSIX-quoted via shellSingleQuote.
	//
	//   4. wp core install hung up to two minutes waiting on the local
	//      MTA to deliver the "Welcome to WordPress" mail on boxes
	//      without postfix tuning. Added --skip-email; the admin email
	//      still lands in WP options, no welcome mail goes out.
	//
	//   5. mkdir / chown errors were swallowed — a failed mkdir
	//      (parent dir doesn't exist on the unusual /blog subpath
	//      install) made wp core download fail with the generic
	//      "command failed: exit status 1" message instead of a
	//      pointed "create install dir /home/.../public_html/blog
	//      failed: …". Both now propagate.
	//
	//   * Belt-and-braces: RunCommandAsUser now passes -H to sudo so
	//     HOME is reset to the target user's home. wp-cli's
	//     ~/.wp-cli/cache writes need this; on hosts whose sudoers
	//     keeps HOME, wp-cli got EACCES on /root/.wp-cli/cache and
	//     wp core download exited 1 with no obvious cause. -H makes
	//     the behaviour deterministic across every install image.
	//
	//   * Bonus: wp core download gets --force so a re-run after a
	//     half-completed install (no wp-config yet, but partial
	//     wp-includes from the previous attempt) succeeds instead of
	//     bailing with "WordPress files seem to already be present".
	//
	// 3.0.21 (2026-04-28) — RDAP-first WHOIS lookup, fixes missing
	// expiration dates for `.in` (and other modern CC-TLDs whose
	// port-43 whois service is unreliable from this network).
	//
	// Symptom: `.in` rows on the WHM Domains page rendered an empty
	// EXPIRES column even when the domain was perfectly valid.
	// `whois iafoundation.in` from the box returned an empty body —
	// the system whois package's TLD server map either doesn't have
	// a working entry or the registry's port-43 server was rate-
	// limiting / firewalled.
	//
	// Fix: WhoisLookup now tries RDAP (Registration Data Access
	// Protocol, RFC 9224) first. Reads IANA's bootstrap registry
	// at https://data.iana.org/rdap/dns.json (cached in-process for
	// 24 h), routes the domain's TLD to the authoritative RDAP
	// server, GETs <server>/domain/<name>, and parses the JSON for
	// events[?eventAction==expiration|registration].eventDate, the
	// registrar entity's vCard FN, and the nameservers list. Falls
	// back to system whois only when RDAP errors or the TLD isn't
	// on RDAP. RDAP rides 443 (every panel install already has
	// outbound HTTPS), so it sidesteps port-43 firewalls and the
	// ICANN-mandated registry switch to RDAP guarantees coverage
	// for every gTLD plus most modern CC-TLDs including .in / .io /
	// .uk. WhoisResult shape unchanged so the UI / domain-expiry
	// sweep / dashboard read it the same way.
	//
	// 3.0.20 (2026-04-28) — Transfer Databases now writes the panel
	// password into the destination's `databases` row.
	//
	// User reported: post-transfer the WHM Database Connection modal
	// showed Username populated but PASSWORD empty. The
	// Transfer-Databases MySQL upsert ran BEFORE the panel-records
	// sync and put `username` in $setOnInsert WITHOUT `password`,
	// then the panel-records sync's insertDeduped saw the row
	// already existed and skipped it — so the password never
	// landed. The "Open in phpMyAdmin (auto-login)" button then
	// signed a URL with an empty password, which MySQL rejected.
	//
	// Now Transfer-Databases $set the panel-resolved username AND
	// password (the same credentials we just used to issue
	// CreateMySQLUser, sourced from the SOURCE's panel `databases`
	// row via resolvePanelDB). The connection_string is rebuilt
	// with the password embedded so the connection-info modal's
	// CLI command works without copy-pasting from the password
	// field. The destination's row reflects MySQL's actual auth
	// state from the moment Transfer-Databases finishes.
	//
	// 3.0.19 (2026-04-28) — MongoDB creation temporarily disabled +
	// phpMyAdmin auto-login self-heals on transfer.
	//
	// MongoDB removal: install.sh provisions a mongo `serverpanel`
	// user scoped only to its own DB, so createUser on
	// `<vendor>_<name>` fails with "not authorized" and there's no
	// in-panel recovery flow yet. Until the install grows a proper
	// admin-scoped mongo user, the WHM Create Database UI hides
	// MongoDB from the Type dropdown, the backend rejects
	// type=mongodb with a clear "temporarily disabled" message, and
	// the transfer pipeline skips MongoDB DBs (logs that it's
	// disabled, MySQL still transfers normally). Existing MongoDB
	// rows continue to render in the listing for reference. The
	// `bzpanel mongo-bootstrap` CLI escape hatch ships dormant for
	// operators who need it. (b)
	//
	// phpMyAdmin auto-login post-transfer: the self-heal helper
	// `ensurePhpMyAdminInstalled` (called by the transfer pipeline)
	// previously installed phpMyAdmin + nginx but didn't write
	// /etc/phpmyadmin/signon-secret, the dual-server config.inc.php,
	// or /usr/share/phpmyadmin/_signon.php — all three are required
	// for the panel's "Open in phpMyAdmin (auto-login)" button to
	// work. Net effect: clicking the button on a transferred
	// database fell back to /phpmyadmin/'s manual login screen
	// instead of the database structure page. Now the helper writes
	// every piece install.sh would have written, including the
	// HMAC-verifying _signon.php shim. GetPhpMyAdminInfo also
	// re-reads /etc/phpmyadmin/signon-secret on each call, so a
	// panel that started before the secret existed (typical post-
	// transfer state) issues correctly-signed URLs without needing a
	// restart.
	//
	// 3.0.18 (2026-04-28) — Auth-aware mongodump + mongosh `use X`
	// quirk fix.
	//
	//   1. `mongosh --eval 'use X; db.createUser(...)'` does NOT
	//      switch context for the createUser — a long-standing
	//      mongosh quirk that silently sends the op to `test`. Every
	//      mongo agent helper (CreateMongoDatabase / CreateMongoUser
	//      / DeleteMongoUser / UpdateMongoUser*) was using that
	//      pattern, so user accounts the panel claimed it created in
	//      the user's DB actually landed in `test` and connecting
	//      with the printed credentials failed authenticationagainst
	//      the right authSource. Switched every helper to
	//      `db.getSiblingDB(<X>).<op>(...)` so mongosh executes the
	//      operation against the intended DB.
	//
	//   2. agent.RemoteMongoDump used to issue a plain `mongodump
	//      --db <X>` over SSH — but a source mongo with
	//      `authorization: enabled` (the typical production stance)
	//      rejects that with "Command listCollections requires
	//      authentication", producing a 23-byte empty archive that
	//      then fails restore on the destination with "EOF reading
	//      beginning of archive". The new wrapper tries unauthed
	//      first (still fast on dev boxes) then falls back to the
	//      panel's MONGO_URI admin credentials from
	//      /opt/serverpanel/.env, then to caller-supplied per-DB
	//      creds, verifying the archive is non-empty before
	//      declaring success. The Transfer Databases step resolves
	//      the panel's stored mongo user/password by-name from the
	//      source's `databases` collection up-front and threads it
	//      through, so a source whose admin URI has DB-scoped (not
	//      global) listDatabases still gives us a working dump.
	//
	// 3.0.17 (2026-04-28) — Database transfer follow-up: read panel
	// records from SOURCE (not destination) since panel-records sync
	// runs AFTER Transfer Databases; modernize mongorestore flags.
	//
	// E2E test on v3.0.16 caught two remaining defects:
	//
	//   1. resolvePanelDB (and recreateAccessHostGrants) read from the
	//      destination's mongo `databases` / `db_access_hosts` to find
	//      operator-set credentials — but the panel-records sync that
	//      populates those collections runs AFTER Transfer Databases
	//      in the orchestration. Net effect: the destination collection
	//      was empty when looked up, panelPass came back "", and the
	//      MySQL/MongoDB users got created with random passwords (the
	//      autologin failure mode 3.0.16 was meant to fix). Now we
	//      RemoteMongoExport from the SOURCE directly, same trick the
	//      panel-records sync uses, so we have credentials available
	//      the moment we need them.
	//
	//   2. agent.RestoreMongoDB used --db / --collection which mongo
	//      tools 100.7+ deprecate and exit non-zero on. Switched to
	//      --nsInclude=*.* with --nsFrom/--nsTo for explicit
	//      database mapping. mongorestore now actually applies the
	//      dump instead of bailing on the deprecation warning.
	//
	// 3.0.16 (2026-04-28) — Database transfer: MongoDB now actually
	// arrives, MySQL autologin works post-transfer, and remote-IP
	// allowlists carry over verbatim.
	//
	// Five interlocking bugs:
	//
	//   1. expandLinuxUserSelection had a MySQL prefix-match block but
	//      no MongoDB equivalent — when the operator picked a Linux user
	//      and didn't manually whitelist mongo DBs, the transfer-databases
	//      step iterated `discovered.Databases` directly. On a stale-cache
	//      run where `discovered` was nil, MongoDB was silently skipped.
	//      MongoDB DBs are now auto-populated by the same `<user>_<…>`
	//      prefix match the MySQL block uses.
	//
	//   2. The MySQL transfer block created destination users with
	//      `generateRandomPassword(16)` instead of the password stored
	//      on the panel's databases row — phpMyAdmin auto-login then
	//      tried the panel's password against MySQL's actual auth
	//      string, which was different, and silently failed. Now we
	//      look up the destination's panel `databases` row (populated
	//      by the panel-records sync that runs FIRST) and pass that
	//      password into agent.CreateMySQLUser so the panel's record
	//      and MySQL's reality stay in lock-step.
	//
	//   3. The MongoDB transfer block did mongorestore but never
	//      created an actual MongoDB user on the destination, so the
	//      panel showed a row but every connect attempt got
	//      AuthenticationFailed. Now we agent.CreateMongoUser using
	//      the panel-stored password right after RestoreMongoDB.
	//
	//   4. db_access_hosts (per-database remote-IP allowlist) was not
	//      synced at all — the destination's Database page showed zero
	//      allowed hosts even when the source had several. New
	//      syncDBAccessHosts walks the destination's databases, joins
	//      to the source by (db_name, type) to recover the source's
	//      database_id, then re-inserts every db_access_hosts row with
	//      the destination's database_id.
	//
	//   5. The MySQL GRANT rows that an AddAccessHost issues live in
	//      mysql.user / mysql.db — they don't transfer with mongorestore
	//      or with the panel-records sync. New recreateAccessHostGrants
	//      reads the destination's just-synced db_access_hosts and
	//      re-issues each GRANT via agent.CreateMySQLUserWithRole, so
	//      external apps connecting from a previously-allowed IP
	//      reach the destination's mysqld instead of getting "ERROR
	//      1130 (HY000): Host is not allowed to connect".
	//
	// 3.0.15 (2026-04-28) — Transfer DNS import preserves third-party
	// records. Two bugs the migration pipeline hid:
	//
	//   1. The import loop's `if recType == "SOA" || recType == "NS"
	//      { continue }` skipped EVERY NS record, including subdomain
	//      delegations (e.g. `app NS ns1.thirdparty.com`) that an
	//      operator had deliberately configured on the source. After
	//      transfer the destination zone served strictly less DNS
	//      data than the source — the user noticed when their
	//      `app NS …` row didn't appear post-migration. Now we skip
	//      SOA always (one per zone) and skip ONLY the apex NS set
	//      (`@ NS dns1…`) — those belong to the destination panel.
	//      Subdomain NS rows transfer verbatim.
	//
	//   2. When SOA-based source-IP detection failed (oldIP empty),
	//      the A-record rewrite branch wiped EVERY A value to destIP
	//      — which silently destroyed third-party A values that were
	//      never the source IP to begin with. Now we only rewrite
	//      when oldIP is known AND the value exactly matches. A
	//      third-party value (8.8.8.8, an external API host, …)
	//      lands on the destination unchanged.
	//
	// 3.0.14 (2026-04-28) — DNS Zone Records page type-chip filter
	// hardened. User reported clicking the NS chip but seeing TXT/MX
	// rows in the listing. The filter compared `r.type` to the
	// upper-cased chip label by raw string equality, so any record
	// that landed in Mongo with a lower-case / whitespace-padded type
	// (transferred zone, hand-patched migration row) silently failed
	// the match and rendered through. filteredRecords + counts both
	// now trim+upper-case both sides so `r.type === "ns"` increments
	// the NS chip count AND survives the NS filter. Same UX cPanel
	// exposes for record-type chips.
	//
	// 3.0.13 (2026-04-28) — DNS rrset TTL unified across siblings.
	// DNS protocol (RFC 2181 §5.2) stores TTL once per rrset, so two
	// A values at the same name share one TTL whether the panel
	// records them that way or not. The previous reconcile picked the
	// min TTL and wrote that to pdns but left each Mongo row at its
	// original TTL, so the WHM listing would show `60s` and `3600s`
	// rows for the same rrset while pdns served everything at 60s —
	// what the operator saw didn't match what resolvers got.
	//
	// reconcileRRSet now picks the most-recently-updated sibling's
	// TTL (last-write-wins, matching operator intent — when you edit
	// one row's TTL you mean the whole rrset), propagates that TTL
	// across every sibling Mongo row, and writes the unified value to
	// pdns. Falls back to min, then to the type default, when no
	// sibling has a useful UpdatedAt to disambiguate.
	//
	// 3.0.12 (2026-04-27) — DNS delete now reaches every name-shape
	// row for the same logical record, fixing the "delete then it
	// reappears" loop on zones whose Mongo state had legacy non-
	// canonical name rows from pre-3.0.11 code paths.
	//
	// Two changes pushing the canonicalization deeper:
	//   * reconcileRRSet normalizes the lookup name and pulls siblings
	//     by all three shapes via $in, so pdnsutil always gets the
	//     relative form (no more `ns1.zone.com.zone.com.` double-
	//     suffix on rrset writes).
	//   * DeleteRecord wipes every Mongo row whose name canonicalizes
	//     to the same relative label AND has the same type+value, not
	//     just the targeted ObjectID. Without this, a delete on the
	//     visible row left a legacy `ns1.zone.com` row behind; the
	//     next ListRecords call's heal-on-read pass saw pdns still
	//     serving and re-inserted a fresh row.
	//
	// 3.0.11 (2026-04-27) — DNS record names canonicalized to zone-
	// relative form on every Add/Update/Delete entry point, fixing the
	// "already exists" toast when an operator types ns1.zone.com. (or
	// ns1.zone.com) in the WHM form. Three failure modes the previous
	// build allowed:
	//   1. Three Mongo rows (`ns1`, `ns1.zone.com`, `ns1.zone.com.`)
	//      for the same logical record — dup check used a raw string
	//      match, so each shape passed.
	//   2. PowerDNS double-suffix corruption: pdnsutil add-record
	//      treats NAME as relative-to-zone, so passing the FQDN
	//      shape produced `ns1.zone.com.zone.com`.
	//   3. Edit by FQDN landing a parallel row instead of editing the
	//      existing relative-named row.
	// New normalizeRecordName helper strips trailing dots, collapses
	// the apex (zone-name and `@` both → `@`), and trims the zone
	// suffix to the relative label. Called at the head of AddRecord,
	// UpdateRecord, BulkAddRecords (via AddRecord), and the
	// UpdateRecordByNameType / DeleteRecordByNameType fallbacks.
	//
	// ReconcileZone now also rewrites pre-existing Mongo rows to the
	// canonical name BEFORE dedup, and walks pdns to drop any
	// `.zone.zone` doubled-suffix rrsets — single click heals every
	// shape inconsistency a 3.0.10-and-older zone may have collected.
	//
	// 3.0.10 (2026-04-27) — Database Connection modal advertises the
	// externally-reachable host instead of "localhost". Each db row is
	// still stored with Host="localhost" because that's what the panel
	// itself connects through; only the GetConnectionInfo response —
	// the one rendered in the modal and copied into mongosh / Compass
	// / mysql CLI — is rewritten. Resolution order per type:
	// MONGO_PUBLIC_HOST / MYSQL_PUBLIC_HOST env override (set this to a
	// friendly DNS name like mongo.example.com when one exists) →
	// SERVER_IP (auto-detected) → stored Host (legacy fallback). The
	// connection string + CLI command are rebuilt against the resolved
	// host so the three displayed fields stay consistent.
	//
	// 3.0.9 (2026-04-27) — Transfer IP repoint preserves third-party
	// values. The repointSourceDNSToDestination shell script used
	// `pdnsutil replace-rrset` with a single dst-IP value to swap A
	// records still pointing at the source IP, but replace-rrset
	// rewrites the WHOLE rrset, so any third-party A values sharing
	// the same name (multi-value rrset for redundancy/failover) were
	// silently wiped along with the source IP. Same blast radius for
	// SPF TXT — the rewrite clobbered any non-SPF TXT records at the
	// apex (Google verification, ownership tokens, etc.). The script
	// now reads the existing rrset values, edits only the source-IP
	// matches in-place (and only the v=spf1 token in the SPF line),
	// then calls replace-rrset with the FULL post-edit list. Third-
	// party values land on the destination unchanged.
	//
	// 3.0.8 (2026-04-27) — DNS list/edit/delete: heal records that
	// existed only in PowerDNS without a Mongo backing. The 3.0.7 fix
	// closed the multi-value-rrset delete bug; 3.0.8 closes the
	// "edit/delete returns 'record not found'" follow-up where the
	// frontend got `record.id = "000000000000000000000000"` (zero
	// ObjectID) and sent it back to the backend, which couldn't decode
	// it. Three changes:
	//
	//   * ListRecords now matches PowerDNS↔Mongo via a normalized key
	//     (TXT with-or-without surrounding quotes, MX with-or-without
	//     priority prefix, etc.) so type-quirky records get their
	//     real Mongo IDs in the response.
	//   * Records that genuinely have no Mongo backing get one inserted
	//     during the list pass (heal-on-read). Subsequent edits/
	//     deletes work via real IDs.
	//   * Backend Update/Delete handlers fall back to a name+type+
	//     value lookup when the URL :id can't be decoded — so a stale
	//     browser tab that loaded the zone BEFORE the heal still works.
	//   * Frontend treats the all-zeros ObjectID as a sentinel and
	//     routes through the fallback path, carrying `existing_value`
	//     so the backend disambiguates inside multi-value rrsets.
	//
	// 3.0.7 (2026-04-24) — DNS records: stop dropping multi-value
	// rrsets on delete + block exact duplicates on add. The old code
	// path called `pdnsutil delete-rrset` for every single-row delete,
	// which wipes the ENTIRE rrset (every value sharing that name+type)
	// at once — so deleting one of two `ns1 A` rows orphaned the
	// surviving sibling in PowerDNS, and the next delete failed with
	// "record not found" because pdns no longer had the rrset. Add
	// allowed exact duplicates (same name+type+value) into Mongo even
	// though pdns can't represent them, so the panel showed a fiction.
	//
	// Now Mongo is the source of truth; PowerDNS is the projection. New
	// reconcileRRSet helper rewrites a single rrset via
	// `pdnsutil replace-rrset` from whatever rows survive in Mongo,
	// using the min TTL across siblings (DNS protocol stores TTL per
	// rrset, not per value). Add/Update/Delete each call it after their
	// Mongo write. Add rejects same name+type+value duplicates up-front
	// with a clear error. Update catches "edit collapses to an existing
	// duplicate" before writing. Delete is now idempotent on already-
	// gone rrsets.
	//
	// New POST /api/v1/whm/dns/zones/:domain/reconcile heals existing
	// drift in one click — collapses duplicate Mongo rows and replays
	// every rrset, returning a count report. Use it on any zone the
	// 3.0.6-and-older code corrupted.
	//
	// 3.0.6 (2026-04-24) — WHM Create Database button no longer
	// requires the optional Domain field. The submit gate was
	// `creating || !form.domain` even though Domain is labelled
	// "(optional)" and only tags the db for the dashboard's per-
	// domain grouping (no impact on prefix or usage). Operators who
	// picked a vendor + filled name/user/password were stuck staring
	// at a dimmed button. Gate now matches cpanel: `disabled={creating}`,
	// and handleCreate already toasts on missing required fields
	// (db_name, username, password, vendor-or-domain).
	//
	// 3.0.5 (2026-04-24) — Edit Service modal Domains UI parity with
	// Add Service. The 3.0.4 first cut shipped a plain text input for
	// primary and a vertical row list for aliases — visually different
	// from the Add modal's PrimaryDomainSelect dropdown + chip-style
	// alias picker. Both modals now use the same components so the
	// operator sees a registered-domain dropdown (+ DnsHint) on edit.
	// Behaviour unchanged: the PUT still carries primary_domain +
	// alias_domains and the backend reconciles vhost + cert in one
	// round trip.
	//
	// 3.0.4 (2026-04-24) — Edit Service modal gains a Domains section
	// (primary domain + alias add/remove/edit). Backend: UpdateService
	// now accepts primary_domain and alias_domains; primary rename
	// unlinks the old vhost file and runs reconcile on the new primary
	// (SAN cert reissued via --expand under the new --cert-name);
	// alias_domains replaces the entire list in one shot. Aliases that
	// collide with the new primary are dropped silently. The dedicated
	// AddAlias / RemoveAlias endpoints stay for incremental tweaks
	// from elsewhere.
	//
	// 3.0.3 (2026-04-24) — RemoveAlias vhost bug fix. Dropping an alias
	// from a project service left the removed domain in server_name
	// because reconcileVhostFor unioned aliases from the DB's sibling
	// rows *before* the caller's own row was updated — the removed
	// alias quietly came back through the sibling walk. Alias list is
	// now persisted BEFORE reconcile (same ordering RemoveService
	// already used). AddAlias gets the same ordering for symmetry.
	// Stale "skipServiceID" docstring removed.
	//
	// 3.0.2 (2026-04-24) — Deploy Software multi-domain for every role
	// + transfer recovery preserves aliases. The "Alias domains" input
	// now renders for backend/fullstack/worker services (previously
	// gated to frontend/static) — one service, one port, any number
	// of domains on a shared nginx vhost + SAN cert. The server-to-
	// server transfer pipeline's recoverProjectService / heal paths
	// now use CreateProjectVhost + IssueLetsEncryptMulti instead of
	// the single-domain CreateReverseProxy, closing a silent-drop bug
	// where migrated services with aliases landed as server_name
	// primary-only on the destination (aliases survived in Mongo but
	// were missing from nginx and the Let's Encrypt cert).
	//
	// 3.0.1 (2026-04-24) — OTP magic-link cross-browser handoff: the
	// originating browser polls for approval and auto-completes when
	// the emailed URL is clicked from another browser (e.g. your
	// mailbox open in Browser B while you're signing in from
	// Browser A). The clicking browser never gets a session; the
	// binding-cookie gate still blocks forwarded-link takeovers.
	// Also removes the legacy binding_hash="" carveout now that any
	// in-flight OTPs from 3.0.0 have expired.
	// 3.1.2 (2026-05-01) — Final server-transfer secrets sweep.
	//
	// Two gaps left after 3.1.1's re-encryption pass:
	//
	//   - Legacy platform notification webhooks (the admin/webhooks
	//     surface that pre-dated the per-tenant webhook_endpoints
	//     collection) had plaintext HMAC secrets that the migration
	//     never carried across — Slack / on-call alerts went silent
	//     post-cutover until the operator manually recreated each.
	//     Now synced 1:1 (plaintext survives any APP_ENCRYPTION_KEY
	//     change so no re-encryption needed) plus a pass for the
	//     notification_settings singleton.
	//   - Migrated tenant users (vendors + their team) carried
	//     refresh_token / failed_logins / locked_until / reset_token_*
	//     state from source. Refresh tokens were minted under the
	//     SOURCE's JWT_SECRET so they wouldn't validate anyway, but
	//     copying them across leaks "session presence" and allowed a
	//     stale lockout counter to lock a freshly-migrated user out
	//     of the destination. These fields are now stripped at insert
	//     time, mirroring the wipe the owner row already received.
	//
	// 3.1.1 (2026-05-01) — Server transfer now re-encrypts every AES-GCM
	// secret under the destination's APP_ENCRYPTION_KEY instead of
	// dropping it for the operator to rotate by hand.
	//
	// Pre-3.1.1 the SMTP relay password was the only secret carried
	// across; webhook signing secrets and Deploy Software GitHub PATs
	// landed as ciphertext the local key couldn't decrypt, silently
	// breaking every outbound webhook + auto-deploy after cutover.
	//
	// Now: a single SSH grep against /opt/serverpanel/.env on source
	// fetches APP_ENCRYPTION_KEY (cached for the run), and three sync
	// paths (panel_mail / webhook_endpoints / projects) decrypt under
	// the source key and re-encrypt under the destination's. On
	// success webhooks land active and projects keep their PATs;
	// on decrypt failure the cipher is dropped (not silently
	// preserved as garbage) and the operator gets a clear "rotate /
	// re-enter" hint in the transfer log.
	//
	// 3.1.0 (2026-04-30) — Developer surface: API tokens + outbound webhooks.
	//
	// New /api/v1/external/* programmatic API authenticates with btz_*
	// tokens; vendors and the platform owner can mint scoped tokens
	// (domain / email / ssl / deploy:link / webhook:manage) and subscribe
	// outbound webhooks for events like domain.created / ssl.issued /
	// deploy.linked. WHM-issued tokens may be pinned to a vendor at
	// creation so a leaked token can't escape that tenant.
	//
	// Server-transfer pipeline carries api_tokens 1:1 (bcrypt'd secrets
	// keep working) and migrates webhook_endpoints inactive — the new
	// box can't decrypt the source's signing secret blobs, so the
	// operator clicks Rotate to mint fresh ones under the destination's
	// APP_ENCRYPTION_KEY without losing the URL / event subscriptions.
	// 3.1.61 (2026-05-30) — `www.<d>` + `cname.<d>` coverage for App
	// auto-SSL + post-migration project services, plus webmail-SSO
	// re-encryption so mail "Open" keeps working after a server
	// transfer.
	//
	// Three gaps closed:
	//
	//   1. ensureSSLForApp requested a cert covering only
	//      [<d>, www.<d>] even though every App vhost template
	//      (reverseProxyTemplate / reverseProxySSLTemplate /
	//      CreateStaticVhost / CreateStaticVhostWithSSL) lists
	//      `server_name <d> www.<d> cname.<d>;` — so the nginx
	//      :443 block claimed the `cname.<d>` listener but the
	//      cert SAN list didn't cover it, and browsers visiting
	//      `https://cname.<d>` got a name-mismatch handshake even
	//      though the page eventually loaded. Now the cert
	//      request + the persisted SSLCertificate.Domains row
	//      both include `cname.<d>`, matching what
	//      DomainService.Create already does for PHP-FPM domains.
	//
	//   2. buildRecoveryVhostSpec (used by the migration recovery
	//      path tryStartSyncedProjects → recoverProjectService)
	//      copied svc.AliasDomains verbatim. The normal create
	//      path's buildMergedVhostSpec auto-inflates the alias
	//      set with `www.<primary>` + `cname.<primary>` AND
	//      `www.<alias>` + `cname.<alias>` for every linked
	//      alias (project_helpers.go, since 3.1.11 + 3.1.31).
	//      Without the same inflation in recovery, transferred
	//      Deploy-Software services landed on the destination
	//      with nginx `server_name <primary>;` only — `https://
	//      www.<primary>` returned 404 from the panel catch-all
	//      (the exact symptom the user flagged for "server
	//      migration time"). Extracted the rule into a single
	//      package-private helper `expandImplicitAliases(primary,
	//      aliases)` so both call paths produce the same nginx
	//      server_name + LE SAN list. The certbot call in
	//      recoverProjectService also switched from
	//      svc.AliasDomains to spec.Aliases so the SSL coverage
	//      matches what nginx serves.
	//
	//   3. Mailbox sync copied `encrypted_pass` verbatim during
	//      panel-records migration. That blob is AES-GCM-sealed
	//      under the SOURCE's JWT_SECRET — destination's
	//      GenerateWebmailToken can't decrypt it, so the
	//      Email-page "Open in Webmail" arrow handed Roundcube
	//      garbage and produced the generic "Server Error:
	//      Internal error occurred" toast. New
	//      reencryptSyncedMailboxes pass mirrors the
	//      panel_mail.password_cipher re-encryption already in
	//      the same file (~line 2249): grep source's
	//      /opt/serverpanel/.env for JWT_SECRET, call
	//      EmailService.ReencryptForTransfer (which already
	//      existed but was never invoked) for each mailbox, and
	//      `$unset` the field when decrypt fails so the panel
	//      doesn't keep handing garbage to webmail. IMAP / SMTP
	//      login itself was already migration-safe because
	//      /etc/dovecot/users keys off the portable
	//      SHA512-CRYPT `password` hash, not encrypted_pass.
	//
	// No DB migration needed; existing data is healed by running
	// `bzpanel heal-www` (regenerates vhosts + reissues certs with
	// the inflated SAN list) and `bzpanel heal-dns` (backfills
	// any subdomain rows whose www CNAME never landed in pdns).
	// 3.1.62 (2026-05-31) — Mail receive + SSO survive a server
	// migration: Sieve `vnd.dovecot.pipe` extension actually
	// loaded, migrated maildirs chowned to vmail:vmail, and a
	// one-shot heal for SSO ciphertexts the source's JWT_SECRET
	// can't decrypt.
	//
	// Three independent gaps, all dropped on the floor by the
	// transfer pipeline up to 3.1.61, all surfaced together
	// post-cutover as "email not receiving" + "webmail auto-login
	// not working" (the bipvt.in / domain@betazeninfotech.com
	// flow flagged by a live install):
	//
	//   1. sieve_install.go's dovecot conf snippet enabled
	//      `+vnd.dovecot.pipe` in sieve_extensions but never
	//      loaded the plugin that provides it. The plugin .so
	//      ships with `dovecot-sieve` on Ubuntu 24.04
	//      (lib90_sieve_extprograms_plugin.so) but Dovecot only
	//      activates it when `sieve_plugins = sieve_extprograms`
	//      is present in the same plugin {} block. Without that
	//      line, every inbound delivery hit the after.d hook,
	//      Pigeonhole compile failed with "unknown Sieve
	//      capability vnd.dovecot.pipe", Dovecot LMTP returned
	//      451 4.2.0, and Postfix deferred. Mail piled up
	//      silently — operator only noticed when a customer
	//      mentioned "I'm not getting your replies." Added the
	//      one missing line; sievec now compiles the after.d
	//      script cleanly and webhook firing works as designed.
	//
	//   2. RebuildMailboxMaps wrote /etc/dovecot/users +
	//      virtual_mailbox_maps correctly post-transfer but
	//      never touched the maildir tree's filesystem
	//      ownership. The destination's tarball-extract step
	//      restored files as the SOURCE's uid:gid; on a server
	//      where the destination's hosting user got a different
	//      uid (the normal case — fresh installs allocate uids
	//      in order), the entire maildir ended up owned by the
	//      destination's <user>:<user> (matching uid happenstance)
	//      and Dovecot LMTP (which runs as vmail:vmail) couldn't
	//      write to <maildir>/tmp/. Every inbound delivery
	//      failed with "open(...tmp/...) failed: Permission
	//      denied". Now a `repairMaildirOwnership` pass runs at
	//      the tail of RebuildMailboxMaps: one
	//      `chown -R vmail:vmail /home/<u>/mail/` per unique
	//      hosting user (deduplicated via a set so a 12-domain
	//      vendor runs 1 chown not 12), plus chgrp vmail +
	//      chmod g+x on the parent /home/<u>/ for the traversal
	//      bit Dovecot needs to descend into the tree.
	//      Idempotent — repeated runs after the first are
	//      metadata-only walks. Same code path is reachable via
	//      `bzpanel heal-mailboxes` (existing) and a new
	//      `bzpanel heal-mail-perms` alias for operator
	//      discoverability.
	//
	//   3. encrypted_pass blobs that the v3.1.61
	//      reencryptSyncedMailboxes pass would have re-keyed
	//      under the destination's JWT_SECRET are stranded on
	//      every install that migrated BEFORE 3.1.61 deployed.
	//      The panel's "Open in Webmail" handler decrypts the
	//      stale blob with the destination's secret, gets
	//      garbage bytes back, hands them to Roundcube as the
	//      mailbox password, and the user sees "Server Error:
	//      Internal error occurred" with a re-rendered login
	//      form. New EmailService.HealStaleSSOEncryption walks
	//      every mailbox, attempts a decrypt with the current
	//      JWT_SECRET, and $unsets the column for any row where
	//      decrypt fails (so the panel UI surfaces a clean "Set
	//      password to enable SSO" CTA matching the never-had-
	//      SSO case). Refuses to clear when JWT_SECRET is empty
	//      so a misconfigured destination doesn't silently nuke
	//      the column for the entire install. Exposed via
	//      `bzpanel heal-mail-sso`; IMAP/SMTP login is untouched
	//      throughout (the portable SHA512-CRYPT hash on the
	//      password field is what those use).
	//
	// No DB migration needed. Operator post-3.1.62 deploy:
	//   bzpanel heal-mailboxes   # picks up the chown fix
	//   bzpanel heal-mail-sso    # one-shot, idempotent
	//
	// Future migrations: the sieve fix is in the rendered conf
	// every fresh install will write; the chown is part of every
	// RebuildMailboxMaps call which the transfer pipeline already
	// invokes post-sync; and the SSO re-encryption pass already
	// ships in 3.1.61.
	// 3.1.63 (2026-05-31) — Deploy-Software GitHub webhook
	// survives a server migration: repo-URL fallback when the
	// route's :project_id no longer exists, and the slow git
	// pull moved off the request path so GitHub doesn't time out.
	//
	// Two bugs the user surfaced on the MongoDB-Panel project
	// post-migration, in the same delivery sequence:
	//
	//   1. Source's webhook URL embedded the SOURCE project's
	//      ObjectID. The transfer pipeline re-mints every
	//      project's _id during sync (idMap in
	//      transfer_panel_records.go) so the destination has a
	//      DIFFERENT id for the same project + same git_repo_url.
	//      GitHub's webhook URL — once configured on the repo —
	//      never changes, so post-cutover every delivery hit a
	//      "project not found" route and the redeploy never ran.
	//      Pre-3.1.63 the handler returned 200 with
	//      {"ignored":"project not found","success":false} so
	//      GitHub showed the delivery as succeeded (HTTP 2xx)
	//      AND nothing redeployed AND the operator's
	//      last_webhook_at never advanced — the diagnostic
	//      experience was uniquely bad.
	//
	//      New resolveProjectForWebhook falls back to a repo-URL
	//      match when the id lookup misses: extracts
	//      Repository.CloneURL / SSHURL / HTMLURL / FullName
	//      from the GitHub payload, canonicalises every shape
	//      (https/.git/credentials/SSH) to a single
	//      "host/owner/repo" form via canonicaliseRepoURLs, and
	//      matches against every Project.GitRepoURL on the box.
	//      Returns the matching project; refuses to pick when
	//      multiple projects share the same repo (rare — two
	//      deploy targets, same source — but possible). Same
	//      callable surface for the App webhook path is a
	//      future-3.1.64 follow-up; for now App webhooks use
	//      the per-app WebhookID hex which doesn't change
	//      across migrations (it's already a stable token,
	//      not the ObjectID).
	//
	//   2. HandleWebhook ran inPlaceSync (project-level
	//      git pull) synchronously before returning to GitHub.
	//      A 5-second pull on a slow upstream blew past
	//      GitHub's 10-second webhook timeout, GitHub closed
	//      the TCP connection mid-write (nginx logs status
	//      499, body 0), the delivery showed as "Failed" in
	//      the GitHub UI, AND GitHub retried on a backoff
	//      curve — which queued duplicate deploys when the
	//      retry succeeded. The App webhook handler
	//      (handlers/webhook_handler.go) already fire-and-
	//      forgets the redeploy for the same reason; this
	//      brings the project path into line via a new
	//      runProjectPullAndEnqueue goroutine that captures
	//      its own background context (so request cancellation
	//      on the inbound webhook doesn't kill the pull
	//      halfway). Per-row state — last_commit_sha,
	//      last_webhook_at — stamps on the same Mongo cadence
	//      it did before so the WHM "Deploy Software" page's
	//      live progress UI isn't affected.
	//
	// No DB migration needed; the new fallback is purely
	// destination-side decode logic + a Find on Projects. The
	// operator's stale GitHub webhook URL "just works" after
	// the v3.1.63 deploy lands — no need to log into GitHub
	// and rewrite Payload URL on every migrated repo. Updating
	// to the new (destination's) URL is still encouraged for
	// hygiene; both URLs route to the same project after the
	// fix.
	// 3.1.64 (2026-05-31) — Operator-facing rotate controls for
	// the Deploy-Software project webhook + clearer post-action
	// notifications.
	//
	// New: POST /projects/:id/regenerate-webhook-secret mints a
	// fresh 32-byte hex HMAC secret, persists it, and returns the
	// plaintext value in the response body so the WHM + cPanel
	// Deploy-Software project drawer can render a one-click
	// rotate. Pre-3.1.64 the only way to rotate a leaked or
	// migrated secret was to edit Mongo directly — which left
	// the webhook URL valid, the panel-side verification valid,
	// and GitHub's signature header still computed with the OLD
	// secret (no operator-discoverable surface for "your secret
	// just leaked, rotate it").
	//
	// UI:
	//   • Two-click confirm so a single misclick can't kill a
	//     working webhook — first click swaps the button into a
	//     5-second amber "Confirm" affordance, second click fires.
	//     Outside the 5s window state resets and the next click
	//     starts fresh.
	//   • On success, the new secret is auto-copied to clipboard
	//     AND surfaced in a 30-second persistent toast with the
	//     value rendered, a Copy button, an Open-GitHub-webhooks
	//     deep-link (for git_repo_url that starts with
	//     https://github.com/), and a Dismiss button. The toast
	//     spells out "old secret is gone — GitHub deliveries
	//     will fail signature verification until you update the
	//     webhook's Secret field" so the operator knows the
	//     follow-up step isn't optional.
	//
	// Tangential: the existing PAT-rotate toast was a one-word
	// "PAT rotated" that left operators wondering whether
	// webhook deliveries still worked, whether they had to
	// re-test the next deploy, etc. Now it spells out exactly
	// what changed (clone/pull token) AND what didn't (webhook
	// URL + secret unchanged) AND offers a one-click "Run test
	// deploy" CTA so the operator can verify the new token
	// clones cleanly without leaving the page. Mirrored to the
	// cPanel surface so vendors get the same UX.
	//
	// No DB migration; webhook_secret has always been a plain
	// string field on the project document — RegenerateWebhook
	// Secret is just a fresh value written into the same column.
	// 3.1.65 (2026-05-31) — Two migration smoke-test follow-ups:
	// TXT records actually land in PowerDNS post-rehydrate, and
	// the v3.1.62 sieve_plugins conf rolls out without needing
	// a fresh mailbox create.
	//
	// Both surfaced when smoke-testing the migration pipeline
	// against the user's live install:
	//
	//   1. RebuildPowerDNSFromMongo emitted TXT values verbatim
	//      to `pdnsutil replace-rrset` — bare
	//      `v=spf1 ip4:1.2.3.4 ~all`. pdnsutil's replace-rrset
	//      (unlike add-record) is strict: it rejects unquoted
	//      TXT data with "Data field in DNS should start with
	//      quote". Every SPF / DKIM / DMARC TXT row on a
	//      transferred zone landed in Mongo correctly but
	//      silently dropped at the pdnsutil step — the
	//      per-zone warn log fired ("replace-rrset failed") but
	//      the aggregate summary still reported `failed:0`
	//      because the counter was never incremented, giving
	//      the operator a false "all clean" signal. Now TXT
	//      values are wrapped in `"..."` (escaping any embedded
	//      quotes for DKIM's `p="..."` shape) AND res.Failed
	//      increments on every replace-rrset error so the
	//      summary's `failed` column matches the per-zone
	//      logs.
	//
	//   2. EnsureMailHookInstalled (which writes
	//      /etc/dovecot/conf.d/95-betazen-sieve.conf with the
	//      v3.1.62 `sieve_plugins = sieve_extprograms` line)
	//      only fired from CreateMailbox's post-success
	//      goroutine. An install upgraded to v3.1.62+ that
	//      didn't subsequently create a fresh mailbox kept its
	//      pre-3.1.62 conf forever — every inbound delivery
	//      hit the after.d hook, Sieve compile failed
	//      ("unknown Sieve capability vnd.dovecot.pipe"),
	//      Dovecot LMTP returned 451, Postfix deferred.
	//      RunAllRehydrates now calls EnsureMailHookInstalled
	//      after the mailbox + forwarder map rebuild, so any
	//      install that ever runs `bzpanel heal-after-transfer`
	//      OR the transfer panel-records sync gets the new
	//      conf immediately. Errors are swallowed so a
	//      webhook-helper failure doesn't abort the rest of
	//      the rehydrate (DNS, MySQL, FTP, WordPress).
	//
	// No DB migration; both fixes are pure code paths run by
	// the existing rehydrate orchestrator.
	// 3.1.66 (2026-05-31) — Deploy-Software webhook actually
	// looks like it worked: deployments finalize as "success"
	// instead of "running", and the per-deployment commit_sha
	// stops landing empty.
	//
	// Two long-standing bugs the user surfaced when staring at
	// the Restro Dev project drawer post-push, both in
	// project_service.go's runDeploy:
	//
	//   1. The happy-path finalize at end of runDeploy passed
	//      status="running" instead of "success". Every deploy
	//      that completed cleanly stayed at status="running"
	//      forever in project_deployments + on the project_
	//      services row — 796 rows on the user's install. The
	//      WHM Deploy-Software activity list rendered finished
	//      deploys with the in-progress spinner indefinitely
	//      (the frontend has a fallback at line 2978 of
	//      DeploySoftwarePage.tsx that treats
	//      `status==="running" && finished_at!=nil` as success,
	//      but the success-count badge and per-row color all
	//      keyed off raw status and showed wrong). Now
	//      finalize("success", "", commit) — matching the
	//      string the frontend's positive-path renderer
	//      expects at DeploySoftwarePage.tsx:2770.
	//
	//   2. `git -C gitOpsDir rev-parse HEAD` (used to capture
	//      the commit_sha on the deployment row) ran as root
	//      against a repo owned by the project's hosting
	//      linux user. git 2.35+ refuses with "fatal: detected
	//      dubious ownership in repository" when uid doesn't
	//      match — confirmed `exit 128` on the user's box.
	//      Every deploy left commit_sha="" on the
	//      project_deployments row, even though the SERVICE's
	//      last_commit_sha got set correctly via
	//      runProjectPullAndEnqueue's UpdateMany (which masked
	//      the bug — services looked right, only the per-
	//      deploy record was missing). Added the same
	//      `-c safe.directory=<dir>` prefix the inPlaceSync
	//      path's safeArgs helper has used since v3.0.31.
	//
	// New CLI: `bzpanel heal-deployments` (alias
	// repair-deployments) retro-fixes pre-3.1.66 rows on
	// upgrade — relabels every status="running" row that has
	// finished_at set + no error_msg to status="success", AND
	// backfills commit_sha from the matching service's
	// last_commit_sha when the deployment row's own commit_sha
	// is empty. Idempotent.
	//
	// No DB migration — the schema didn't change; only the
	// values being written.
	// 3.1.67 (2026-06-01) — `bzpanel deploy` / `bzpanel rebuild`
	// now refreshes the dovecot sieve hook conf as the last step
	// of every upgrade.
	//
	// The v3.1.62 fix that added `sieve_plugins = sieve_extprograms`
	// to /etc/dovecot/conf.d/95-betazen-sieve.conf (so the
	// vnd.dovecot.pipe extension actually loads and inbound mail
	// compile stops failing) only fired from CreateMailbox's
	// post-success goroutine. The v3.1.65 fix wired it into the
	// transfer rehydrate path (RunAllRehydrates) but left a gap:
	// an install upgraded via plain `bzpanel deploy` that never
	// migrates and never creates a fresh mailbox would keep its
	// pre-3.1.62 conf forever, and inbound delivery would silently
	// defer with "451 sieve: Failed to compile script" until the
	// operator either created a mailbox OR ran
	// `bzpanel heal-after-transfer` — both undiscoverable.
	//
	// cmdRebuild now calls agent.EnsureMailHookInstalled after the
	// systemd restart so every operator-issued upgrade rolls out the
	// current sieve template. Idempotent (writeFileSecure atomic-
	// renames). Best-effort — a failure prints a `! sieve hook
	// refresh: <err>` warning but doesn't fail the rebuild, because
	// a webhook-helper hiccup shouldn't block the operator's deploy
	// of the actual app. Adds ~50 ms to a no-op rebuild (one apt
	// idempotent check + one writeFileSecure + one sievec + one
	// dovecot reload).
	// 3.1.68 (2026-06-01) — Manual "Deploy all" does ONE git
	// pull instead of N, matching the webhook flow's shape.
	//
	// User flagged it on the Waapi Dev 3.0 project drawer: 7
	// services on one shared clone, "Deploy all" button kicked
	// off seven `git fetch + reset --hard` against the same
	// directory back-to-back — pull 1 took 2.9 s, pull 2 took
	// 20.3 s (filesystem-lock contention against service 1's
	// npm install warming the same tree), pulls 3–7 cumulative
	// ~60 s of redundant network + disk work BEFORE the first
	// real build started. Worst case: a `git push` landing
	// between pull 1 and pull 7 left the 7 services on
	// DIFFERENT commits, which is a real correctness bug —
	// `last_commit_sha` per row would look fine but the deploy
	// is internally inconsistent.
	//
	// Pre-3.1.68 DeployAll iterated services and enqueued each
	// with `skipPull=false`, so every service's runDeploy did
	// its own inPlaceSync. The webhook path
	// (HandleWebhook → runProjectPullAndEnqueue) has done the
	// right thing since v3.1.63: pull once at proj.ProjectDir,
	// UpdateMany last_commit_sha on every service row, then
	// enqueue each service with `skipPull=true`. v3.1.68
	// extracts that flow as a shared helper (added a `trigger`
	// param so DeployAll stamps "manual" and HandleWebhook
	// keeps stamping "webhook") and the manual button now uses
	// it too.
	//
	// Legacy split-clone projects (no proj.ProjectDir / no
	// proj.GitRepoURL — rare; pre-shared-clone-refactor
	// installs that haven't been re-provisioned) fall back to
	// the pre-3.1.68 per-service-pull behaviour so they keep
	// working. No DB migration; pure code-path refactor.
	//
	// Side benefits beyond raw wall-clock:
	//   • Per-deployment row's commit_sha is now identical
	//     across every service in one "Deploy all" batch
	//     (post-v3.1.66 safe.directory fix lets runDeploy's
	//     `git rev-parse HEAD` succeed against the shared
	//     clone, and the project-level pull just settled the
	//     HEAD, so every concurrent rev-parse reads the same
	//     value).
	//   • Worker queue back-pressure shows up sooner — N - 1
	//     redundant pulls no longer hide a real stuck npm
	//     install behind them.
	// 3.1.69 (2026-06-01) — Per-service deploy progress shows
	// the project-level git pull as COMPLETED, not "skipped".
	//
	// User flagged it on the Waapi Dev 3.0 project drawer:
	// webhook hit at 08:15:34 UTC, all 7 services correctly
	// deployed against the latest commit (ca667923... — git
	// HEAD on disk matches every service's last_commit_sha,
	// last_webhook_at recorded, last_deployed_at within a few
	// minutes of the webhook), but each per-service progress
	// strip showed "Pull source from Git — skipped". Looking
	// at 7 'skipped' labels, the operator reasonably concluded
	// "the webhook didn't pull anything" — even though the
	// project-level pull HAD landed the new commit 30 seconds
	// earlier in the runProjectPullAndEnqueue goroutine.
	//
	// The "skipped" message was wrong for THIS case. It made
	// sense for the per-service Redeploy button (operator
	// explicitly NOT fetching new commits, just rebuilding on
	// existing on-disk source), but for webhook fan-out and
	// manual "Deploy all" — where a project-level pull DID
	// just run — it left the operator unable to tell which
	// case they were looking at.
	//
	// New `projectPullCommit` field on deployJob carries the
	// HEAD sha through from runProjectPullAndEnqueue to
	// runDeploy. When set, runDeploy now calls
	// completeStep(0, "Pulled at project level — commit XXX
	// (one git fetch shared across every service in this
	// project)") so the operator sees a green checkmark with
	// the actual commit hash, NOT an ambiguous "skipped". The
	// per-service Redeploy button still goes through the
	// original skipStep() path because no project-level pull
	// runs there. Also pre-seeds the deployment row's
	// commit_sha from the same value, so a transient
	// rev-parse failure post-v3.1.66 no longer leaves
	// commit_sha empty when we already know the right value.
	//
	// New `enqueueWithCommit` helper threads the field
	// through alongside the existing `enqueue`. No other
	// callers needed updating.
	// 3.1.70 (2026-06-01) — "Webhook fires but services show
	// pending" — the deploy WAS running, the badge was lying.
	//
	// User report on Waapi Dev 3.0: webhook delivered, git HEAD
	// updated, every service's last_commit_sha advanced, npm
	// install + npm run build ran (sudo log confirmed), but the
	// project drawer showed all 7 services as "pending" badges
	// for many minutes — operator concluded the webhook had
	// triggered nothing.
	//
	// Root cause: v3.1.66 changed runDeploy's happy-path
	// finalize() to write status="success" on BOTH the deployment
	// row AND the service row. The deployment.status="success"
	// was correct (frontend reads it from the activity timeline).
	// But service.status="success" landed in a column the
	// frontend's StatusBadge mapping doesn't recognise — see
	// DeploySoftwarePage.tsx ~line 2807, only "running" /
	// "deploying" / "stopped" / "needs_env_vars" have explicit
	// mappings; anything else (including "success" since v3.1.66)
	// falls through to "pending" / blue. So every successfully-
	// deployed service rendered as a blue "pending" pill, the
	// frontend looked frozen at queued-state for the whole
	// post-3.1.66 install.
	//
	// finalize() now distinguishes the two columns by intent:
	//   deployment.status  ∈ {running, success, error}
	//   service.status     ∈ {running, deploying, stopped, error,
	//                         needs_env_vars}
	// When the deploy outcome is "success", finalize translates
	// to service.status="running" (the service IS running
	// post-restart — that's what the status FIELD describes for
	// a service). "error" stays "error" on both. The frontend
	// StatusBadge mapping ALSO gets the safety belt
	// `(svc.status === "running" || svc.status === "success") →
	// "active"` so stale browser caches and any legacy rows
	// that survived the heal still render correctly.
	//
	// bzpanel heal-deployments extended: now also does
	// db.project_services.updateMany({status:"success"},
	// {$set:{status:"running"}}) so the live fleet of
	// post-3.1.66 / pre-3.1.70 services flips back to green
	// without waiting for the next deploy. Idempotent;
	// re-running on a clean install reports 0 changes.
	//
	// No DB migration. No migration regression — service.status
	// values that survive a server transfer are copied verbatim
	// via the existing syncByDomain pipe, and the destination's
	// heal-deployments + first redeploy both fix any stale
	// "success" rows.
	// 3.1.71 (2026-06-01) — Step 0 "Pulled at project level —
	// commit X" actually lands on the deployment row.
	//
	// v3.1.69 added an IF branch to runDeploy that called
	// completeStep(0, "Pulled at project level — commit X (one
	// git fetch shared across every service in this project)")
	// when job.skipPull && job.projectPullCommit != "". But the
	// line ~50 lines below in the same function called
	// `completeStep(0, pullDetails)` UNCONDITIONALLY with the
	// per-service-pull message, immediately overwriting the IF
	// branch's write. Pre-3.1.71 step 0 always ended up as
	// "Pulled latest from main (SHA)" regardless of which
	// pull path actually ran, and the v3.1.69 fix was
	// invisible to the operator — they kept seeing seven
	// "Pulled latest from main" labels for every webhook
	// fan-out instead of the intended "Pulled at project
	// level" once-per-project.
	//
	// Diagnostic was conclusive: a log line added to runDeploy
	// at entry showed `skipPull:true, projectPullCommit:e2bf536`
	// from a webhook delivery, the IF branch ran, and then the
	// unconditional completeStep at line ~2613 (the per-service
	// path's terminal write) clobbered the message before
	// finalize persisted the row.
	//
	// completeStep(0, pullDetails) is now gated on
	// `!job.skipPull` so it only fires for the per-service
	// pull path that legitimately needs it. The `commit`
	// calculation just above remains unconditional because
	// finalize() reads it for the deployment row's
	// commit_sha and the service's last_commit_sha
	// regardless of which branch produced step 0.
	// 3.1.72 (2026-06-01) — Webhook auto-deploy no longer
	// silently no-ops on cross-cutting commits.
	//
	// User report: commit 0dd5442 to BetaZen-InfoTech/waapi-3.1
	// ("SaaS Open Company Panel works end-to-end; new tab;
	// bump 3.4.23") triggered the webhook correctly
	// (last_webhook_at recorded, signature verified, branch
	// matched), but no redeploy fired. Operator had to click
	// "Deploy All" manually 5 minutes later.
	//
	// Root cause: the commit touched only root-level files —
	// .claude/*, *.md docs, .env.example, Template-*-Folder/*,
	// WhatsApp-API-POSTMAN/*, *.bat scripts, version bump in
	// README — none under any of the 7 services' git_subpath
	// (backend_admin, backend_company, backend_vendor,
	// frontend_admin, frontend_company, frontend_vendor,
	// frontend_vendor_whatsapp_api). HandleWebhook's path-
	// matching loop dropped every service from `todo`, hit the
	// `if len(todo) == 0 { return nil }` early return, and the
	// goroutine that pulls + enqueues never started. Net effect:
	// `git pull` didn't run on the destination, services kept
	// serving the previous commit's build, and the operator
	// only got the new code by clicking Deploy All manually.
	//
	// Fix: when subpath matching finds zero candidates BUT
	// payload.Commits had real file changes (commits[] non-
	// empty), fall back to "all services whose GitBranch
	// matches the push branch". Path-matching still wins as
	// the smart-path optimization when at least ONE subpath
	// matches — pushing to `backend_admin/foo.js` still
	// redeploys ONLY backend-admin, not all 7. Only the
	// "no candidates at all" case changes behaviour: from
	// silent no-op to "redeploy every on-branch service".
	//
	// Empty commits[] (force-push without diff, branch
	// creation, tag-only push, GitHub ping converted to push)
	// continues to no-op — those events don't represent code
	// changes that warrant a redeploy. The After-SHA dedup
	// (skip if svc.LastCommitSHA == payload.After) is
	// preserved for both the matched-subpath path AND the new
	// fallback path so duplicate webhook deliveries from
	// GitHub still don't queue duplicate deploys.
	//
	// 3.1.73 (2026-06-01) — Webhook auto-deploy diagnostics: failed
	// deliveries are now visible end-to-end.
	//
	// User report: "Auto-deploy on GitHub push is enabled on the project,
	// but pushing to GitHub doesn't trigger a deploy on the server." The
	// project's webhook card showed "Waiting for first delivery" forever
	// despite GitHub's webhook UI reporting every delivery as successful
	// (HTTP 200). No log line on the server explained why.
	//
	// Root cause: every "verified-then-no-op" and every "rejected-before-
	// verification" path returned 200 silently. Specifically, when the
	// secret pasted into GitHub didn't match the secret stored on the
	// panel, HandleWebhook returned at the signature check WITHOUT
	// stamping last_webhook_at (intentional — that field is reserved for
	// verified deliveries) and WITHOUT logging anything. The panel's
	// "Last delivery" badge stayed indistinguishable from "GitHub never
	// delivered" — the #1 root cause of these reports turned out to be
	// invisible: a single trailing space when the operator copied the
	// secret, an old secret left over from before a Regenerate, or
	// "•••" pasted by accident from the masked view.
	//
	// This release surfaces all of it:
	//
	//  - Two new fields on Project: LastWebhookError + LastWebhookErrorAt.
	//    Stamped on signature mismatch, missing-secret, and unknown-
	//    project deliveries; cleared automatically on the next successful
	//    verification. The WHM Deploy Software → project drawer now shows
	//    a red "Delivery failed · <reason> · 2m ago" badge with the exact
	//    failure reason, replacing the misleading "Waiting for first
	//    delivery" amber badge in this state.
	//
	//  - GetWebhookSecret auto-heals projects with an empty webhook_secret
	//    (legacy rows from before the per-project HMAC secret existed, or
	//    rows that lost the field in a transfer). The first time the
	//    operator opens such a project's webhook card, a fresh 64-hex-char
	//    secret is generated and persisted in place. Without this, every
	//    GitHub delivery to those projects failed silently because
	//    githubsig.VerifySignature short-circuits to false on empty
	//    secret — and operators with no way to even see what their
	//    secret was had no path to recovery short of Regenerate.
	//
	//  - Structured INFO/WARN log lines on every silent no-op path in
	//    HandleWebhook: project-not-found, empty-secret, signature-
	//    mismatch (WARN), paused, auto_deploy disabled, non-push event,
	//    empty ref, "nothing to deploy" (with branch + commit + service
	//    counts), and "enqueuing redeploy" on the success path. Operators
	//    can now `journalctl -u serverpanel | grep "github webhook"` to
	//    see exactly why a delivery did or didn't deploy.
	//
	// No DB migration required — the new fields are bson:"omitempty" so
	// existing rows decode cleanly and stay absent until the first
	// failure or success populates them. No GitHub-side reconfiguration
	// required — same URL + secret, same payload shape.
	//
	// 3.1.74 (2026-06-01) — Project import/export as portable JSON.
	//
	// Deploy Software projects can now be exported as a portable .deploy.json
	// manifest and re-provisioned on any panel via a matching import flow:
	//
	//   - GET  /api/v1/whm/projects/:id/export — Content-Disposition:
	//     attachment download. Manifest carries name, description,
	//     git_repo_url, branch, auto_deploy, user (optional), and every
	//     service's role + framework + git_subpath + path_prefix + domains +
	//     install/build/start cmds + runtime_version + port + env_vars.
	//     Explicitly excluded: encrypted PAT cipher (sealed under THIS
	//     panel's APP_ENCRYPTION_KEY, undecryptable elsewhere), webhook
	//     secret (regenerated on import so source + clone don't share an
	//     HMAC secret), mongo _ids, host-specific paths (project_dir,
	//     install_dir, systemd_unit), and per-instance runtime state
	//     (last_commit_sha, last_webhook_at, last_deployed_at, status).
	//
	//   - POST /api/v1/whm/projects/import — accepts the manifest plus an
	//     optional fresh GitHub PAT (private repos), optional override_name
	//     (slug collisions on re-import), optional per-service
	//     override_domains (the globally-unique-domain constraint blocks
	//     re-importing onto the source panel verbatim), and an optional
	//     destination user. Translates the manifest to a
	//     ProvisionProjectRequest and DELEGATES to ProjectService.Provision
	//     — same atomic-rollback semantics as the manual New Project
	//     wizard. A failed install/build step tears down the partially-
	//     created project (services removed, nginx vhosts deleted, on-disk
	//     code wiped, project row deleted) so a retry doesn't hit a
	//     unique-slug collision.
	//
	// Deliberately disjoint from the server-to-server transfer pipeline:
	// the transfer uses mongoexport-of-everything and depends on idMap to
	// remint ObjectIDs in lockstep across cross-collection refs
	// (tenant_id, owner_user_id, project_id). The new import is single-
	// project, manifest-shaped, no cross-refs, no idMap — server migration
	// continues to work unchanged. Manifests + transfer can be used
	// together (e.g. transfer a panel, then import additional standalone
	// projects on top) without interference.
	//
	// UI: "Import JSON" toolbar button on the Deploy Software page (next
	// to "+ New Project") opens a modal with drag-drop file input, JSON
	// paste, manifest preview (schema version, source panel version, repo
	// URL, services), per-service domain override grid (auto-seeded from
	// the manifest values), optional PAT field, and inline rendering of
	// build-failed details if any service crashes its install/build/start
	// step on first deploy. "Export JSON" button lives in the project
	// detail drawer next to Edit and downloads as <slug>.deploy.json.
	//
	// Schema versioning: CurrentProjectExportSchemaVersion = 1. Newer
	// panels accept older exports (additive optional fields); older panels
	// reject newer exports with a clear "upgrade the destination panel"
	// error rather than silently dropping unknown fields.
	//
	// 3.1.75 (2026-06-02) — Programmatic mailbox password reset.
	//
	// New external API endpoint plus a new dedicated scope:
	//
	//   POST /api/v1/external/email/:domain/mailboxes/:addr/password
	//     Body: {"password": "<plaintext, min 8 chars>"}
	//     Scope: email:password (NEW)
	//     Returns: { email, domain, updated_at }
	//
	// Under the hood: delegates to the same EmailService.UpdateMailbox
	// path the WHM Email page already uses for in-panel password resets.
	// `doveadm pw -s SHA512-CRYPT` rehashes the plaintext, awk rewrites
	// the matching line in /etc/dovecot/users in place (preserving the
	// maildir path + uid/gid + extra fields — bug-class we hit before
	// where naïve overwrites blanked the maildir column and routed every
	// login to /var/empty/Maildir/), the plaintext is re-encrypted under
	// jwtSecret for the webmail SSO path, and both fields land in mongo
	// in one FindOneAndUpdate.
	//
	// The new email:password scope is INTENTIONALLY DISJOINT from
	// email:write. Provisioning new mailboxes (email:write) and rotating
	// existing ones (email:password) are usually held by different
	// service accounts — granting one shouldn't grant the other. An
	// integrator running a self-serve signup flow can issue a token
	// with just email:write; a separate account-recovery worker gets
	// email:password and nothing else.
	//
	// The plaintext is never echoed back in the response — the caller
	// supplied it, no point round-tripping. The response shape mirrors
	// the existing GetMailboxStats endpoint so consumers can confirm
	// the rotation landed on the row they expected.
	//
	// Frontend: no code change required. The Create Token modal renders
	// scopes dynamically from /developer/tokens/scopes, so the new
	// scope appears automatically in the EMAIL group on the existing
	// page.
	//
	// 3.1.76 (2026-06-02) — Services JSON: bulk download / upload / edit.
	//
	// Three new operations on the Services toolbar in the WHM Deploy
	// Software project drawer, each backed by a dedicated endpoint:
	//
	//   GET    /whm/projects/:id/services/export
	//   POST   /whm/projects/:id/services/import-json
	//   PUT    /whm/projects/:id/services/bulk-edit
	//
	// "Export JSON" downloads <slug>.services.json — a portable manifest
	// of every service on the project. Strips host-specific fields
	// (install_dir, build_dir, systemd_unit) and per-instance runtime
	// state (status, last_commit_sha, last_deployed_at,
	// missing_env_keys), so the result is safe to re-import on any panel.
	// Preserves service _id so an operator who downloads, hand-edits,
	// and re-uploads via Edit JSON gets in-place updates instead of
	// duplicates. Also useful as a backup snapshot before a risky bulk
	// edit.
	//
	// "Import JSON" (additive) walks the manifest's services array and
	// runs each row through AddService — same pipeline the single-create
	// form and the CSV/XLSX bulk upload already use. Per-row failures
	// don't abort the batch; the response carries the same per-row
	// outcome shape so the WHM result-table renderer works without
	// special-casing the format. Incoming `id` fields are ignored —
	// every row mints a fresh ObjectID, fresh port, fresh vhost.
	//
	// "Edit JSON" (in-place) takes a manifest whose entries each carry
	// the id of an existing service on the project and patches them via
	// UpdateService. Pointer-indirection on UpdateServiceRequest means
	// omitted fields leave the existing value alone — a manifest that
	// only carries {id, env_vars} updates env vars across half a dozen
	// services in one click without touching their commands, ports, or
	// domains. Cross-project IDs are rejected per-row so a careless
	// paste from another project's export can't reach across boundaries.
	//
	// Backend code lives in internal/services/project_services_json.go
	// — a dedicated sibling to project_bulk_service.go's CSV/XLSX
	// surface. New BulkUploadFormatJSON constant; reuses the existing
	// BulkServicesUploadResponse shape for Import and adds a parallel
	// BulkServicesEditResponse for Edit.
	//
	// Frontend: two new modals (ImportServicesJSONModal,
	// EditServicesJSONModal) and an inline downloadServicesExport
	// helper. Edit JSON's textarea seeds with the current services as
	// JSON so the operator sees the shape they're editing instead of
	// staring at an empty box. All three buttons (Export / Import /
	// Edit JSON) live next to "Deploy all" on the Services toolbar.
	//
	// 3.1.77 (2026-06-02) — Find / Find-Replace in the JSON editor.
	//
	// The Edit JSON / Import JSON textareas on the Deploy Software project
	// drawer now have a built-in find-and-replace bar — no more Ctrl+F
	// landing on the browser's own page-search when the operator is
	// staring at a 200-line services manifest.
	//
	// Features:
	//   - Find with case-sensitive (Aa) and regex (.*) toggles
	//   - Match counter "n / total"
	//   - Find prev / Find next
	//   - Replace, Replace prev, Replace next, Replace all
	//   - Regex backreferences ($1..$9, $&) in the replacement field
	//     when regex mode is on; plain-text replacement otherwise
	//
	// Keyboard shortcuts (work from textarea or find/replace inputs):
	//   Ctrl/Cmd+F   open find
	//   Ctrl/Cmd+H   open find + replace
	//   F3, Enter    next match (Shift = previous)
	//   Escape       close the bar (text + selection preserved)
	//
	// Implementation: a self-contained FindReplaceTextarea wrapper in
	// DeploySoftwarePage.tsx — no editor library dependency, ~250 lines,
	// reusable for any future textarea that needs the same affordances.
	// The match scan + selection-driven navigation runs in plain text
	// inside the existing <textarea>; the browser's native "scroll
	// selection into view" handles centering the active match without
	// manual scrollTop maths.
	//
	// No backend change. Bump is for the UI bundle that ships the new
	// component.
	//
	// 3.1.78 (2026-06-02) — "Open folder" toolbar button on the project
	// drawer.
	//
	// One-click jump from a Deploy Software project to its on-disk
	// folder in the WHM File Manager — opens in a new tab so the
	// operator doesn't lose their place on the deploy page. Sits
	// between Edit and Export JSON in the drawer's action row.
	//
	// Links to /whm/files?path=<project_dir> using the existing File
	// Manager URL contract (same one DomainsPage's "Open files" link
	// already uses). For the rare legacy project where project_dir is
	// blank, falls back to /home/<project.user> so the click still
	// lands somewhere useful instead of throwing in the File Manager.
	// Uses window.open with noopener,noreferrer — standard hygiene for
	// JS-spawned tabs.
	//
	// No backend change. Bump is for the UI bundle.
	//
	// 3.1.79 (2026-06-02) — Search box on the Deploy Software project
	// list.
	//
	// Header-level search filters the project list as the operator
	// types — case-insensitive, multi-term ("backend api" matches rows
	// that contain BOTH "backend" AND "api" in any searched field).
	// Fields searched: name, slug, git_repo_url, description, user.
	//
	// Pagination operates on the filtered set so the page counter
	// always reflects what's visible; entering a query resets to
	// page 1 so a filter that shrinks the result count under the
	// active page doesn't leave the operator staring at an empty
	// "page 4 of 1" state.
	//
	// Hidden on the empty-state path (fresh install, zero projects) so
	// the search affordance only shows when there's something to
	// filter. A no-match state replaces the project list with a
	// "no projects match …" panel + Clear link, separate from the
	// "no projects yet" empty state to keep the two distinct
	// situations visually unambiguous.
	//
	// No backend change. Bump is for the UI bundle.
	//
	// 3.1.80 (2026-06-06) — Mail Suite: one-domain installer + Go
	// toolchain auto-bootstrap.
	//
	// Two-part Mail Suite improvement so the WHM admin page actually
	// stays one-click:
	//   - Frontend: the Mail Suite page was rebuilt with the panel's
	//     @serverpanel/ui Card/Button + bg-panel-*/text-panel-* tokens
	//     so it matches the rest of the dark theme. Primary surface
	//     collapses to one input — the public domain (e.g.
	//     mail.example.com) — and one button. The legacy "register
	//     existing deployment" form now sits behind an Advanced
	//     disclosure for the remote-deployment edge case.
	//   - Backend: agent.InstallMailSuite is the one-click provisioner.
	//     It mints the JWT secret + panel service token with
	//     crypto/rand, writes /opt/mail-suite/.env, installs the
	//     systemd unit, generates the nginx vhost, runs certbot, then
	//     auto-registers the resulting deployment in
	//     ColMailSuiteDeployments. The first prod run surfaced
	//     "bash: go: command not found" — fixed by a new ensureGo
	//     helper that probes /usr/local/go/bin/go and PATH for a Go
	//     >= 1.22, and downloads the official linux-amd64/arm64
	//     tarball from go.dev if neither is suitable. The install
	//     command is built against an absolute go path so PATH state
	//     in bash login shells never matters again.
	//
	// New endpoint: POST /api/v1/whm/mail-suite/install (vendor_owner
	// only), surfaced by the Mail Suite page's "Install on this server"
	// button. Existing /api/v1/whm/mail-suite/{deployments,domains/*}
	// endpoints unchanged.
	//
	// 3.1.81 (2026-06-06) — Mail Suite: serve the webmail SPA so
	// https://<domain>/ no longer 404s.
	//
	// After a successful Install on this server the operator was
	// hitting Fiber's stock "Cannot GET /" at https://mail.example.com/
	// because the mail-suite backend only registered /api/v1/* and
	// /healthz. Two-side fix:
	//   - mail-suite/backend: new WEBMAIL_DIR env var + config field.
	//     When set, main.go mounts app.Static("/mail", …) over the
	//     built SPA, adds a /mail/* fallback that returns index.html
	//     (so React Router owns deep links), and bounces / →
	//     /mail/ with a 302.
	//   - panel installer (agent.InstallMailSuite): adds a step 2b
	//     that runs `npm install && npm run build` in the in-repo
	//     mail-suite/webmail tree and copies dist/ to
	//     /opt/mail-suite/webmail. A new ensureNode helper bootstraps
	//     Node.js 20 LTS via the NodeSource setup script if `node` is
	//     missing or older than 18 (matching the mail-suite/webmail
	//     Vite 5 + @tiptap stack's minimum). findMailSuiteSources
	//     locates both backend and webmail in /opt/server-panel or
	//     $PWD. The dist copy is idempotent so re-running install
	//     reuses the previous build.
	// .env grows a WEBMAIL_DIR= line wiring the two halves together.
	//
	// 3.1.82 (2026-06-03) — Activity card upgrade + smoother drawer
	// refresh.
	//
	// Five operator-visible improvements bundled into one ship:
	//
	//   - Activity endpoint takes ?limit= (default 10, max 500). The
	//     UI defaults to 10 recent deployments and exposes a
	//     "Show all (N)" toggle that bumps to 500 in one round-trip.
	//     Pre-3.1.82 the endpoint was hard-capped at 50 and the UI
	//     only ever rendered 5.
	//
	//   - Total / Successful / Failed counters are exact, derived
	//     from server-side CountDocuments. Pre-3.1.82 they were
	//     derived from the visible window, so a project with 200
	//     deploys reported "47 successful" when reality was "189".
	//
	//   - Each deployment row gets a colour-coded trigger pill
	//     (manual / github push / api / custom), absolute timestamp
	//     on hover, and — on failure — an expandable error preview
	//     with a one-click Copy button so the operator can paste
	//     into a chat or issue tracker without manually selecting
	//     the <pre>. Same CopyTextButton is wired onto the
	//     ServiceDetail's inline error banner, the timeline error
	//     <pre>, and the per-deployment error modal so every place
	//     an error surfaces is one click away from the clipboard.
	//
	//   - The project drawer now refetches the live project on mount
	//     (and after every mutating action), so reopening it after a
	//     webhook delivery / auto-deploy / status change shows the
	//     new last_webhook_at / paused / auto_deploy values
	//     immediately. Pre-3.1.82 the drawer reused the cached
	//     snapshot from the projects-list fetch, which could be
	//     minutes old by the time the operator clicked Open.
	//
	//   - Burst-polling fires after every action button (Deploy all,
	//     Pull, Restart, Stop, Start, Pause, per-service Redeploy):
	//     4 quick refreshes at 400/900/1500/2500 ms cover the gap
	//     between the API returning and the backend worker actually
	//     picking up the job. The pre-existing 3s background poll
	//     stays; this just stops "deploy queued → click Refresh to
	//     see active" from being a manual step. Activity also ticks
	//     so the new deployment row appears in real time.
	//
	// 3.1.83 (2026-06-06) — Webmail SPA actually builds + mail-suite
	// reuses the panel's Mongo DB.
	//
	// Live triage on srv1717309 surfaced two follow-ups to the
	// 3.1.81 fix path:
	//
	//   - The webmail npm build the installer triggers failed twice
	//     on a fresh Vite 5 + tsc -b setup:
	//       * `tsc -b` choked on src/api/client.ts — Property 'env'
	//         does not exist on type 'ImportMeta' — because nothing
	//         pulled in vite/client types. Fix: new
	//         mail-suite/webmail/src/vite-env.d.ts with the
	//         /// <reference types="vite/client" /> line; the
	//         Vite-recommended way to surface import.meta.env to tsc
	//         without polluting tsconfig.json.
	//       * `vite build` then failed to resolve "@/store/auth" from
	//         App.tsx because tsconfig's "paths": { "@/*": ["src/*"] }
	//         only configures tsc's resolver — Rollup needs its own
	//         resolve.alias. Fix: vite.config.ts now sets
	//         { resolve: { alias: { '@': fileURLToPath(new URL(
	//         './src', import.meta.url)) } } } so production builds
	//         match the dev server.
	//
	//   - The installer was hardcoding MongoDBName = "mail_suite" in
	//     MailSuiteService.Install, but the panel's standard install
	//     provisions a single Mongo user scoped to the panel's own
	//     database — that user has no permissions on a brand-new
	//     mail_suite DB, so /api/v1/auth/register on the freshly
	//     installed mail-suite returned `not authorized on mail_suite
	//     to execute command { insert: "mail_users" }`. Fix: pass
	//     s.cfg.MongoDBName instead. mail-suite's collections are all
	//     prefixed `mail_` (mail_users, mail_accounts, mail_signatures,
	//     mail_passkeys, …) so they sit cleanly alongside the panel's
	//     own collections in the same DB without name collisions, and
	//     no admin-level grantRolesToUser is needed at install time.
	//     Operators who want isolation can still override MONGO_DB in
	//     /opt/mail-suite/.env after install (and grant the role
	//     themselves).
	//
	// Existing 3.1.81/3.1.82 installs keep working if the operator
	// already granted readWrite on mail_suite. Re-running Install with
	// 3.1.83+ migrates them to the panel's DB on the next install.
	//
	// 3.1.84 (2026-06-03) — Per-domain Document Root override.
	//
	// New "Change document root" action on every row of the Domains
	// page (purple folder-tree icon next to Edit registration). One
	// click → modal with an absolute-path input, three quick-fill
	// presets (Laravel /public, …/public_html/public, Default), live
	// preview of the current override.
	//
	// On Save, PATCH /whm/domains/:id/document-root rewrites the
	// nginx vhost (HTTP or SSL — whichever is active) with a new
	// `root` directive, reloads nginx, and persists Domain.DocumentRoot
	// to mongo. Empty input clears the override and restores the
	// cPanel-default /home/<user>/domains/<domain>/public_html.
	//
	// Survives server-to-server transfer: healMissingVhosts (both
	// the PHP-only path and the cert-already-present upgrade path)
	// now forward d.DocumentRoot to agent.CreateVhost /
	// CreateVhostWithSSL, so a transferred Laravel-pointed domain
	// arrives on the destination still pointing at the Laravel
	// /public folder instead of silently resetting to the
	// public_html default.
	//
	// Also fixed a latent bug: SwitchPHP previously rewrote the
	// vhost without forwarding domain.DocumentRoot, so changing PHP
	// silently lost any custom docroot. Now preserves it.
	//
	// Backend changes:
	//   - models.Domain.DocumentRoot (bson:"document_root,omitempty")
	//   - CreateDomainRequest.DocumentRoot (optional, honoured at
	//     provision time)
	//   - agent.VhostConfig.DocumentRoot + defaultDocRoot() fallback
	//     so legacy CreateVhost callers keep producing
	//     /home/<user>/domains/<domain>/public_html
	//   - vhostTemplate + vhostSSLTemplate parameterize the `root`
	//     line on {{.DocumentRoot}}
	//   - DomainService.SetDocumentRoot (new) + .SwitchPHP (patched
	//     to preserve docroot) + .Create (forwards the new field)
	//   - DomainHandler.SetDocumentRoot + PATCH route on both WHM
	//     and cPanel surfaces
	//   - transfer_panel_records.go heal-vhost call sites forward
	//     d.DocumentRoot
	//
	// Frontend changes:
	//   - DomainsPage: new action button (FolderTree icon, purple
	//     when an override is active) + modal with presets +
	//     current-override preview
	//   - Domain TS interface gains optional document_root
	//
	// Validation: client-side rejects non-absolute paths before the
	// round-trip; backend rechecks. nginx is the final arbiter — a
	// path that points at a missing directory fails the reload, and
	// CreateVhost cleans up the broken config so the public site
	// stays up.
	//
	// 3.1.85 (2026-06-03) — GitHub webhook auto-deploy: drop three
	// silent-no-op filters that were preventing pulls + redeploys.
	//
	// Operator report: "Webhook fires on GitHub push, but the project
	// doesn't pull + deploy. After webhook call, git pull and deploy
	// all again." Verified webhook deliveries were landing on the
	// panel (signature valid, last_webhook_at stamped) but
	// HandleWebhook was bailing out before enqueueing anything.
	//
	// Root cause: three layered filters in HandleWebhook's service-
	// matching loop each silently dropped legitimate redeploy
	// candidates:
	//
	//   1. Strict branch equality (svc.GitBranch != branch). Legacy
	//      services with GitBranch="" — common on projects created
	//      before the project-level branch hoist in 3.1.27 — were
	//      excluded because "" != "main". Operator had no signal;
	//      the log just said "no services on this branch".
	//
	//   2. Per-service commit dedup
	//      (svc.LastCommitSHA == payload.After). Intended to swallow
	//      duplicate webhook deliveries from GitHub's retry-on-
	//      timeout, it also silently swallowed legitimate re-pushes
	//      of the same SHA: force-push to same commit, post-revert
	//      re-deploy, manual re-trigger via the "Recreate delivery"
	//      button in the GitHub webhook UI. All counted as "already
	//      on this commit, no-op". Operators reported these as
	//      mysterious failures.
	//
	//   3. Subpath matching gate. For monorepos with per-service
	//      git_subpath values, only services whose subpath was
	//      touched by the commit got deployed. Useful optimization
	//      in theory but a foot-gun in practice — operators editing
	//      shared libraries, root configs, .env templates etc.
	//      expected "I pushed → it deploys" and got "nothing to
	//      deploy" instead. The v3.1.72 cross-cutting fallback
	//      partially fixed this (when zero subpaths matched, fall
	//      back to all on-branch); we now drop the subpath gate
	//      entirely for the webhook path.
	//
	// New webhook behavior: a verified push to <branch> deploys
	// every service whose GitBranch is <branch> OR empty (= follow
	// project default). One project-level pull runs first via
	// runProjectPullAndEnqueue → inPlaceSync; per-service deploys
	// then run with skipPull=true so disk I/O matches the pre-3.1.85
	// smart-path flow. Net effect: webhook → git pull → deploy all
	// on-branch services, exactly the contract operators expected.
	//
	// Manual single-service deploy is still available via the
	// Redeploy button in the WHM UI for the rare case where an
	// operator wants to rebuild just one service on a monorepo
	// without touching the others.
	//
	// Only remaining silent no-op: the push went to a branch no
	// service tracks (e.g. push to `develop` but every service
	// follows `main`). That now logs `no services track this
	// branch` with the push-branch and project-branch fields so
	// the operator can debug from `journalctl -u serverpanel | grep
	// webhook`.
	//
	// 3.1.86 (2026-06-03) — Parallel deploy workers + service name on
	// every Activity row + fix "running" inflating Successful count.
	//
	// Three operator-visible fixes bundled:
	//
	//   - DEPLOY_WORKERS env var controls how many service deploys run
	//     in parallel across the panel. Default 4 (was hardcoded 2,
	//     clamped to [1, 32]). Operators with 7-service projects
	//     (Hospital Dev, Waapi Dev 3.0) on bigger boxes were watching
	//     queue-full / pending stalls because a webhook fan-out would
	//     enqueue 7 deploys but only 2 ran at a time; the remaining 5
	//     waited their turn behind a CPU-bound build pipeline. The
	//     queue buffer also bumps from 64 to 256 so a project-wide
	//     deploy of a 20-service monorepo doesn't fill the channel
	//     and trip the "queue-full" backstop on the tail rows.
	//
	//   - Every Recent Deployments row now shows which service it
	//     belongs to (emerald=backend, sky=frontend, slate=static).
	//     Pre-3.1.86 a project's deploy history was a wall of
	//     "success · github push · 95ab9e5" rows with no way to tell
	//     which of the 7 services any given row was for. Backend
	//     enriches ProjectDeployment with transient service_name +
	//     service_role fields (bson:"-") via a one-shot service map
	//     lookup in Activity(); frontend renders a coloured chip
	//     between the trigger pill and the commit SHA. Missing
	//     service (deleted, archived) leaves the field empty and the
	//     chip is omitted gracefully.
	//
	//   - Fixed a long-standing counter bug in Activity stats: status
	//     "running" was counted as Successful, inflating the success
	//     number whenever a deploy was in flight at query time. A
	//     running deploy is "in progress, not yet completed" — not
	//     finished. Now only terminal status="success" counts toward
	//     Successful; "error" and "failed" toward Failed; the
	//     difference between Total and Successful+Failed is the
	//     in-flight set, matching the per-service progress timeline.
	//
	// 3.1.87 (2026-06-03) — Row-level Deploy button on the project list.
	//
	// Operator can now redeploy a project straight from the Deploy
	// Software list without opening the drawer first. Frontend-only
	// change — hits the same POST /projects/:id/deploy endpoint the
	// drawer's "Deploy all" button already used (which runs the
	// project-level pull + enqueues every on-branch service through
	// the v3.1.86 worker pool).
	//
	// In-flight state tracked per-project in a Set<string>, so the
	// operator can fire Deploy on three projects in a row and each
	// row's button independently shows its spinner + disabled state
	// while the API call resolves. Click is stopPropagation'd so the
	// row's onOpen handler doesn't also fire.
	//
	// 3.1.88 (2026-06-03) — Domain creation source: badge column +
	// pill filter on the Domains list.
	//
	// Every domain row now shows HOW it was created — Manual (blue),
	// Bulk (purple, CSV/XLSX upload), API (amber, external
	// programmatic), Transfer (cyan, restored from server-to-server
	// transfer). Pre-3.1.88 every domain looked identical regardless
	// of origin; an operator who'd just bulk-uploaded 50 rows had no
	// way to spot the new ones, and a row created by an external
	// integration looked indistinguishable from a manual create.
	//
	// Pill-style filter sits next to the search input: "All / Manual /
	// Bulk / API / Transfer", each pill showing its live count. Click
	// a pill to narrow the table; click All to reset. Filtering
	// re-resets pagination to page 1 so a 200-domain server with 3
	// API-created rows doesn't leave you staring at "page 4 of 1".
	//
	// Backend:
	//   - models.Domain.Source (bson:"source,omitempty") +
	//     CreateDomainRequest.Source
	//   - DomainService.Create defaults blank Source to "manual" so
	//     legacy rows + the manual-create handler don't have to
	//     stamp anything
	//   - domain_bulk_service stamps "bulk_upload" on every parsed
	//     row before calling Create
	//   - ProgrammaticHandler.CreateDomain stamps "api" (overrides
	//     whatever the caller sent — an integrator can't pretend a
	//     row was created manually)
	//
	// Frontend:
	//   - Domain TS interface gains optional `source`
	//   - New "Source" column between Status and SSL renders the
	//     coloured badge via a shared sourceMeta() helper so the
	//     pill filter and table column stay visually consistent
	//   - useMemo-backed sourceCounts powers the pill counters in
	//     one pass over the domains list
	//
	// Legacy rows with no Source field render as "Manual" (the
	// fallback) and filter under the Manual pill, matching their
	// actual origin (manual was the only path before bulk + API
	// existed).
	//
	// 3.1.89 (2026-06-08) — Stop auto-creating admin@<domain>
	// mailbox on domain create. Full mail server is still
	// provisioned.
	//
	// Behaviour change requested by the operator: many domains
	// created via the panel are for static sites or Deploy Software
	// apps that will never send or receive mail. Auto-provisioning
	// a 1024 MB admin@ mailbox + leaking a one-shot password
	// through the create response was wasted disk + a credential
	// the operator had to either save or revoke. Mail-only
	// customers still get the same end result, they just create
	// their first mailbox in one explicit click after Add Domain.
	//
	// What's STILL set up on every domain create (unchanged):
	//   - DKIM keys via EnsureDKIMForDomain (Postfix/OpenDKIM
	//     signing.table populated, outbound mail signs cleanly)
	//   - Postfix vhost entry + Dovecot config (setupMailServer /
	//     SetupSubdomainMail, fired earlier in the create chain
	//     via DNS service)
	//   - MX, SPF, DMARC DNS records (DNS service)
	//   - Domain dir, PHP-FPM pool, nginx vhost, SSL, FTP root
	//     account, root systemd unit, preflight enrichment — all
	//     unchanged
	//
	// What's REMOVED on every domain create:
	//   - The admin@<domain> mailbox row (was 1024 MB, random pwd)
	//   - The transient AdminMailboxPassword in the create response
	//     (still on the model for backwards compat; always empty now)
	//   - The "admin@... mailbox auto-creation failed" SetupWarning
	//     branch (no creation attempt = no failure to warn about)
	//
	// Operators add admin@<domain> (or any other mailbox) via the
	// Email page or the email:write external API endpoint. The
	// mailbox-rotation flow (email:password scope, v3.1.75) and
	// webmail SSO link (email:webmail, v3.1.0) work identically
	// for these manually-created mailboxes.
	//
	// Applies to all three create paths — Manual, Bulk upload,
	// External API — because they all converge on
	// DomainService.Create.
	//
	// 3.1.90 (2026-06-08) — Rolling restart: restart backend services
	// one at a time with health-check between each.
	//
	// New "Restart one by one" toolbar button on the Deploy Software
	// project drawer, sitting next to the existing "Restart all". The
	// two have different semantics by design:
	//
	//   Restart all       : systemctl restart every backend back-to-
	//                       back; ~instant for the operator but every
	//                       service drops simultaneously. Fine for
	//                       projects where downtime is acceptable.
	//
	//   Restart one by one: restart service 1 → wait up to 15s for
	//                       systemctl `is-active` → restart service 2
	//                       → ... STOPS on the first service that
	//                       fails to come back so a broken process
	//                       doesn't knock the rest down. Each
	//                       service's row flips through running →
	//                       restarting → running in the drawer as the
	//                       rolling restart progresses.
	//
	// Order is stable across reruns (alphabetical by service Name)
	// so an operator can verify "did service X come up clean" without
	// chasing a moving target.
	//
	// Backend:
	//   - ProjectService.RollingRestart kicks off a goroutine and
	//     returns immediately. POST /projects/:id/restart-rolling
	//     queues the work; the drawer's existing 3s polling +
	//     burst-refresh after-action picks up the per-service status
	//     transitions in real time.
	//   - New transient status "restarting" stamped on each service
	//     before its systemctl call; flipped to "running" on active
	//     or "error" on timeout. UI's transitioning-state predicate
	//     now treats "restarting" as in-flight so the per-service
	//     row shows the spinner and the auto-poll keeps ticking.
	//
	// Frontend:
	//   - "Restart one by one" toolbar button next to "Restart all".
	//     Disabled when totalBackends < 2 (rolling has no benefit
	//     over restart-all for a single service).
	//   - actionInFlight tagged "restart_rolling" while the request
	//     is in flight; toast surfaces "Rolling restart queued"
	//     immediately because the actual rolling work happens
	//     asynchronously on the backend.
	//
	// 3.1.91 (2026-06-08) — Panel-wide rolling restart on the Deploy
	// Software page header.
	//
	// Extension of the per-project v3.1.90 to the whole panel: a new
	// "Restart all (rolling)" button next to Refresh on the Deploy
	// Software page header walks every project in creation order
	// and runs a rolling restart across each one — fully sequential
	// at BOTH levels (one service `restarting` panel-wide at any
	// given moment). Designed for "I just upgraded Node, restart
	// every backend across every project safely" — the same
	// stop-on-first-failure guard from v3.1.90 prevents one broken
	// service from cascading into a panel-wide outage.
	//
	// Backend:
	//   - POST /api/v1/whm/projects/restart-rolling-all (literal
	//     path BEFORE /:id so Fiber doesn't read it as a project id)
	//   - Gated on `server.manage` permission — platform-owner only;
	//     vendors with deploy.manage can't trigger a restart across
	//     other tenants' projects
	//   - ProjectService.RestartAllProjectsRolling kicks off a
	//     goroutine and returns immediately. 30-minute internal
	//     context so a 20-project panel × 5 services × 5s each
	//     (~8min wall time) doesn't get cancelled
	//   - Walks projects sorted by created_at; within each project
	//     services restart alphabetically by Name (matches the
	//     per-project flow). Empty projects (zero backend services)
	//     are skipped silently
	//
	// Frontend:
	//   - "Restart all (rolling)" toolbar button on the Deploy
	//     Software page header, amber accent on hover (heavy
	//     destructive-ish action). Confirm dialog spells out the
	//     project count + that it may take several minutes.
	//   - Disabled while loading the project list or when zero
	//     projects exist. panelRestarting flag covers only the
	//     POST round-trip (~instant); the actual rolling work runs
	//     asynchronously and progress shows via the existing
	//     per-project drawer polling.
	//
	// 3.1.92 (2026-06-09) — Sortable column headers on the SSL/TLS
	// certificates table.
	//
	// Operator clicks any column header (Domain / Type / Expires /
	// Status / Force SSL on WHM; Domain / Issuer / Status / Expires
	// on cPanel) to sort the table by that column. Clicking the
	// same header flips ASC ↔ DESC. Active column shows an arrow
	// indicator (↑ / ↓); inactive columns show a muted ↕ so the
	// affordance is discoverable. Sort key + direction are
	// persisted in localStorage so the operator's preferred view
	// survives a refresh.
	//
	// Most useful column: Expires ASC → see what's expiring
	// soonest at the top of the table. With 165 certificates on
	// a busy panel this turns "scroll for the one with 7 days
	// left" into a single click.
	//
	// No-cert rows (domain exists, SSL never issued) always sort
	// to the end regardless of direction — so a domain with no
	// cert never buries the most-urgent expiring row.
	//
	// Frontend-only change. Same sort logic on both WHM SSLPage
	// (5 sortable columns) and cPanel SSLPage (4 sortable
	// columns; cPanel doesn't expose Force SSL or separate Type
	// to vendors). Each surface uses its own localStorage key so
	// admin + vendor preferences don't trample each other.
	//
	// 3.1.93 (2026-06-09) — Two production bugfixes surfaced by a
	// real outage today.
	//
	// (1) Maintenance-disable flow: pre-3.1.93 toggling maintenance
	// OFF removed /etc/nginx/conf.d/maintenance.conf via an
	// agent.RunCommand whose error return was silently ignored. If
	// the rm failed (agent permission glitch, transient mount issue,
	// anything), the mongo flag still flipped to "off" — leaving
	// the panel UI showing "Maintenance Mode is Off" while nginx
	// continued to load BOTH the real serverpanel vhost AND
	// maintenance.conf, both claiming `default_server` on port 80.
	// nginx then refused to start: "a duplicate default server for
	// 0.0.0.0:80". Live outage today: panel was unreachable until
	// the operator was walked through manually moving the file.
	// Fix: surface every shell-out error, validate `nginx -t`
	// BEFORE flipping the mongo flag, and re-issue the rm one more
	// time after restoreSiteConfigs as defence-in-depth. If
	// `nginx -t` fails after restore the mongo flag stays at
	// "enabled" so the UI doesn't lie about the box's state.
	//
	// (2) Vendors page returned counts but an empty list table after
	// a panel restart. Root cause: AdminListVendors loops over
	// vendors and calls VendorStorageBytes per row; VendorStorage
	// runs `du -sb /home/<user>` synchronously, and with N=15
	// vendors on a cold cache after restart this is 30-150s of
	// blocking IO. Axios timed out client-side after ~30s, the
	// silent catch{} on the frontend swallowed the error, and the
	// operator saw an empty table while the header counts (which
	// use a cheap CountDocuments) showed the correct 15.
	// Fix: VendorStorageBytes is now non-blocking on the read
	// path — stale or missing cache returns INSTANTLY (0 B or the
	// last cached value) and kicks off a background goroutine that
	// refreshes the entry. An inflight-guard ensures concurrent
	// list requests don't fan out 15× du processes for the same
	// vendor. force=true callers (operator clicks "Refresh
	// storage" on a row) still block on the fresh du. Cold first
	// load shows 0 B for storage for ~30s, then real numbers on
	// the next page reload — strictly better than an empty table.
	// 3.1.94 (2026-06-10) — Three transfer/nginx robustness fixes from a
	// live migration session.
	//
	// (1) Domain "source" lost on server migration: every domain landed on
	// the destination's Domains page tagged "Manual", even ones the source
	// created via the API (source="api") or bulk upload — so the API / Bulk
	// filter pills all read 0. Root cause: the file-transfer step creates a
	// bare destination row whose source defaults to "manual", and the
	// panel-records sync uses $setOnInsert which no-ops on that existing
	// row; enrichDomainRegistration then $set-merged registrar/WHOIS/dates
	// but never `source`. Fix: enrichDomainRegistration now copies the
	// source's `source` value verbatim (skip-empty), so a Sync Panel
	// Records pass restores the correct api/bulk_upload/manual tag for
	// every domain. Idempotent — re-runnable against the already-migrated
	// roster to heal existing rows.
	//
	// (2) Mail-suite install poisoned nginx for the whole box: the
	// installer enabled a 443 vhost hardcoded to the domain's
	// /etc/letsencrypt/live/<d>/fullchain.pem BEFORE running certbot. When
	// certbot failed (DNS not public yet, port 80, rate limit) the cert
	// never existed, so `nginx -t` failed GLOBALLY and every later reload —
	// unrelated domain creates included — died with "cannot load
	// certificate ... No such file". Fix: bootstrap the 443 block with a
	// self-signed cert (ensureSelfSignedCert) when no LE cert exists yet;
	// certbot --nginx upgrades it on success, and a failure leaves nginx
	// healthy instead of broken.
	//
	// (3) Self-heal for dangling-cert vhosts: ReloadNginx + the boot-time
	// EnsureNginxHealthy now detect the "cannot load certificate" failure,
	// quarantine the offending sites-enabled vhost (symlink dropped,
	// sites-available kept for a later reissue), and retry — same recovery
	// pattern as the existing server_names_hash self-heal. Recovers a box
	// already poisoned by the bug above (or by an externally deleted cert)
	// without operator intervention.
	// 3.1.95 (2026-06-10) — Deleted domain no longer reappears after a
	// server migration.
	//
	// Symptom: a domain deleted on the source came back by itself on the
	// destination once the transfer finished. Root cause: DomainService.
	// Delete cleaned apps/deployments/dns/ssl/mail/etc. but never touched
	// `project_services`. A Deploy Software service row whose primary_domain
	// / alias_domains still named the deleted domain survived on the source;
	// the transfer copied it, and materializeReferencedDomains (which
	// re-inflates a domain row for every app/project_service reference that
	// lacks one) recreated the domain on the destination. Fix: Delete now
	// detaches the domain from every project_service — pulls it from
	// alias_domains and blanks primary_domain — without deleting the project
	// itself. That removes the resurrection hook AND stops a later re-add
	// from matching the stale binding and building a reverse-proxy vhost to
	// a dead upstream (lookupProjectServiceByDomain).
	// 3.1.96 (2026-06-10) — Bulk-delete confirmation emails now list the
	// FULL set, not a 10-item preview.
	//
	// Both the domain bulk-delete OTP email (buildBulkDeleteOTPEmail) and
	// the mailbox bulk delete/export OTP email (buildBulkMailboxOTPEmail)
	// capped their list at 10 rows and appended "… and N more". For a
	// destructive confirm-by-code action the operator must be able to
	// review EVERY domain / mailbox queued before pasting the code — a
	// truncated list could hide an accidentally-selected domain. Removed
	// the cap (the request layer already bounds the batch at 500), so the
	// email enumerates the complete list in both the text and HTML bodies.
	//
	// 3.1.97 (2026-06-10) — Panel-domain update no longer breaks nginx while
	// maintenance mode is on.
	//
	// Symptom (live outage): clicking "Update Domain" (Server Settings →
	// Panel Access Domain) while server-wide maintenance was active failed
	// with `nginx -t` "a duplicate default server for 0.0.0.0:80 in
	// /etc/nginx/sites-enabled/serverpanel:2", and the whole update was
	// rejected. Root cause: the maintenance catch-all
	// (/etc/nginx/conf.d/maintenance.conf) owns `listen 80 default_server`,
	// but every panel-vhost writer — UpdatePanelDomain, InstallPanelSSL and
	// the boot-time ReconcilePanelDomain — unconditionally re-emitted
	// `default_server` too, so the two collided and nginx refused to reload.
	// (ReconcilePanelDomain made it worse: it would re-break nginx on every
	// backend restart while maintenance was on.)
	//
	// Fix: buildPanelVhost/buildPanelVhostSSL now take a defaultServer flag;
	// each writer passes !maintenanceCatchAllActive(ctx) so the panel vhost
	// drops `default_server` exactly while the catch-all holds it, and keeps
	// it otherwise. MaintenanceService.DisableServer now re-adds
	// `default_server` to the *current* live panel vhost (inverse awk of the
	// EnableServer strip) instead of restoring the pre-maintenance snapshot —
	// so a domain/SSL change made during maintenance survives the disable
	// instead of silently reverting.
	//
	// 3.1.98 (2026-06-10) — Certbot calls are serialized + retry transient
	// failures, so bulk SSL issuance stops dying on "Another instance of
	// Certbot is already running" / "Connection reset by peer".
	//
	// Two failure modes surfaced from a live bulk-issue run: (1) every domain
	// failed with "Another instance of Certbot is already running" when ANY
	// other certbot held the global lock (the twice-daily renew timer, a
	// manual run, or a second panel operation); (2) sporadic "Connection
	// reset by peer" reaching the ACME API over the box's flaky route. Both
	// are transient, but the panel surfaced them as hard per-domain failures.
	// Fix: all certbot invocations now go through agent.runCertbot /
	// RunCertbot — a single process-wide mutex (no panel-vs-panel lock
	// collisions) plus a bounded retry/backoff that ONLY fires on a
	// transient-marker allowlist (lock contention, connection reset/aborted/
	// refused, name-resolution blips). Deterministic failures — a real
	// HTTP-01 "challenges failed", a rate-limit, an unresolvable domain — are
	// returned immediately so we never waste Let's Encrypt rate-limit budget.
	// (Note: a domain with no public DNS A record still legitimately fails —
	// LE can't validate what it can't reach; point DNS at the server first.)
	//
	// 3.1.99 (2026-06-11) — Server migration no longer hard-deletes vendors
	// the operator created on the destination before transferring.
	//
	// Symptom: an operator set up a fresh destination, added a vendor on it,
	// then ran a transfer from the source — and the vendor they'd just added
	// was gone afterwards (count 16 not 17), with no trash copy to restore.
	// Root cause: mirrorPanelUsers Step 2 did
	// `users.DeleteMany({role: {$ne: vendor_owner}})` — a blanket hard-delete
	// of EVERY non-owner destination user before importing the source roster.
	// Fix: only delete destination non-owner rows whose email the source
	// roster also carries (case-insensitive intersection, so the fresh source
	// row can take the globally-unique email); every destination-only vendor
	// and its team is preserved. Logs how many were replaced vs preserved.
	// Note: rows already lost to the old behaviour are unrecoverable (hard
	// delete, no audit detail) and must be recreated by hand.
	//
	// 3.1.100 (2026-06-11) — Deploy now self-heals a missing systemd unit
	// instead of failing forever with a phantom "port never opened" crash.
	//
	// Symptom: a project service (e.g. a Next.js frontend) stuck at status
	// "error" — "Port :N never opened, service crashed on start" — and the ▶
	// start button returning `systemctl start ... exit 5: Unit not found`,
	// even though the app builds and starts fine by hand (binds in <1s). Root
	// cause: when a service's FIRST start doesn't bind within 20s, the create
	// path DELETES the unit file to halt the crash-loop. From then on the
	// redeploy path only ran `systemctl restart <unit>`, which silently
	// no-ops on a non-existent unit — so every redeploy re-ran the health
	// check against a service that was never started and reported the same
	// phantom crash, with no path to recovery from the UI. Fix: Step 3 of the
	// deploy now rebuilds the unit (CreateSystemdUnit from the stored
	// start_cmd / env_vars / runtime PATH / port) when its file is missing,
	// before restarting — so a redeploy actually brings the service back.
	//
	// 3.1.101 (2026-06-14) — File Manager: folder upload (drag-drop + picker).
	//
	// The upload modal could only take loose files. Now both File Manager
	// SPAs (WHM + User Panel) accept whole folders: (1) drag-and-drop a
	// folder anywhere on the page — onDrop walks the dropped FileSystemEntry
	// tree via webkitGetAsEntry so nested directories come through; (2) a new
	// "Select folder" button uses a webkitdirectory <input>. Each file is
	// uploaded to currentPath + its relative sub-dir; the backend already
	// MkdirAll's the target, so the directory tree is recreated server-side
	// with no API change. The basename traversal-guard on Upload stays — the
	// sub-dir travels in the multipart `path` field, never the filename.
	//
	// 3.1.102 (2026-06-17) — Domains: per-domain Environment tier.
	//
	// Every domain (and subdomain — both go through DomainService.Create)
	// now carries an operator-chosen deployment tier: prod (default) / dev
	// / test / local. New `environment` field on the Domain model + on
	// CreateDomainRequest, so all three create paths accept it: the WHM
	// Add Domain modal, the User Panel Add Domain form, and the
	// programmatic POST /api/v1/external/domains (BodyParser picks it up
	// for free). NormalizeDomainEnvironment clamps any value — empty,
	// typo, or crafted body — back to "prod", and the Update whitelist
	// runs the same gate so the WHM inline-edit dropdown can re-tag a row.
	// Distinct from the structural DomainType field (primary/subdomain/
	// addon) computed by preflight. Both Domains pages gain a colour-coded
	// Env badge column and an "Env" filter pill row (default All); the WHM
	// badge is an inline <select> that PUTs the new tier on change.
	//
	// Transfer-safe: enrichDomainRegistration now copies `environment`
	// from the source export onto the destination row (same hazard the
	// `source` field had — the file-transfer step pre-creates a bare row,
	// so the panel-records sync skips it and the tier would otherwise
	// revert to "prod"). API docs (OpenAPI, Postman collection +
	// reference, FEATURES) and the shared TS Domain types updated to match.
	//
	// 3.1.103 (2026-06-17) — One-time, browser-locked guest links.
	//
	// A 3rd-party integrator mints a one-time login URL for ONE domain via
	// the external API (new token scope guest:create →
	// POST /api/v1/external/guest-links) and redirects an end-user to it.
	// Opening the URL grants a no-login, hard-scoped session in the User
	// Panel SPA (/user-panel/m/:token):
	//   - 30-minute window starting at first open; browser-locked (first
	//     open binds an HttpOnly cookie + stored fingerprint; any other
	//     browser is refused) — mirrors the OTP single-use + binding model.
	//   - Main domain (no parent zone) → manage Email + DNS; subdomain
	//     (parent zone exists) → Email only. DNS blocks zone create/delete
	//     and apex "@" A/AAAA records; everything else allowed.
	//   - Email = create/edit/delete mailboxes, forwarders, password reset,
	//     webmail SSO. Mint-time limits: max mailbox count + default quota
	//     + default send-limit/hour, enforced/applied per session.
	//   - "Show no other data" holds by construction: a dedicated
	//     /api/v1/guest/* group with role="guest" JWT in a cookie, the
	//     domain forced from the session (no :domain param), per-row
	//     domain re-checks (EmailService id/address lookups aren't tenant-
	//     scoped), and no list/zone/cross-domain routes registered. A
	//     guest JWT is also hard-rejected on the normal panel routes.
	//
	// 3.1.104 (2026-06-09) — Edit API token scopes in place.
	//
	// New "Edit" action on every active token row on the Developer
	// page (WHM + cPanel). Opens a modal with the same grouped
	// scope-picker UX as Create, pre-seeded with the token's
	// current scopes. Save posts `PATCH /developer/tokens/:id/
	// scopes {scopes:[...]}` and updates the scope set in place —
	// the bearer string stays valid; only the authorization grant
	// changes. Eliminates the previous "revoke and re-create"
	// workflow that forced every integration consumer to pick up a
	// new token whenever you wanted to add or drop a scope.
	//
	// RBAC: SetScopes routes through the same filterAllowedScopes
	// guard Issue uses, so an operator can't grant a scope they
	// don't themselves hold (e.g. a vendor_admin without
	// deploy.manage can't add deploy:link via an edit even if they
	// can edit the row). Tenant scoping matches Rotate/Revoke —
	// vendors can only edit tokens under their own tenant_id;
	// vendor_owner can edit any token.
	//
	// Survives server-to-server transfer automatically: scopes is a
	// plain []string field on the api_tokens collection, and the
	// transfer pipeline's syncAPITokens copies the whole doc
	// through normaliseDoc unchanged — so any scope edits ride
	// along to the destination without extra work or operator
	// intervention.
	//
	// UI: Save button stays disabled until the picker diverges from
	// the stored scope set, so a misclick can't trigger a pointless
	// round-trip + audit row.
	//
	// 3.1.105 (2026-06-09) — Owner column on the API Tokens table.
	//
	// Every row on WHM → Developer → API Tokens now shows WHO owns
	// the token. Three render states:
	//
	//   - "Platform admin" (blue chip) — for tokens created by the
	//     platform owner (vendor_owner role). Username deliberately
	//     hidden so vendors looking at WHM-visible rows don't see
	//     the admin's account name; privacy + clarity.
	//   - <Vendor display name> + @<username> subtitle — for tokens
	//     created by a vendor_admin. Lets the platform admin see at
	//     a glance which vendor each token belongs to without
	//     opening the audit log.
	//   - "—" — for tokens whose owning user has been deleted
	//     (rare; happens after a vendor account is removed).
	//
	// Backend: APIToken model gains transient `OwnerName` /
	// `OwnerUsername` fields (`bson:"-"`). APITokenService.List
	// resolves them via a single `$in` lookup on the users
	// collection — one mongo round-trip regardless of how many
	// tokens are listed. No N+1 fan-out. OwnerKind = "platform"
	// AND a defensive role==vendor_owner cross-check both map to
	// the "Platform admin" label so a row stamped with the wrong
	// kind still gets the correct display.
	//
	// Frontend: new Owner column inserted between Prefix and
	// Scopes; colSpan on the empty/loading rows bumped from 7 to
	// 8 to match. ApiToken type gains optional owner_name +
	// owner_username so non-WHM consumers (cPanel Developer
	// page, External API token listings if any) stay compatible
	// without a forced upgrade.
	//
	// 3.1.106 (2026-06-09) — Search + Owner filter on the API
	// Tokens table.
	//
	// Frontend-only. Natural follow-on to v3.1.105's Owner column:
	// once you can SEE who owns each token, you want to narrow the
	// list by owner. The Developer page screenshot showed many
	// tokens (Waapi, Restro, ERP-HR, Hospital, Hotel, Application,
	// ERP-HR again, …) spanning multiple vendors — finding "the
	// token Restro uses for deploy" took scrolling. This fixes it.
	//
	// Search input (debounce-free; the list is in-memory) matches
	// the operator's visual scan order: name, prefix, owner display
	// name, owner username, status, and any scope key on the row.
	// Clear button appears when search is non-empty.
	//
	// Owner pill row sits next to the search input — same shape as
	// the Domain Source filter from v3.1.88. Pills:
	//   - "All" + count
	//   - "Platform admin" + count (blue tint to match the Owner
	//     column's chip)
	//   - One pill per distinct vendor with at least one token
	//     (emerald tint, sorted alphabetically by display name)
	// A vendor with no tokens doesn't get a pill — the row stays
	// clean and the operator only sees options they can actually
	// use.
	//
	// Both filters compose. When the combined filter hits zero rows
	// the table shows a distinct "No tokens match the current
	// filter — Clear filter" empty state, not the generic "No
	// tokens yet" message from a fresh install. Pill row + search
	// only render when there's at least one token — clean install
	// stays uncluttered.
	//
	// 3.1.107 (2026-06-27) — Fix wrong-cert-served after server
	// migration: nginx server_name pollution + cert hygiene.
	//
	// Symptom: domains created via the API (e.g. lamda.thewaapi.com,
	// lamda.w.thewaapi.com) showed "SSL active" in the panel but the
	// browser got NET::ERR_CERT_COMMON_NAME_INVALID — nginx served a
	// DIFFERENT domain's cert. Root cause: an "alias" that is actually
	// another service's PRIMARY domain was linked onto a service, so its
	// name landed in that service's server_name under that service's
	// cert. nginx keeps the first-loaded block on the 0.0.0.0:443
	// server_name collision and serves the wrong cert; migration
	// recovery re-emitted the pollution faithfully.
	//
	// Fixes (source-level prevention):
	//   - AddAliasWithProject now rejects linking a domain that is
	//     already another service's primary_domain — stops the
	//     pollution at its source.
	//   - Server-transfer fresh-issue certbot pins --cert-name <domain>,
	//     so re-runs reuse the lineage instead of minting <domain>-0001…
	//   - mail.<domain> derivation strips an existing "mail." prefix
	//     (agent.MailHostFor) and SSL discovery excludes mail.* and
	//     -NNNN lineages, ending the mail.mail.mail.<domain> recursion.
	//
	// 3.1.108 (2026-06-28) — Source-agnostic mail log: capture EVERY
	// message, every source.
	//
	// Problem: the panel only "saw" mail through the Dovecot Sieve
	// delivery webhook, which fires once per message landing in a local
	// maildir. It was structurally blind to outbound mail, mail submitted
	// by third-party SMTP clients (Thunderbird, Outlook desktop, mobile
	// apps, external Laravel/Node/PHP/Python/Go/WordPress apps), and
	// API/sendmail-injected mail — so "emails sent from third-party
	// clients never appeared in the application's mail logs."
	//
	// Fix: new MailLogService tails /var/log/mail.log (rotation-safe
	// `tail -F`) and correlates Postfix's per-queue-id lines
	// (smtpd → cleanup → qmgr → smtp/lmtp/local/virtual delivery) into a
	// structured, tenant-scoped mail_logs collection capturing timestamp,
	// source (webmail / smtp-client / api-local / inbound-smtp), client +
	// IP, auth method/user, sender, recipient(s) with per-recipient status
	// + DSN + SMTP response, subject, message-id, content-type +
	// has-attachments, size, queue status, and direction. Subject +
	// Content-Type are surfaced via an idempotent Postfix header_checks
	// WARN map (logs only — never rejects). Exposed at
	// GET /api/v1/whm/email/logs (+ /logs/stats) for the owner and
	// GET /api/v1/cpanel/email/logs scoped to the caller's tenant domains.
	// 90-day TTL keeps the collection bounded.
	//
	// 3.1.109 (2026-06-28) — MongoDB administration surface + remote-access
	// parity + MongoDB 8.0.
	//
	// New WHM owner-only "MongoDB" admin page (parallel to the MySQL "Edit DB
	// Configuration" page) exposing, for the mongod the panel itself runs on:
	//   - Auth on/off (security.authorization) and templated mongod.conf
	//     (storage engine, cache, max conns, journal, profiling, bindIp).
	//   - Raw /etc/mongod.conf read/edit.
	//   - All-databases listing + super-admin (admin-db) user create/delete.
	//   - Restart mongod + graceful/forceful reboot (reuses existing endpoints).
	// Every mongod-mutating op goes through ConfigService.applyMongodChangeSafely:
	// back up mongod.conf -> apply -> restart -> health-check (systemctl
	// is-active) -> AUTO-ROLLBACK to the previous file if it doesn't come back,
	// so the panel can never be locked out of its own database (mirrors the
	// v3.1.108 header_checks validate-then-rollback). Identifiers reaching
	// `mongosh --eval` are isSafeDBIdent-whitelisted; the panel's own MONGO_URI
	// user and `admin` are undeletable. New routes under /api/v1/whm/config/
	// mongodb[/raw|/status|/databases|/users[/:username]] (reads at config.manage,
	// mutations add server.manage).
	//
	// Remote-access IP: per-database Remote Access already opens the firewall
	// (:3306 MySQL grant, :27017 MongoDB) — added the listen-address half so it
	// actually works: MySQL gains a `bind_address` field on the Edit DB Config
	// page (99-panel.cnf) and MongoDB gains the bindIp/"allow remote" control.
	//
	// Install/upgrade/migration moved to MongoDB 8.0: install.sh now (re)writes
	// the 8.0 apt repo for the box's real codename (focal/jammy/noble; 8.0 has a
	// noble repo, ending the noble->jammy workaround), detects an existing major
	// and performs an in-place 7.0->8.0 upgrade, then sets
	// featureCompatibilityVersion to the new major after auth is re-verified.
	// DEPLOYMENT.md + docker-compose (mongo:8.0) updated to match.
	//
	// 3.1.110 (2026-06-28) — Audit hardening: command-injection guards, mail-log
	// dedup fix, route + installer-path fixes.
	//
	// Security/bug fixes from the autonomous multi-agent audit (no feature
	// changes):
	//   - Command injection (audit §8): added shell-safe validators
	//     validator.IsSafeDNSName / IsSafeEmail and gated the service-layer
	//     sinks that interpolate user-supplied domain/email/hostname into
	//     `bash -c` (EmailService.CreateMailbox, DomainService.Create,
	//     DNSService.CreateZone, ConfigService.UpdateHostname). Rejects shell
	//     metacharacters at the create boundary, so single-create, bulk-upload
	//     and the programmatic API are all covered.
	//   - Mail log (BUG-1): the idle flusher no longer drops a still-queued
	//     (not "removed") entry from memory, so a deferred message retried after
	//     the 3-min flush updates the SAME log_key instead of creating a
	//     duplicate row + an orphaned phantom "stuck" row. Bounded by a 1-hour
	//     hard-age cap; long-deferred items are no longer re-upserted every tick.
	//   - Mail log (BUG-5): List/Stats now propagate the TenantDomains lookup
	//     error instead of swallowing it (transient DB faults surfaced as 500,
	//     not a misleading empty mailbox view).
	//   - Transfer (BUG-4): detectSourceIP prefers the apex A record over the
	//     first A in the zone, so the apex isn't left pointing at the source
	//     after an IP cutover.
	//   - Routing: cPanel GET /backups/schedules registered before /backups/:id
	//     (was 404ing as id="schedules").
	//   - Mail Suite installer: findMailSuiteSources searches the real
	//     /opt/serverpanel path (not just the legacy hyphenated /opt/server-panel).
	//
	// 3.1.111 (2026-06-28) — Migration fidelity: preserve app PORT on recovery.
	//
	// recoverApp (post-transfer app recovery) rebuilt the sp-app-<name>.service
	// systemd unit from the synced app record but omitted Environment=PORT=<port>
	// that the original AppService.Deploy stamps. Scaffolded Go/Python apps read
	// their listen port from $PORT (defaulting to :8080 when unset), so a migrated
	// Go app fell back to :8080 and crash-looped against the panel's own :8080.
	// recoverApp now re-stamps PORT into the unit env (node apps already received
	// it via the PM2 ecosystem). Found during the autonomous migration of the demo
	// environment (demo-erp Go app).
	//
	// 3.1.112 (2026-06-28) — Deep bug-hunt sweep: 29 confirmed fixes (4 critical,
	// 13 high, 8 medium, 4 low) from a multi-agent adversarially-verified audit.
	//
	// CRITICAL: (1) root command injection in CreateForwarder/applyForwarderToPostfix
	// (unescaped source+destinations into `echo '…' >> virtual_alias_maps`) — now
	// gated by validator.IsSafeEmail; (2) root command injection in UpdateSpamSettings
	// (unvalidated :domain path + whitelist/blacklist) — now IsSafeDNSName + glob-safe
	// validation; (3) empty refresh_token granted a session for an arbitrary active
	// user — RefreshToken()/Logout() now reject empty tokens; (4) shell injection +
	// cross-tenant read via unvalidated :domain in resources/bandwidth — shellQuote +
	// AssertOwnsDomain.
	// HIGH: B-06 duplicate <user>@localhost customer on migration (placeholder cleanup);
	// B-07/B-07b unscoped $unset encrypted_pass across ALL mailboxes (scoped to the
	// transfer's domains); B-11 mail-log tail started at EOF (now -n 5000 backfill);
	// terminal WS never re-checked suspended/deleted accounts; install-terminal WS was
	// unauthenticated (now owner/admin JWT); DNS UpdateRecord dropped priority/weight/
	// port/CAA edits; DatabaseService.Create lacked domain/vendor ownership assert
	// (cross-tenant provisioning); domain-less DBs invisible to their tenant (new owner
	// field + owner-OR-domain scoping); UpdateService env edits never reached the backend
	// (.env rewrite + unit regen); static-app vhost not rebuilt on migration; single Force-
	// SSL had no cert guard (502); ListUsers/ListAccessHosts skipped the ownership gate.
	// MEDIUM: mirrorPanelUsers self-referencing tenant_id; CAA emitted malformed when
	// caa_tag empty; password/role rotation not propagated to remote-access grants;
	// legacy GitHub-Deploy double-prefixed the systemd unit; runDeploy deleted the
	// monorepo root package.json; IssueLetsEncrypt SAN-expand short-circuit; cross-tenant
	// ResourceService.DomainUsage. LOW: OTP login bypassed brute-force lockout; isUserAllowed
	// cached negative on transient Mongo errors; mail-log held the parse mutex across the
	// Mongo upsert; IsSafeEmail over-strict (dotless/underscore domains) — widened.
	// The v3.1.111 BUG-1 flusher fix's residual (1h-cap duplicate) is closed by
	// recoverFirstSeen() keeping the log_key stable for deferred-then-retried mail.
	//
	// 3.1.113 (2026-06-28) — Real disaster recovery: whole-server backup +
	// restore, and the in-panel backup feature made to actually work.
	//
	// New whole-server DR (scripts/bzpanel-backup.sh / bzpanel-restore.sh, a
	// daily systemd timer, /etc/bzpanel/backup.conf) captures the panel's own
	// state that nothing backed up before: the serverpanel MongoDB DB,
	// /opt/serverpanel/.env (APP_ENCRYPTION_KEY), MySQL, mail + /etc/dovecot/users,
	// OpenDKIM keys, the PowerDNS sqlite store, the whole /etc/letsencrypt tree,
	// and all service configs. The bundle is AES-256 encrypted
	// (BACKUP_ENCRYPTION_KEY), shipped off-site via rclone (Google Drive / S3 /
	// B2) or FTP, and retained by count/age. Restore rebuilds a fresh box and
	// runs reassign-ip from the manifest's recorded old IP.
	//
	// ReassignServerIP now also rewrites AAAA records (inferred old IPv6 → this
	// host's IPv6), pure-ftpd ForcePassiveIP (+ service bounce), and uses a
	// boundary-aware SPF match so ip4:1.2.3.4 no longer mangles ip4:1.2.3.40.
	//
	// In-panel /backups fixes: per-domain "database" backup now dumps the real
	// MySQL/Mongo DBs from ColDatabases (was mongodump --db <domain>, a DB that
	// never exists); the email backup captures the live maildir under
	// /home/<owner>/mail (was the empty legacy /var/mail/vhosts); a "full"
	// backup surfaces side-archive errors instead of marking a half-backup
	// completed, ships ALL its archives off-site (not just files), and a "full"
	// restore reinstates DB/email/config (not files-only); storage=s3 is
	// implemented via rclone (was validated-but-dead); EncryptionPassword is
	// honoured (the docs' "AES-256-CBC" claim was false until now); and the
	// backup scheduler calls `bzpanel backup-run <id>` (the cron previously
	// pointed at a backup.sh that does not exist), enforces RetentionCount, and
	// removes its cron line on delete.
	// v3.1.114 — second autonomous audit/demo/migration/validation pass on the
	// 89.116.34.207 → 195.35.7.64 demo pair (2026-06-29). transfers/test-connection
	// now returns 400 (not 500) when the connectivity probe fails for caller-supplied
	// reasons (unreachable host / closed port / bad creds), matching the sibling
	// backups/test-connection so the transfer wizard shows an actionable message
	// instead of a scary INTERNAL_ERROR (API audit finding). No other code paths
	// changed; the run's headline outcomes (third-party SMTP logging confirmed
	// working end-to-end, full S1→S2 native transfer re-run with 14/14 steps and
	// verified parity, swap + mongod logrotate + metrics TTL hardening on both
	// boxes) are documented under docs/server-audit/.
	//
	// v3.1.115 — WHM Domains: right-click a row to open an "All Info"
	// detail modal. Shows every domain field (owner, status, source, env,
	// SSL/force-HTTPS, PHP, disk, domain type, document root, resolved IP +
	// match, registrar/registered/expiry/auto-renew, nameservers, last
	// checked, created, id) plus every per-row action (File Manager, Coming
	// Soon, Suspend/Unsuspend, Edit Registration, Document Root, Switch PHP,
	// Force HTTPS, Re-check, Visit, Delete) in one place. Implemented via a
	// new optional `onRowContextMenu` prop on the shared Table component
	// (suppresses the native context menu); no behaviour change for tables
	// that don't pass it.
	//
	// v3.1.116 — backups/test-connection now also returns 400 (not 500) on a
	// failed connectivity probe, mirroring the v3.1.114 transfers/test-connection
	// fix (caught by the round-2 verification sweep). The two sibling endpoints
	// now behave identically; HTTP 500 stays reserved for genuine server faults.
	//
	// v3.1.117 — DURABLE per-domain service attachment (replaces the fragile
	// alias_domains mechanism). Root cause it fixes: a domain attached to a
	// Deploy-Software service via the API was stored only in the service's
	// editable alias_domains array, with its upstream port re-derived on the
	// fly. Three failures fell out of that: (1) any service edit that re-sent a
	// stale alias list silently DROPPED the domain (the "added via API, works,
	// doesn't show" bug — the orphaned SSL vhost kept serving it); (2) the
	// SSL-issue flow wrote a SEPARATE per-domain vhost while the domain was
	// ALSO merged into the primary's server_name → "conflicting server name …
	// ignored"; (3) after migration/restore the port was gone so the wrong
	// (PHP-FPM placeholder) vhost got rebuilt. Fix: the binding now lives on
	// the Domain row — new Domain.proxy_service_id + Domain.proxy_port. An
	// attached domain gets its OWN reverse-proxy vhost + cert (no merge, no
	// collision) and every vhost-building flow (issue/revoke/force SSL,
	// restoreDomainBaseVhost, migration healMissingVhosts/healMissingSSLBlocks)
	// rebuilds it durably from the stored port. New ProjectService.AttachDomain
	// /DetachDomain replace AddAlias/RemoveAlias behind the panel + external
	// /link-domain API; SSL issue self-heals legacy alias rows onto the new
	// fields; migration re-links proxy_service_id by matching the carried port
	// to the destination service. Service edits can no longer drop a domain
	// (the link isn't in the editable array), and the panel renders each
	// service's domain list from Domain.proxy_service_id (ProjectService
	// .attached_domains). Validated end-to-end on the 89.116.34.207 →
	// 195.35.7.64 demo pair (projects + services + multi-domain attach,
	// migration, backup, restore).
	//
	// v3.1.118 — wire the durable attachment into EVERY multi-domain entry
	// point so the model is consistent end-to-end:
	//   - AddService (and therefore Provision, the New Project wizard, and CSV
	//     bulk add) now builds a PRIMARY-ONLY vhost and then durably ATTACHES
	//     each additional domain (its own reverse-proxy vhost + cert +
	//     proxy_service_id link) instead of merging them into the primary's SAN
	//     cert — no more merged-vs-standalone collisions; created domains show
	//     as attached_domains immediately and survive edits/migration.
	//   - Project Export + JSON ExportServices emit the UNION of legacy
	//     alias_domains and durably-attached domains, so export → import
	//     restores a project's full multi-domain wiring (Import / Import-JSON
	//     re-attach via AddService; Edit-JSON BulkUpdate re-syncs attached
	//     domains via attach/detach instead of re-merging through UpdateService).
	//   - WHM Edit Service modal gained a live Attach/Detach domain input
	//     (immediate API calls, never part of Save); the wizard's "Alias
	//     domains" became "Attached domains" and only accepts registered
	//     domains up front so a provision can't fail half-way.
	//   - External API docs (openapi.yaml, API-Reference.md) + the Postman
	//     collection updated for the link-domain durable-attach semantics +
	//     attached_domains on service objects.
	//
	// v3.1.118 — WHM MongoDB admin: multi-IP remote-access + richer super-admin
	// management.
	//   - Remote-access allowlist on the Mongo config page: a list of client
	//     IPs/CIDRs that open the firewall on :27017 (saved + revoked via
	//     ufw), reconciled without clobbering per-database access-host rules.
	//   - Super-admins can be created with MULTIPLE roles (incl. database-scoped
	//     "role@db"); each panel-created admin stores a reversibly-encrypted
	//     password so its connection URI can be revealed later, and the main
	//     (panel) admin's URI is derived live from .env.
	//   - Per-admin "connection URI", a min-one-admin delete guard, and a
	//     "rotate main admin" flow that creates a new credential, repoints
	//     /opt/serverpanel/.env (verify-then-commit), deletes the old account,
	//     and restarts the panel to reconnect.
	//
	// v3.1.119 — fix "Failed to save MongoDB config" (two root causes, both
	// verified live):
	//   1. The generated mongod.conf emitted storage.journal.enabled, which was
	//      removed in MongoDB 7.0 — mongod 7.0/8.0 refuses to start
	//      ("Unrecognized option: storage.journal.enabled"), so every save rolled
	//      back. The option is no longer written (WiredTiger always journals);
	//      cacheSizeGB is also clamped to >=0.25 so a blank field can't break boot.
	//   2. Restarting mongod cascade-restarted the panel itself (serverpanel
	//      Requires=mongod + Restart=always), killing the in-flight request.
	//      mongod is now restarted with --job-mode=ignore-dependencies (new
	//      agent.RestartServiceIsolated), and install.sh uses Wants=mongod (not
	//      Requires) so the cascade can't happen on fresh installs either.
	//
	// v3.1.120 — MongoDB databases now migrate AND back up (both paths were
	// silently dropping app data). Three root causes, all fixed:
	//   1. Server-Transfer skipped MongoDB entirely (disabled since v3.0.19
	//      because the panel mongo user lacks cross-DB privileges). Re-enabled:
	//      RemoteMongoDump now also tries the root 'admin' user (same password
	//      as the panel URI, created by install.sh) so it can dump any app DB,
	//      and the transfer loop migrates the selected/discovered Mongo DBs.
	//   2. RestoreMongoDB ran `mongorestore` with NO credentials, so it failed
	//      on every auth-enabled destination. It now authenticates as the admin
	//      user (URI fallback, then no-auth) — same derivation as the dump.
	//   3. The DR backup (bzpanel-backup.sh) captured only the 'serverpanel'
	//      panel DB. It now also enumerates + dumps every non-system app DB via
	//      the admin user (app__<db>.archive.gz); bzpanel-restore.sh restores
	//      them and no longer mis-selects an app archive as the panel brain.
	//   Net: a DB created via mongosh OR the WHM moves to a new server through
	//   both Server-Transfer and backup/restore.
	//
	// v3.1.121 — File Manager editor: Find + Find-and-Replace. Toolbar
	// "Find" button and Ctrl/Cmd-F (find) / Ctrl/Cmd-H (replace) open a bar
	// with match count + prev/next navigation, match-case, and Replace /
	// Replace-all. Find works in read-only view mode too; the replace row
	// is hidden when the file is read-only. Matches recompute from the live
	// buffer so replaces stay consistent.
	//
	// v3.1.122 — deployed app/project systemd units now cap crash-restarts
	// (StartLimitIntervalSec=300 + StartLimitBurst=5). A persistently-failing
	// app (e.g. one whose MongoDB credentials drifted from its .env) lands in a
	// visible `failed` state instead of crash-looping forever behind an nginx
	// 502 and burning CPU — the failure shows up in `systemctl status` instead
	// of hiding. Transient blips still get a few retries. Applies to newly
	// (re)deployed sp-app-* and sp-proj-* units.
	//
	// v3.1.123 — Mail Suite webmail now has Gmail/Zoho-style one-step login. The
	// user signs in with just their mailbox email + password; the backend
	// verifies those directly against the mail server over IMAP (the mailbox is
	// the source of truth), then find-or-creates the Mail Suite user and
	// attaches/refreshes their local "betazen" mailbox automatically — so the
	// same messages seen in Roundcube appear immediately with no separate
	// register or add-account step. A password changed on the server propagates
	// on next sign-in; an unreachable mail server returns 503 (not a misleading
	// "wrong password"). Self-registration link removed from the login screen.
	//
	// v3.1.124 — fix WHM frontend build failing on every deploy. The WHM app's
	// main chunk grew past ~2.1 MB, crossing vite-plugin-pwa/Workbox's default
	// 2 MiB precache ceiling; generateSW threw and failed the whole `vite build`
	// (exit 1), so `turbo build` errored and deploys silently kept the stale WHM
	// dist (backend advanced, WHM UI stuck a few versions back). Set
	// workbox.maximumFileSizeToCacheInBytes to 5 MiB so the main chunk precaches
	// and the build passes. (cPanel was unaffected — its bundle is ~1.2 MB.)
	//
	// v3.1.125 — harden Mail Suite's IMAP login verification so mailbox
	// credentials actually work against a real Dovecot. The first cut dialed
	// 127.0.0.1:143 in plaintext and ran LOGIN directly; Dovecot's secure
	// default (disable_plaintext_auth=yes) rejects LOGIN on a non-TLS 143
	// connection, so a correct mailbox password still returned "invalid email
	// or password". VerifyIMAPLogin now tries implicit-TLS (993), STARTTLS
	// (143) and plaintext in turn, only trusts an auth rejection over a secure
	// channel (→401) vs an unreachable listener (→503), and skips cert
	// verification for loopback (the local Dovecot presents its public mail
	// hostname cert, never one valid for 127.0.0.1).
	//
	// v3.1.126 — Mail Suite Flutter app: align the login screen with the
	// Gmail-style flow (email + mailbox password copy) and clean the app up on
	// Flutter 3.44 / Dart 3.12 — `flutter analyze` now reports zero issues
	// (was 7: 6 use_null_aware_elements auto-fixed via `dart fix`, 1
	// use_build_context_synchronously fixed by capturing ScaffoldMessenger
	// before the async gap). Dependencies refreshed within their existing
	// constraints; major-version bumps (firebase/flutter_html/…) deferred as
	// they need native config + on-device testing.
	//
	// v3.1.127 — Mail Suite can actually SEND and READ mail against a real
	// Dovecot/Postfix now, not just log in. Two loopback-TLS bugs: (1) sending
	// failed with "tls: failed to verify certificate: cannot validate
	// certificate for 127.0.0.1 … doesn't contain any IP SANs" because the SMTP
	// client STARTTLS'd to 127.0.0.1:587 and verified the local mail-host cert
	// against the loopback IP; (2) reading mail used a bare plaintext IMAPDial
	// that a secure Dovecot (disable_plaintext_auth) rejects. Both now go
	// through one hardened path: SMTP uses DialStartTLS/DialTLS with a
	// loopback-aware TLS config (skip verification for 127.0.0.1), and IMAPDial
	// shares imapConnectAuthed with the login check (implicit-TLS 993 / STARTTLS
	// 143 / plaintext fallback). External (non-loopback) hosts are still
	// verified normally.
	//
	// v3.1.128 — Mail Suite composer gets a real formatting toolbar. The body
	// was already a tiptap HTML editor (we send editor.getHTML()), but with no
	// visible controls it looked like a plain box, so nobody could format. New
	// MenuBar over the editor: bold / italic / strike / inline code, H1-H2,
	// bullet + numbered lists, blockquote, horizontal rule, links (add/remove),
	// image-by-URL, and undo/redo — all from StarterKit + the already-loaded
	// Link/Image extensions, no new dependency. Active-state highlighting per
	// button. Sent mail is real HTML; the classic keyboard shortcuts still work.
	//
	// v3.1.129 — Mail Suite: Gmail-style docked composer popup + richer external
	// mailbox setup. (1) The Compose button now opens a bottom-right docked
	// popup (bottom sheet on mobile) instead of navigating to a full page, so
	// you write with the inbox still behind you; ComposeForm is shared with the
	// /compose route. (2) The "Add a mailbox → External IMAP" form gains
	// one-click provider presets (Gmail / Outlook / Yahoo / Zoho / iCloud — fill
	// host+port+SSL, with app-password hints), a show/hide password toggle,
	// smart port defaults when toggling SSL (993/143, 465/587), and a "Test
	// connection" button backed by a new POST /accounts/test that verifies the
	// IMAP + SMTP credentials (reusing the hardened login/send paths) before
	// saving — returning a precise IMAP:/SMTP: error on failure.
	//
	// v3.1.130 — server transfer now carries Mail Suite. A new always-run
	// "Transfer Mail Suite" step (self-skips when the source has no
	// /opt/mail-suite, so no wizard checkbox and a no-op on cPanel/Plesk/bare
	// sources) migrates the install dir (binary + .env with the JWT secret /
	// panel service token + webmail dist), the systemd unit, and the nginx
	// vhost from the source, enables+starts the service, reloads nginx, and
	// upserts the mail_suite_deployments row so WHM → Mail Suite lists it.
	// Mailbox user rows re-provision on first IMAP login (the mailbox is the
	// source of truth), so functional continuity holds; signatures/forwarders
	// are the only soft loss. Same-domain transfers (the .env keeps its
	// PUBLIC_URL). Pairs with the v3.1.125 backup/restore coverage so every
	// server-move path (transfer, backup/restore) now includes mail-suite.
	//
	// v3.1.131 — fix mail-suite crash-looping after a transfer/restore. Found in
	// a live server-1→server-2 end-to-end test: the migrated /opt/mail-suite/.env
	// carried the SOURCE box's MongoDB password, which fails SCRAM auth on the
	// destination ("unable to authenticate ... SCRAM-SHA-256: AuthenticationFailed"),
	// so the copied binary restart-looped and never came up. Both server-move
	// paths now re-stamp the destination's own MONGO_URI into the mail-suite .env
	// (mail-suite shares the panel's serverpanel DB) right after copying it —
	// transfer_mailsuite.go via setEnvKeyLocal, bzpanel-restore.sh via setenvval
	// (mirroring the panel .env-merge the restore already did). Verified: mail-suite
	// comes up active + /healthz OK on the destination after the fix.
	//
	// v3.1.132 — Mail Suite signature editor is now a full WYSIWYG HTML editor
	// instead of a raw-HTML textarea. Extracted the composer's formatting
	// toolbar into a shared components/EditorMenuBar + a reusable RichEditor
	// (controlled tiptap editor), and wired it into Settings → Signatures — so
	// users format signatures visually (bold/italic/lists/headings/links/images/
	// …) exactly like the composer, no hand-written HTML. The composer now
	// imports the same shared MenuBar (no duplication).
	//
	// v3.1.133 — Mail Suite: email tracking + a fully Gmail-style composer, plus
	// the Sent-folder fix. (1) Per-mailbox tracking of delivery / open / click
	// (all ON by default, toggled under Settings → Tracking): the send path now
	// injects an open pixel and rewrites links through public /t/open + /t/click
	// beacons, persists a SentMessage record, and a Tracking tab shows per-message
	// open/click status. (2) The composer is now multi-window + minimizable —
	// open several "New message" popups side-by-side, each with Bcc, working
	// Reply/Forward prefill, and debounced auto-save to a server draft (resume
	// from the Drafts view). (3) Bug fix: sent mail now actually lands in the Sent
	// folder — the send path IMAP-APPENDs a clean copy (it never did before). (4)
	// Deliverability: outbound is now multipart/alternative (HTML + a generated
	// text part) with an explicit Message-ID.
	//
	// v3.1.134 — External-mailbox setup is now a 3-field flow. Picking a provider
	// (Gmail / Outlook / Yahoo / Zoho / iCloud, or "Other") auto-fills IMAP+SMTP
	// host/port/SSL and collapses those into an "Advanced" section, so all the
	// operator types is display name + email + password. The chosen provider is
	// highlighted, a green "✓ settings filled" confirmation shows, and the
	// auto-filled server fields stay one click away under Advanced (which "Other"
	// opens for a manual host). Username still defaults to the email server-side.
	//
	// v3.1.135 — Mail Suite: surface per-message open/click tracking directly in
	// the Sent folder list. Each sent message shows a green "opened N" and a blue
	// "N clicks" badge (matched to its SentMessage record by Message-ID), so
	// engagement is visible where you read your sent mail — not only under
	// Settings → Tracking. The data was already recorded correctly; this just
	// surfaces it.
	//
	// v3.1.136 — Mail Suite: Email Marketing groundwork — Contacts & Groups (the
	// first phase of the campaign system). New mail_contacts + mail_contact_groups
	// collections with full CRUD, CSV/paste import (tolerant upsert — skips bad
	// rows, never duplicates), group membership + live counts, and a public
	// one-click unsubscribe (/u/:token; GET shows a confirm page, POST unsubscribes
	// — so link-scanners can't auto-unsubscribe). New "Contacts" section in the
	// webmail (address book, groups rail, search/filter, import). Also hardens the
	// click tracker: rewritten links are now HMAC-signed and verified on /t/click,
	// closing an open-redirect hole (it no longer forwards to unsigned URLs).
	//
	// v3.1.137 — Mail Suite: fix folders (Sent/Spam/Trash/Drafts) showing empty
	// for EXTERNAL mailboxes (Gmail/Outlook/…). Their special folders aren't named
	// "Sent" etc. (Gmail's is "[Gmail]/Sent Mail"), so selecting the literal name
	// returned nothing. Now: (1) ListFolders classifies special folders by their
	// RFC 6154 SPECIAL-USE attributes (\Sent, \Junk, \Trash, \Drafts…), and (2) the
	// webmail resolves each logical folder to the account's real mailbox name via
	// /folders before selecting. Also: the Sent-copy IMAP APPEND now runs only for
	// local (betazen) mailboxes — external providers already auto-save sent mail on
	// send, so appending was creating duplicates.
	//
	// v3.1.138 — Mail Suite: open-tracking (the invisible image pixel) is now OFF
	// by default — mailboxes default to Delivery + link/click tracking only, so no
	// image is added to outgoing mail unless a mailbox explicitly opts in under
	// Settings → Tracking. (Click tracking only ever rewrites <a href> links, never
	// <img src>.) Existing mailboxes that already configured tracking keep their
	// settings.
	//
	// v3.1.139 — Mail Suite: the message view now shows an "Activity" panel below
	// a sent mail — sent time, status, and the open/click timeline (each event
	// with time + the clicked URL), looked up by Message-ID. New authed endpoint
	// GET /tracking/message?account_id=&message_id=.
	//
	// v3.1.140 — Contacts import now takes CSV/Excel files, not just pasted text.
	// The Import dialog gains an "Upload CSV / Excel" button (accepts .csv/.tsv/
	// .txt/.xlsx/.xls) and one-click "CSV" + "Excel" template downloads. CSV/TSV
	// is parsed natively (quoted "Roy, Amit" names honoured, header row ignored);
	// .xlsx/.xls parse via SheetJS lazy-loaded as its own chunk so it never bloats
	// the main bundle. Column 1 = email, column 2 = name; the loaded file shows a
	// "N contacts ready" preview, then imports through the existing
	// POST /contacts/import (dedup/upsert unchanged).
	//
	// v3.1.141 — Mail Suite: Email Campaigns (marketing) — Phase 2. Compose a
	// campaign, target one or more contact groups, and send it to their subscribed
	// contacts from a chosen mailbox — either "send now" or a "drip" (N emails
	// every 1m/5m/1h/… on a schedule). New mail_campaigns + mail_campaign_recipients
	// collections; a single background worker materializes one recipient per
	// contact (each with its own track_id for PER-RECIPIENT open/click tracking),
	// sends in batches with pacing, respects pause/resume/cancel and unsubscribes,
	// and resumes in-flight campaigns after a restart. Every campaign mail carries
	// a personalized body ({{first_name}}/{{name}}/{{email}}/custom fields), a
	// one-click unsubscribe footer + List-Unsubscribe header. New webmail
	// "Campaigns" section: list, compose/schedule editor, and a live analytics view
	// (sent/opened/clicked/unsub/failed + per-recipient status).
	//
	// v3.1.142 — Campaign worker: complete a campaign in the same batch that drains
	// its last recipient (instead of one idle tick later, up to 10s), and make the
	// completion/reschedule updates conditional on status still being "sending" so
	// a concurrent pause/cancel is never overwritten. Caught by the campaign E2E.
	//
	// v3.1.143 — Mail Suite webmail: modern glossy sky-blue redesign (first pass).
	// brand palette → sky blue, neutrals → slate (also adds the 400/600 shades some
	// views used); a soft sky-gradient app background; glossy gradient primary
	// buttons (inner highlight + hover lift/glow); softer layered card shadows;
	// sky focus rings; a frosted-glass top bar with a gradient "Betazen Mail"
	// wordmark; and a gradient sidebar with glossy active nav items. Pure
	// theme/token changes — no layout or behaviour change.
	//
	// v3.1.144 — fix external-mailbox inbox stuck on "loading…". An external
	// account (e.g. Gmail on imap.gmail.com:993) whose 993 connect failed
	// transiently fell through to imap.gmail.com:143 — a filtered port — and,
	// because go-imap's Dial has no timeout, blocked for minutes. Three fixes in
	// imapConnectAuthed: (1) the 993/143 fallback ladder now runs ONLY for the
	// local loopback Dovecot, never for external hosts (they expose one working
	// combo, usually 993 TLS); (2) all dials go through a net.Dialer with a 15s
	// timeout so a bad port fails fast instead of hanging; (3) a pure connection
	// failure retries the ladder once after a 600ms backoff, so a transient
	// provider throttle no longer flashes a spurious inbox error. Auth rejections
	// are unaffected (still an immediate 401).
	//
	// v3.1.145 — Mail Suite: pool IMAP connections so external mailboxes stop
	// re-authenticating on every request. Before, each folder/thread/message fetch
	// opened a fresh connection (TLS handshake + LOGIN + SELECT) — ~2s per request
	// against Gmail, which is why the inbox felt like it was "always loading".
	// IMAPDial now returns a keep-alive connection from a per-account pool (guarded
	// by a per-account mutex held until the caller's release(), so same-mailbox
	// requests serialize — IMAP is single-command). Reused connections are
	// liveness-probed with NOOP and reconnected if the server dropped them; a
	// background reaper closes connections idle > 5 min. Subsequent inbox loads now
	// reuse the authenticated session (SELECT + FETCH only), roughly halving the
	// latency, and open far fewer provider connections (fewer throttle 500s).
	//
	// v3.1.146 — Mail Suite campaigns: templates + richer analytics + redesign
	// pass 2. Reusable campaign templates (mail_campaign_templates + CRUD) with
	// "Save as template" / "Load template" in the campaign editor. The campaign
	// analytics view gains open-rate / click-rate / click-to-open cards (computed
	// from recipient stats). Redesign pass 2: a gentle per-route fade-up entrance
	// animation (keyed on the path so the stats poll doesn't re-trigger it).
	//
	// v3.1.147 — Campaigns can now target ALL contacts, not just groups. The New
	// Campaign editor gets a Recipients toggle — "Selected groups" vs "All
	// contacts" (with a live ~total estimate) — so you can blast every subscribed
	// contact without first bucketing them into a group. Campaign.AllContacts is
	// persisted; Start() materializes recipients from every subscribed contact
	// when set (else the group $in), and create/update no longer require a group
	// as long as All-contacts is chosen. Unsubscribed/bounced contacts are still
	// skipped (status: subscribed filter).
	//
	// v3.1.148 — Campaign open tracking + full per-recipient analytics. Campaign
	// mail now ALWAYS embeds the 1x1 open pixel in the footer (open tracking is the
	// point of a campaign) + rewrites links for clicks — so "Opened" is no longer
	// stuck at 0. Links are rewritten before the unsubscribe footer so the unsub
	// link itself isn't click-tracked. The campaign detail now shows unique AND
	// total for opens/clicks, and each recipient row expands to its full open/click
	// TIMELINE (which link, when) via new GET /campaigns/:id/recipients/:rid/events.
	//
	// v3.1.149 — WHM + cPanel panel: sky-blue re-theme. The shared Tailwind preset's
	// brand palette shifts from indigo-blue to sky (matching the Mail Suite webmail),
	// re-theming every brand-* usage across both panels + the shared UI components at
	// once; the dark surfaces are nudged a touch bluer, and the shared primary Button
	// becomes a glossy sky gradient with an inner highlight + hover glow. (Frontend
	// theme only — a full dark→light conversion is a separate, larger job.)
	//
	// v3.1.150 — Mail Suite: read-through inbox cache so external (Gmail) folders
	// stop showing "loading…" on every open. GET .../threads page 1 now serves
	// message headers instantly from a new mail_header_cache collection when
	// present, and refreshes from IMAP in the background (deduped per account+folder,
	// only when >20s stale); a cold cache fetches live once then stores it.
	// Flag/move actions kick a refresh so the cached list stays accurate. The webmail
	// also does one silent re-fetch ~2.8s after load to pick up the background sync.
	//
	// v3.1.151 — Mail Suite: phone/browser push notifications for new mail. A
	// standard Web Push (VAPID) stack: the webmail registers a service worker and
	// subscribes (Settings ▸ Notifications), and a background poller checks each
	// subscribed user's INBOX via a cheap IMAP STATUS (UIDNEXT high-water mark in a
	// new mail_notify_state collection) and pushes "New mail — <from> — <subject>"
	// to every subscribed browser via webpush-go, pruning dead endpoints. New
	// endpoints: GET /push/vapid, POST /push/{subscribe,unsubscribe,test}. Enabled
	// when VAPID_PUBLIC/VAPID_PRIVATE are set; a matching favicon.svg also fixes the
	// webmail's previously-404 tab icon. (Firebase Admin service-account stored for
	// the future Flutter/FCM mobile path — not wired yet.)
	//
	// v3.1.152 — push notifications, zero-config rollout. When no VAPID keypair is
	// configured, the mail-suite now auto-generates one on first boot and persists it
	// in Mongo (mail_settings), so Web Push works out of the box on every server —
	// new or existing — with no per-box env and no secret committed to the repo; set
	// VAPID_PUBLIC/PRIVATE to pin/rotate a specific pair. Bigger: `bzpanel deploy`
	// (aka `bsp upgrade`) now ALSO rebuilds the Mail Suite (webmail + backend) and
	// restarts it, so a single upgrade command ships the panel AND the Mail Suite
	// instead of leaving mail-suite on its old build. Both mail-suite artifacts build
	// before anything live is swapped, so a build failure never disturbs the running
	// service or blocks the panel deploy.
	//
	// v3.1.153 — Mail Suite deep audit: 30 confirmed bugs fixed across backend +
	// webmail + the Flutter app (found via a multi-agent audit, each adversarially
	// verified, then fixed + re-tested green). Highlights: (HIGH) a nil IMAP
	// envelope no longer panics the whole server from the new-mail poller; Trash/
	// Spam moves resolve to the provider's REAL mailbox (Gmail "[Gmail]/Trash",
	// Outlook "Deleted Items") instead of a literal that never existed; tracked
	// links are HTML-unescaped before signing so multi-parameter (UTM) URLs survive
	// the click redirect; campaign Start is an atomic draft→sending claim (no more
	// double-send on a double-clicked Send); a transient mailbox-lookup error no
	// longer permanently fails an in-flight campaign; the Flutter Android build now
	// enables core-library desugaring (was failing to build/run at all). (MEDIUM/
	// LOW) "Starred" is a real virtual folder (INBOX \Flagged search); attachment
	// indicator now populated; @tailwindcss/typography installed so email bodies/
	// compose/signatures actually render styled; logout revokes the server-side
	// refresh token; guarded JSON.parse of the persisted user; contacts search no
	// longer races two requests + clamps the page; compose no longer orphans a
	// draft when sending mid-autosave; push test count reflects real deliveries;
	// and a batch of handlers now return 404/400/409/500 correctly instead of a
	// blanket 404 that masked real errors.
	//
	// v3.1.154 — Mail Suite mobile parity + mobile push. Flutter app: fixed the #1
	// login failure (defaulted to localhost / users guessed the wrong host) — the
	// field is now "Mail Suite URL" defaulting to mail-panel.betazeninfotech.com,
	// with a clear "couldn't reach the server" message on a wrong/unreachable host.
	// Brought the app to webmail parity: a multi-account switcher in the inbox
	// drawer (switch + add account), the virtual Starred folder, and new Contacts
	// and Campaigns screens (list/search/add/delete contacts; campaign list with
	// live send-progress, open/click stats, pause/resume/cancel). Backend: FCM
	// (Firebase HTTP v1) dispatch for the new-mail poller so REGISTERED MOBILE
	// DEVICES get pushed too, not just browser Web Push — the poller now also polls
	// device-owning users and sends to both. Enabled when FCM_CREDENTIALS_FILE
	// points at a Firebase service-account JSON. (Requires the Firebase Cloud
	// Messaging API to be enabled for the project + the SA granted the sender role.)
	//
	// v3.1.155 — Flutter add-mailbox parity: the External IMAP form now has the
	// same provider quick-setup as the webmail — pick Gmail / Outlook / Yahoo /
	// Zoho / iCloud (or Other) and the IMAP/SMTP host+port+SSL auto-fill, with the
	// provider's app-password note; the user just types email + password. Toggling
	// SSL also snaps the port (993/143, 465/587) like the webmail.
	//
	// v3.1.156 — Flutter: fix the intermittent "No mail account selected" on the
	// inbox. Cold start fires AccountService.load() fire-and-forget while the inbox
	// renders immediately, so it raced to fetch folders before any account existed.
	// The inbox now ensures accounts are loaded (showing a spinner, not the empty
	// error, while a load is in flight), self-heals via an AccountService listener
	// when the account lands or is switched, and Retry now reloads the ACCOUNTS too
	// (previously it only re-fetched folders, so a failed cold-start account load
	// could never recover).
	//
	// v3.1.157 — Flutter: fix the intermittent FCM device-token registration (and
	// other cold-start API) failures. The backend rotates refresh tokens (single
	// use), but the Flutter api_client didn't dedupe concurrent refreshes — so on
	// cold start when accounts.load + the FCM device register + folders all hit an
	// expired access token at once, they each tried to redeem the SAME refresh
	// token; one won and the rest got "invalid token" (the app logged exactly that
	// on FCM register → the device never subscribed → no mobile push). Concurrent
	// 401s now share ONE in-flight refresh (like the webmail), then all retry with
	// the new token; the FCM register also gets a couple of short retries. Verified
	// the rotation race (3 concurrent refreshes → 1×200, 2×401) then fixed.
	//
	// v3.1.158 — Flutter: fix the inbox stuck on an infinite loading spinner. The
	// previous account-load handling set the spinner and RETURNED when a
	// background load was in flight, relying on a listener to fetch — but a
	// failed/empty background load left nothing to fire it, spinning forever; a
	// hung /folders request (no HTTP timeout) could also spin forever. Now:
	// AccountService.load() is deduped so the inbox can AWAIT the shared cold-start
	// load and always reach a definite outcome; every HTTP request has a 30s
	// timeout (a hang becomes a retryable error, not a spinner); folder/message
	// fetches catch ALL errors (not just ApiException) so any failure shows a Retry
	// instead of a silent empty/spinner; and a session that's truly expired (a 401
	// surviving the refresh-retry) signs out to Login instead of a misleading
	// "No mail account selected".
	//
	// v3.1.159 — Flutter inbox: auto-retry the initial account load (up to 3x with
	// backoff) so a transient first-request failure on cold start loads the inbox
	// first-try instead of stranding on "No account" until the user taps Retry.
	// Verified the full app on a physical device (inbox, multi-account switcher,
	// Starred, Contacts, Campaigns + stats, External IMAP provider presets).
	//
	// v3.1.160 — Flutter notifications: complete the foreground/background/
	// terminated handling that was foreground-only. Now: an explicit high-
	// importance Android channel ("mail_default", matching the backend's FCM
	// payload) is created up front so OS-displayed background/terminated
	// notifications pop as heads-up on Android 8+; a top-level background handler
	// is registered before runApp; tapping a notification routes to the inbox in
	// every state (onMessageOpenedApp + getInitialMessage + local-notification tap,
	// via a global navigator key); iOS foreground presentation is enabled; and
	// Settings gains "New-mail notifications → send a test" so delivery can be
	// verified on-device without waiting for a real push. (Actual push DELIVERY
	// still needs the Firebase Cloud Messaging API enabled + the backend deployed.)
	//
	// v3.1.161 — Mobile push, easy enable: FCM_CREDENTIALS_FILE now defaults to
	// /opt/mail-suite/fcm-service-account.json, so turning on mobile push is just
	// "drop the Firebase service-account JSON at that path + restart mail-suite" —
	// no .env edit. A missing file logs at info ("mobile push disabled — drop the
	// service-account here to enable"), not as an error.
	//
	// v3.1.162 — External API: the programmatic POST /api/v1/external/domains
	// handler now validates the request (validator.Validate) like the WHM handler
	// and the other programmatic endpoints already do. Previously a missing/invalid
	// `user` fell through to a confusing "user account '' not found" from the
	// service layer instead of a clean 400 naming the missing field. Found while
	// live-testing the External API token flow on both demo servers (auth + scope
	// enforcement verified: bad token→401, valid→200, missing-scope→403).
	//
	// v3.1.163 — Cross-tenant isolation hardening across three surfaces, driven by
	// a live "deploy: failed / project belongs to a different tenant" report on a
	// vendor subdomain that was already verified + SSL'd:
	//
	//   1. Deploy link (the reported bug). A Deploy Software project whose
	//      tenant_id was never stamped (owner-created, or its linux `user` didn't
	//      resolve so BackfillProjectOwnership skipped it) was UN-LINKABLE by any
	//      tenant-scoped caller — assertCanLinkAliasOnService returned
	//      ErrCrossTenantProject for every zero-tenant project. Now the link
	//      succeeds AND self-heals the tenant stamp, but ONLY when the caller
	//      demonstrably owns the project (owner_user_id match, or its `user`
	//      resolves into the caller's tenant); a genuine other-tenant / owner-only
	//      project still fails closed. BackfillProjectOwnership gained a second
	//      pass that heals zero-tenant projects from owner_user_id at boot.
	//   2. External API IDOR. /external/email/:domain/* and /external/ssl/:domain/*
	//      now sit behind RequireDomainOwnership(:domain) so a token can only touch
	//      its own tenant's domains (RequireTokenScope only proved the token HELD
	//      the scope). resolveMailboxID rejects a cross-domain :addr;
	//      DeleteForwarderInDomain scopes the global forwarder id to :domain.
	//   3. Backups IDOR. Every by-id backup op (Get/Download/Delete/restore) and
	//      Create/Restore(upload,remote) now enforce tenant ownership of the
	//      target user/domain — previously a customer could back up + download,
	//      or restore over, another tenant's /home and databases.
	//
	// Also: server-to-server transfers now report the HONEST terminal status —
	// "partial" when any step failed or items were dropped — instead of always
	// "completed" (the failedSteps counter was declared but never incremented).
	// And POST /whm/config/reassign-ip is now gated on server.manage like its
	// blast-radius siblings, not the group-default config.manage.
	//
	// v3.1.164 — Developer page: API tokens now have a "Delete" action alongside
	// Rotate/Revoke. Revoke only flips status (keeps the row + audit trail);
	// Delete hard-removes the row so operators can clear dead / rotated-away /
	// orphaned tokens (e.g. tokens left pointing at deleted vendor tenants) out of
	// the list — previously a revoked token was stuck on the page forever with
	// only a Rotate button. New DELETE /:id/permanent route (distinct from the
	// soft-revoke DELETE /:id); same tenant guard as Revoke so a vendor can only
	// delete tokens in their own tenant.
	//
	// v3.1.165 — Developer page: the Create-token and Edit-scopes modals gained a
	// one-click "Select all / Clear all" toggle (with an N/total counter) plus a
	// per-group "all/clear", so granting a token every scope no longer means
	// ticking ~13 checkboxes by hand. Frontend-only; no API change.
	//
	// v3.1.166 — Transfer wizard: fix "Connect & Discover" returning 504.
	// Discovery took ~90s against a real source (18 accounts / 312 domains /
	// 936 nginx vhosts), so anything proxying the panel gave up first and the
	// operator saw a bare "Discovery failed". Three causes, all fixed:
	// (a) each of the 15 probes opened its own SSH connection — ~2s of
	// handshake apiece, ~28s total — so the pass now dials ONCE and fans the
	// probes out over multiplexed channels; (b) DiscoverDomainSettings forked
	// ~12 processes per vhost file (~11k processes, measured 30-51s) and is
	// now a single awk pass, verified to emit byte-identical rows in 1.8s;
	// (c) DiscoverLinuxUsers ran an unbounded "du -sb" per account across
	// 182 GB, now budgeted per-account and overall. Discovery also carries a
	// hard 40s budget and returns a flagged partial result with per-probe
	// warnings instead of hanging, SSHCommand honours context cancellation
	// (ssh.Dial previously ignored it and could block 30s past a deadline),
	// and the WHM axios client no longer waits forever with no timeout.
	// Measured end to end on the source that failed: 90s -> ~17s.
	//
	// Also fixes React error #300 on the WHM login page: the
	// "already authenticated" redirect guard sat ABOVE ten hooks, so the
	// re-render triggered by a successful login ran fewer hooks than the
	// previous one and React tore the tree down — a blank panel right after
	// sign-in. The guard now sits below every hook.
	//
	// v3.1.167 — WHM Terminal: fix "Connection error. / Connection closed."
	// with no explanation. Two faults, both confirmed against the running
	// panel (the WebSocket path itself is fine — nginx and the handler
	// complete a 101 upgrade correctly):
	//
	// (a) The terminal authenticates with the access token in a query
	// parameter. Access tokens live 15 minutes and the API client only
	// renews them reactively on a 401 — but a WebSocket never gets a 401,
	// and the Terminal page issues no API call of its own, so nothing
	// renewed the token on its behalf. Opening the terminal on a tab left
	// idle handed the server a stale token every time. The page now renews
	// before connecting when the token is spent, and retries once if the
	// server rejects it mid-flight.
	//
	// (b) Every rejection did WriteMessage followed immediately by Close,
	// which tears down TCP without a WebSocket close handshake. The browser
	// sees an abnormal 1006 closure, fires onerror before onclose, and
	// routinely discards the explanatory frame still in flight — so the
	// reason never reached the operator. Rejections now send a real close
	// frame carrying a private-range code (4401/4403/4404/4405/4500) and a
	// reason string, and the frontend renders that instead of a generic
	// line (including specific advice for 1006, which is what a proxy that
	// refuses WebSocket upgrades looks like).
	//
	// v3.1.168 — Server transfer: fix MongoDB databases discovering as ZERO
	// (so the transfer moved none of them). A Betazen source runs mongod
	// with auth enabled; only an admin-scoped user can listDatabases across
	// tenant DBs, but DiscoverDatabases tried unauthenticated mongosh (fails
	// under auth) then the DB-scoped panel user (Mongo's authorizedDatabases
	// behaviour returns only "serverpanel", which is then skipped) — so it
	// reported 0 on every standard install. It now derives an admin URI from
	// MONGO_URI (username -> admin, /admin?authSource=admin, same password),
	// exactly as the panel's own mongoEvalOut does, before degrading to the
	// raw URI and a no-auth connection. Verified live against a real source:
	// 0 -> 90 databases discovered, and admin-auth mongodump produces valid
	// archives for both panel-tracked and untracked tenant DBs. The dump /
	// restore / user-recreate machinery downstream was already correct; the
	// empty discovery list was the sole reason nothing transferred.
	//
	// v3.1.169 — Server transfer: transfer ALL MongoDB databases, stop
	// filtering them by linux-username prefix. When the wizard sent no
	// explicit MongoDB selection, the LinuxUsers cascade filled the list by
	// matching a `<username>_` prefix — but Mongo database names don't
	// encode ownership that way (tenant-code prefixes like KZ90NG0B5C94_ibk,
	// names that differ from the username like betazen_website /
	// sonia_enterprise / waapiapp, and standalone DBs like cdn /
	// employee_monitoring). On a real 90-database source this silently moved
	// only 72 and dropped 18 with no error. Mongo is now treated as a
	// server-wide resource: an empty selection means "all discovered
	// databases", and an explicit wizard selection is still honored as-is.
	// MySQL keeps its prefix cascade (its <user>_db naming is reliable).
	//
	// v3.1.170 — Server transfer: migrate MongoDB USER ACCOUNTS (with their
	// existing passwords), not just data. Previously the transfer only
	// recreated users the panel's `databases` collection tracked, so on a
	// real 90-database source only 3 databases arrived with a working login
	// and 87 had data but no user — every app on them failed to
	// authenticate. The transfer now reads admin.system.users on the source
	// (agent.RemoteMongoUsers, admin-scoped URI) and copies each database's
	// user documents verbatim to the destination
	// (agent.RestoreMongoUsers) — including the SCRAM credential hash — so
	// every user keeps its ORIGINAL password and migrated apps connect with
	// no change. Direct copy is used because createUser only accepts a
	// plaintext password, which a migration doesn't have; the destination
	// user cache is invalidated so accounts work without a mongod restart.
	// The panel-record path remains a fallback. Verified end to end: a
	// dropped user restored from its exported document authenticates with
	// its original password (UUID userId and both SCRAM-SHA-1/256
	// credentials round-trip correctly).
	//
	// v3.1.171 — Server transfer: preserve Deploy-Software ATTACHED DOMAINS.
	// A deployed app's additional domains were carried across only as the
	// service's legacy alias_domains array, which the current model treats
	// as fragile — each domain ended up BOTH merged into the primary's
	// server_name AND given its own vhost by the domain sync, so nginx
	// logged "conflicting server name … ignored" and the UI (which derives
	// attached domains from proxy_service_id) rendered them as detached /
	// removed. The transfer now runs durablyAttachAliasDomains after the
	// project_services sync: for every synced service it stamps the durable
	// proxy_service_id + proxy_port on each alias domain, drops the
	// alias_domains entry, and builds the domain's own reverse-proxy vhost —
	// the same thing AttachDomain does. Attached domains now survive a
	// migration as first-class, correctly rendered links.
	//
	// v3.1.172 — Attach-domain: stop leaving a "conflicting server name" in
	// nginx. When a domain that was a legacy alias_domain is attached to a
	// service (AttachDomain, and the migration's durablyAttachAliasDomains),
	// the code pulled it from the alias_domains array but never rebuilt the
	// PRIMARY service vhost — so the domain stayed in the primary block's
	// server_name AND got its own reverse-proxy vhost, and nginx logged
	// "conflicting server name … ignored". Both paths now rebuild the
	// primary vhost with the reduced alias set (reconcileVhostFor) right
	// after the pull, so every attached domain lives in exactly one server
	// block. Only triggers when the domain actually was an alias, so normal
	// attaches don't pay an extra nginx reload.
	//
	// v3.1.173 — nginx reloads: self-heal an ORPHANED master. After a
	// window where `nginx -t` was briefly invalid (e.g. a transient
	// "duplicate default server" during a deploy), a leftover master can
	// keep holding :80/:443 while `systemctl reload` (SIGHUP) reaches only
	// the systemd-tracked master — so every freshly-written vhost silently
	// never takes effect and nginx keeps serving the OLD config. Symptom:
	// an attached/migrated domain serves its stale "Welcome to your new
	// website!" placeholder even though `nginx -T` shows the correct
	// reverse-proxy on disk; no reload fixes it, only a full restart does.
	// ReloadNginx now detects a duplicate master (two `nginx: master
	// process` instances) after a successful reload and escalates to a
	// restart, and EnsureNginxHealthy does the same on boot. Keyed on
	// master count (a SIGHUP reload never spawns a second master), so it's
	// a no-op in the healthy single-master case and every normal reload.
	//
	// v3.1.174 — FIX the v3.1.173 orphan-master guard, which caused an
	// nginx-restart feedback loop. `systemctl restart` cannot reap a
	// systemd-untracked orphan master, so the ">1 master" condition never
	// cleared; with the background SSL sweep calling ReloadNginx every few
	// seconds, nginx was restarted on a loop (brief MainPID=0 outage each
	// cycle). consolidateOrphanNginxMaster now KILLS the non-MainPID
	// (orphan) masters directly instead of restarting — it converges (one
	// master after the first call, no-op after), never touches the socket-
	// holding MainPID (zero downtime), and breaks the loop.
	//
	// v3.1.175 — REVERT the v3.1.173/174 orphan-master guard entirely. It
	// counted nginx masters with `ps -eo pid,args | awk '/nginx: master
	// process/'`, which substring-matches ANY process whose command line
	// contains that string — including admin debug shell one-liners and the
	// guard's own wrapper — not just real nginx masters. That false-match
	// made the guard see phantom "orphans": v3.1.173 restart-looped nginx,
	// v3.1.174 killed innocent matching processes. The symptom it was meant
	// to fix (an attached/migrated domain serving its stale placeholder) was
	// really caused by a transient "duplicate default server" that made
	// `nginx -t` fail so `systemctl reload` was skipped — already handled by
	// fixing the duplicate; nginx had exactly one healthy master throughout.
	// ReloadNginx / EnsureNginxHealthy are back to their simple, correct form.
	//
	// v3.1.176 — Migration no longer DESTROYS webmail-SSO credentials it
	// can't re-key. reencryptSyncedMailboxes used to $unset encrypted_pass
	// whenever the source JWT_SECRET was unreadable (e.g. the source box was
	// already torn down) or an individual cipher wouldn't decrypt. That blob
	// is the only copy of the mailbox password on the destination, so wiping
	// it made webmail SSO permanently unrecoverable and forced a password
	// reset on EVERY migrated mailbox — users then had to reconfigure every
	// mail client. Both paths (and HealStaleSSOEncryption) now PARK the blob
	// in Mailbox.legacy_encrypted_pass and only clear the active field, so
	// the panel still shows its clean "reset password to enable SSO" CTA
	// while the recovery door stays open. New
	// EmailService.RekeyLegacyMailboxes + `bzpanel rekey-mail-sso <SECRET>`
	// (or --from-env <old .env>) re-seals every parked blob under this
	// panel's key: SSO is restored with zero password resets. Idempotent and
	// non-destructive — blobs that don't decrypt stay parked, so retrying
	// with a different key is free.
	//
	// v3.1.177 — Server transfer silently broke certificate AUTO-RENEWAL
	// box-wide. ExportSSLFromRemote tarred /etc/letsencrypt with
	// -h/--dereference, so live/<d>/{cert,chain,fullchain,privkey}.pem landed
	// on the destination as REGULAR FILES instead of symlinks into archive/.
	// nginx serves those fine, so nothing looked wrong — but `certbot renew`
	// skips every one of them ("expected /etc/letsencrypt/live/<d>/cert.pem to
	// be a symlink"). On a live migrated box this left 325 of 633 certs unable
	// to renew, heading for mass expiry with certbot.service silently failing.
	// The tar also never included accounts/, so even parsable configs failed
	// with "Account ... does not exist". Fixes: drop -h (archive/ rides along
	// in the same tar, so the relative symlinks resolve) and ship accounts/,
	// merged with `cp -a` so the destination's own account survives. New
	// `bzpanel repair-ssl-links` retro-fixes already-migrated boxes — it only
	// relinks when the archive file is byte-identical to what is currently
	// served (so the live cert never changes), backs up originals, and
	// repoints renewal configs whose account id is absent from disk.
	//
	// v3.1.178 — The panel vhost's host guard silently blocked Let's Encrypt
	// HTTP-01 validation. buildPanelVhost puts an
	// /.well-known/acme-challenge/ location at the top (commented "stays
	// accessible regardless of host so renewal works for any cert whose A
	// record points here") and then emits hostGuard's
	// `if ($host !~* ^(panel|ip)$) { return 404; }` right below it. A
	// server-level if/return runs in nginx's REWRITE phase — before any
	// location is selected — so the guard 404'd the challenge too. Every
	// hostname without its own vhost (mail.<domain> and friends, which land on
	// this default_server) therefore failed renewal with "Some challenges have
	// failed" and expired. Observed on a migrated box: 19 mail.* certs stuck
	// unrenewable. hostGuard now exempts the ACME path via the flag-variable
	// idiom (nginx forbids nested ifs); install.sh's two inline copies of the
	// same guard were fixed identically so fresh installs match.
	//
	// v3.1.179 — scripts/*.sh were committed 100644, so the DR backup could
	// never run. systemd invokes ExecStart=/opt/serverpanel/scripts/
	// bzpanel-backup.sh directly; without the executable bit that is
	// 203/EXEC, and bzpanel-backup.service sat in `failed` — no
	// disaster-recovery backups at all, silently. `chmod +x` on the box only
	// helps until the next `bsp upgrade`, because git checkout restores the
	// recorded mode and re-breaks it. Fixed at the source: bzpanel-backup.sh,
	// bzpanel-restore.sh, mail-diagnose.sh and reconcile-email.sh are now
	// 100755 in the index, so every checkout lands executable.
	//
	// v3.1.180 — Webmail-SSO recovery via the public API, with an audit
	// trail. After a migration that couldn't re-key encrypted_pass, the only
	// way to re-enable a mailbox's one-click SSO is to set a fresh password.
	// The public reset endpoint (POST /api/v1/external/email/:domain/
	// mailboxes/:addr/password) now accepts an EMPTY password: the server
	// generates a strong one and returns it as `generated_password`, so an
	// integrator can recover SSO in a single call. Every reset — API, panel,
	// or CLI — now stamps password_set_at / password_set_via / password_set_by
	// on the mailbox row (provenance derived from the authenticated caller,
	// never the request body), so `password_set_via:"api"` is an auditable
	// record of exactly which mailboxes were touched through the public API.
	// Mailbox list/get responses carry a derived `sso_ready` flag so a
	// consumer can see at a glance which mailboxes still need a reset. Setting
	// a password also clears any parked legacy_encrypted_pass, since the fresh
	// credential supersedes it.
	//
	// v3.1.181 — Domain-create now ensures the Linux system user exists before
	// it chowns the domain directory. A panel account migrated from another
	// server keeps its mongo `users` row, but the transfer doesn't always
	// recreate the matching system user on the destination — so the first
	// "Add Domain" under such an account died with
	// `failed to create domain directory: … chown: invalid user: '<u>:<u>'`
	// (CreateDomainDirectory → EnsureWebPerms). DomainService.Create now calls
	// the idempotent ensureUser() (`id` → `useradd -m -s /bin/bash`) — the
	// same guard the app / project / backup provisioning paths already run;
	// domain-create was the lone flow that skipped it.
	//
	// v3.1.182 — ensureUser now reclaims ownership of a pre-existing home when
	// it creates the account. `useradd -m` only chowns a home it CREATES; if
	// /home/<user> was already there — left root-owned by an operation that
	// ran before the account existed (a pre-fix provision that made the
	// docroot or ran npm as root) — those files stayed root-owned, and the new
	// account couldn't write its own home. Symptom: a Deploy-Software build
	// died at `npm install … EACCES … /home/<user>/.npm … errno -13`. A
	// one-shot `chown -R <user>:<user> /home/<user>` at creation makes the
	// account usable immediately.
	//
	// v3.1.183 — Cloudflare DNS integration (additive; PowerDNS stays default).
	// A new, centralized Cloudflare surface layered onto the existing panel
	// without changing any current behaviour:
	//   - Centralized account config (WHM → Settings → Cloudflare): one
	//     account-level API token, AES-GCM encrypted at rest under
	//     APP_ENCRYPTION_KEY (same scheme as the SMTP password / GitHub PATs)
	//     and NEVER echoed back — GET returns has_token + a masked preview.
	//     server_config singleton `_id:"cloudflare"`. Read-only token-verify
	//     connection test hits Cloudflare's real /user/tokens/verify.
	//   - Cloudflare v4 REST client (pkg/cloudflare): zones + DNS record CRUD,
	//     pagination, exponential backoff honouring Retry-After on 429/5xx,
	//     structured APIError decoding.
	//   - Per-domain provider seam (DNSProvider): additive DNSZone.Provider +
	//     cf_zone_id / cf_nameservers / sync_state, and DNSRecord.cf_record_id /
	//     proxied / managed_by. Connect finds-or-creates a zone (never
	//     duplicates); record delete requires ?confirm=true (approval gate).
	//   - Background local→Cloudflare sync jobs (cloudflare_sync_jobs) cloning
	//     the SSL-bulk-job pattern: durable Mongo-doc progress + event stream,
	//     poll + cancel + boot-recovery. Mail records (MX/SPF/DKIM/DMARC/mail-A)
	//     are classified and never proxied or deleted; the sync preserves an
	//     existing record's proxied state and normalizes TXT quoting so it
	//     never disables the orange-cloud or creates duplicate SPF/DKIM/DMARC.
	//   - Stable server identity (servers collection: server_id UUID +
	//     ip_history), seeded at boot; ReassignServerIP now appends ip_history
	//     and repoints only WEB origin Cloudflare records on an IP change /
	//     migration (mail records protected).
	//   - WHM Cloudflare page: config + read-only local↔Cloudflare compare +
	//     live-progress sync panel. All new routes gated server.manage.
	// Also fixed in this release: expandImplicitAliases returned a
	// non-deterministic (map-iteration) order — now sorted, so migrated
	// vhosts' nginx server_name + cert SAN order is stable. New indexes for
	// servers / cloudflare_sync_jobs / dns_zones.provider.
	//
	// v3.1.184 — Cloudflare: migration carry, external API, guide + tests.
	//   - FIX (migration): syncServerSettings now mirrors the cloudflare config
	//     singleton to the destination and re-encrypts api_token_cipher under
	//     the destination's APP_ENCRYPTION_KEY (like panel_mail). Without this a
	//     migrated panel had Cloudflare "enabled" but an undecryptable token, so
	//     the post-transfer IP sweep (ReassignServerIP →
	//     UpdateWebRecordsForServerIPChange) silently skipped Cloudflare. Adds
	//     CloudflareService.ReencryptForTransfer + TransferService wiring.
	//   - External programmatic API: new cloudflare:read / cloudflare:write token
	//     scopes and GET /api/v1/external/cloudflare/{domain}[/nameservers] +
	//     POST .../connect (domain-ownership gated). Lets a reseller integration,
	//     after adding a domain via a bpanel API token, connect it to Cloudflare
	//     and fetch the assigned nameservers to hand to the customer's registrar.
	//   - CLOUDFLARE_API_BASE override (empty = real api.cloudflare.com) so the
	//     flow can be driven against a CF-compatible endpoint / test mock.
	//   - Full mock-Cloudflare integration test (connect → nameservers → sync of
	//     apex + subdomain records → mail protection → proxied preservation → TXT
	//     dedup → idempotency → server-migration IP repoint) + token
	//     re-encryption test. API docs (openapi.yaml, API-Reference.md, index.html)
	//     updated; new docs/cloudflare-guide.md end-to-end guide.
	//
	// v3.1.185 — Cloudflare "on by default", per-domain disable, reconcile & NS check.
	//   - Per-domain toggle: DNSZone.cloudflare_enabled (pointer → absent =
	//     default enabled; explicit false = disabled for THIS domain only, never
	//     affects others, never deletes the zone). WHM POST
	//     /cloudflare/zones/:domain/{enable,disable}. Auto/bulk sync + the
	//     migration repoint skip disabled domains.
	//   - Global auto_enable flag (Settings → Cloudflare → "Auto-connect new
	//     domains"). When on, DomainService.Create fires a fire-and-forget
	//     auto-connect+sync for the new domain's zone (parent zone for a subdomain).
	//   - Reconcile-all backfill: WHM POST /cloudflare/reconcile-all connects
	//     (find/create zone) + syncs every eligible primary domain via the job
	//     engine (connect-first). New job kinds reconcile_all / auto_connect.
	//   - Live nameserver delegation check: CheckNameservers does a real DNS NS
	//     lookup vs Cloudflare's assigned NS + zone status → state (not_connected
	//     / nameserver_update_required / pending_activation / active / paused).
	//     WHM GET /cloudflare/zones/:domain/nameserver-status + external GET
	//     /api/v1/external/cloudflare/{domain}/nameserver-status (cloudflare:read).
	//   - Fix: sync run() overwrote reconcileDomain's "skipped" item status with
	//     "done"; now preserved.
	//   - WHM CloudflarePage: auto-connect toggle, Reconcile-all button, per-domain
	//     Disable/Enable + Check-nameservers. Guide §5b + API docs updated. Mock-CF
	//     integration test extended (disable-skip, reconcile-all connect, NS state).
	//
	// v3.1.186 — Server-migration domain-loss root-cause fixes + Cloudflare IPv6 repoint.
	//   Adversarially-verified audit of the transfer subsystem fixed both reported
	//   symptoms ("domains not added" + "some domains removed"). Every fix is
	//   idempotent, resumable, and non-destructive — empty/incomplete migration
	//   data can no longer delete or hide a domain.
	//   - RemoteMongoExport (agent/transfer.go) no longer swallows source-side
	//     failures as empty-success: reads the URI from both .env files (tolerates
	//     an `export ` prefix), honours the caller's --db, tries raw → admin
	//     (authSource=admin) → localhost via mongoexport then mongosh, and returns
	//     an ERROR (sentinel __BZ_EXPORT_FAILED__) on total failure so callers
	//     warn/skip instead of syncing zero rows as "done".
	//   - Discover failure/nil now FAILS the transfer job (transfer_service.go)
	//     instead of falling through to a zero-domain "successful" run.
	//   - File-step domain upsert moves user/php_version to $setOnInsert so a
	//     re-run never overwrites (re-tenants/hides) an existing domain's owner.
	//   - New by-domain backfill (syncSelectedDomains) inserts rows for
	//     heuristic-owned domains the byte-exact user filter skipped.
	//   - repointSourceDNSToDestination is scoped to owned/migrated zones only
	//     (was: every source pdns zone) and sanitises domain tokens.
	//   - healDisabledVhostSymlinks rolls back ONLY the symlinks it created (was:
	//     every domain's symlink) so one bad vhost can't drop all sites to 404.
	//   - mirrorPanelUsers now UPSERTS by email with a stable _id (was:
	//     DeleteMany + fresh-_id InsertOne): no crash-window user loss, no _id
	//     churn orphaning destination-only dependents, delete-after-confirm for
	//     placeholders, partial-export tenant-root warning.
	//   - Concurrency guard: refuse a second active transfer from the same source.
	//   - insertDeduped skips the dedup FindOne on an empty/nil natural key
	//     (the v3.1.50 {address:null} false-match shape) and inserts instead.
	//   - materializeReferencedDomains now runs before durablyAttachAliasDomains
	//     so alias-only attached domains become durable.
	//   - Cloudflare: migration IP repoint now also updates AAAA (IPv6) web
	//     origins (UpdateWebAAAARecordsForServerIPChange), not just A; mail still
	//     protected, update-only. New docs/server-migration-domain-safety.md
	//     (root causes + runbook); cloudflare-guide.md §6/§7 updated.
	//
	// v3.1.187 — Migration carries Deploy Software ATTACHED-DOMAIN bindings.
	//   Live audit of a real migration (200.141.2.94 → 187.127.172.193) found
	//   every project's attached/addon domains vanished from the destination
	//   Deploy Software page: the domain rows' proxy_service_id + proxy_port
	//   (the v3.1.114 durable attach model) never crossed. The file step makes
	//   a bare domain row, the panel-records domains sync is insert-only
	//   (skip-if-exists), and enrichDomainRegistration only backfilled WHOIS —
	//   so the proxy binding was dropped (108 attached domains on source → 0 on
	//   destination, even though the reverse-proxy vhosts were built correctly).
	//   - enrichDomainRegistration now also $sets proxy_service_id, proxy_port,
	//     force_ssl and document_root onto the existing destination row — but
	//     proxy_service_id ONLY when the referenced project_service exists on
	//     the destination (preloaded id set), so it can never write a dangling
	//     link. Service _ids are preserved across transfer, so the source hex
	//     resolves directly. Idempotent + additive.
	//   - New asInt() coerces proxy_port across relaxed-JSON (float64) and
	//     canonical EJSON ($numberInt/$numberLong) export shapes.
	//
	// v3.1.188 — Attached-domain reverse-proxy vhosts + nginx FD-limit self-heal.
	//   Live migration found the attached/addon domains SHOWED after v3.1.187
	//   (binding restored) but served the static "Welcome to your new website!"
	//   placeholder — their nginx vhost was a PHP/static vhost, not a
	//   reverse-proxy, because the file/SSL steps only learn an upstream port
	//   for service PRIMARY domains (attached/alias domains fall through).
	//   - healAttachedProxyVhosts: after the proxy binding is stamped, rewrites
	//     every proxy_service_id+proxy_port domain whose vhost lacks proxy_pass
	//     into a reverse-proxy (SSL when a cert is on disk, else HTTP-only).
	//     Idempotent; reloads nginx once. Runs in the panel-records heal chain.
	//   - EnsureNginxFileLimits (boot self-heal): a box with hundreds of vhosts
	//     (2 log files each) exceeds nginx's default 1024 soft FD limit, at
	//     which point `nginx -s reload` SILENTLY fails to respawn workers — so
	//     every panel-issued config change (add domain / issue SSL / attach
	//     domain) stops taking effect until a manual restart. Sets
	//     worker_rlimit_nofile + systemd LimitNOFILE=65535 and restarts nginx
	//     once (validated) when it had to change something. Root cause of a
	//     broad "changed it in the panel but nothing happened" class of bugs.
	// v3.1.189 — Deploy tooling: stop the fast redeploy from shipping a stale UI.
	//   Root-caused a report that the Cloudflare settings page never appeared in
	//   the panel even though the API was live: the served SPA lives in
	//   frontend/apps/*/dist (gitignored), and _redeploy_binary.py — the "fast
	//   path" — rebuilds ONLY the Go binary, so a redeploy after a frontend
	//   change left the old Cloudflare-less bundle in place. Verified locally
	//   (fresh WHM build + running server): the /whm bundle carries the
	//   Cloudflare nav + /cloudflare route and /api/v1/whm/config/cloudflare +
	//   /cloudflare/sync/jobs answer 200 — the source is correct; only the
	//   deployed dist was stale. No app-code change; deploy scripts only:
	//   - _deploy_and_test.py stamps each built dist with the commit it was
	//     built from (frontend/apps/*/dist/.build-commit).
	//   - _redeploy_binary.py reads that stamp and refuses the binary-only path
	//     when HEAD has frontend commits the served dist predates (catches
	//     accumulated staleness, not just this pull), pointing the operator at
	//     the full deploy. Falls back to a prev..HEAD frontend diff when no
	//     stamp exists yet. Remedy for an already-stale panel: run the full
	//     deploy, which rebuilds + rsyncs the dists.
	//
	// v3.1.190 — Migration IP sweep refreshes the cached resolved_ip.
	//   Live migration left "many subdomains still show the old IP" in the
	//   Domains page even though public DNS already resolved to the new server.
	//   Root cause: ReassignServerIP repointed the actual DNS (pdns A/SPF +
	//   dns_records + server_ip) but never touched domains.resolved_ip — the
	//   panel's cached preflight answer for "does this domain point at my
	//   server?" — so every migrated domain kept the SOURCE ip in that field
	//   and rendered as old-IP.
	//   - ReassignServerIP now also UpdateMany domains.resolved_ip old->new
	//     (+ ip_matches_server=true), for both the IPv4 and inferred IPv6
	//     pair. Additive/idempotent; a full re-probe still runs on the next
	//     whois/preflight cycle.
	//
	// v3.1.191 — Cloudflare: actionable error when the wrong token type is pasted.
	//   Field report "cloudflare: Invalid API Token (code 1000)" traced to an
	//   operator pasting a Cloudflare R2 storage token (S3 creds, "cfat_" prefix)
	//   or an account-scoped token instead of a user API token with Zone perms —
	//   Cloudflare rejects those at /user/tokens/verify with code 1000. Verified
	//   live against the real CF API (cfat_ shape -> 1000; malformed -> 6003;
	//   valid user Zone token -> success). The panel was surfacing CF's terse
	//   message verbatim; now augmentTokenError() appends guidance (code 1000 /
	//   "cfat_" -> create a Zone·DNS·Edit + Zone·Read token at
	//   dash.cloudflare.com/profile/api-tokens; code 6003 -> token looks
	//   malformed) without dropping the original message. Wired into
	//   TestConnection; unit-tested + live-tested through the running panel.
	//
	// v3.1.192 — Panel access domain DNS self-heal after migration.
	//   Live case: panel.betazeninfotech.com returned DNS_PROBE_FINISHED_
	//   NXDOMAIN after the source box was decommissioned — the destination's
	//   pdns zone had every betazeninfotech.com record EXCEPT the panel's own
	//   A record (it's the panel self-record, not carried with the migrated
	//   zone), so the operator lost the panel URL even though the vhost + LE
	//   cert + :8080 were all healthy.
	//   - ReconcilePanelDomain (boot self-heal) now calls ensurePanelDomainDNS:
	//     if this box is authoritative for the panel domain's parent zone in
	//     pdns, it stamps DOMAIN A -> current server IP (+ SOA bump + negative-
	//     cache purge) when the record is missing or stale. Runs before the
	//     cert/vhost early-returns (that failure mode has a valid cert+vhost
	//     and only the DNS record missing). No-op when not authoritative.
	//
	// v3.1.193 — Docs: Cloudflare guide gets a "main domain" quick recipe.
	//   docs/cloudflare-guide.md now opens with a 7-step Bengali+English recipe
	//   (Compare → Connect to Cloudflare → read the assigned nameservers → Sync
	//   → verify Matched → set NS at the registrar → Check nameservers), plus the
	//   sync-before-nameserver ordering warning and the "wrong token type" note.
	//   Documentation only — no code change.
	//
	// v3.1.194 — Cloudflare: optional "Proxy web records" (orange cloud).
	//   Operators asked for CDN/WAF (orange-cloud) instead of DNS-only syncs. New
	//   config flag proxy_web_records (Settings → Cloudflare; default off). When
	//   on, the sync/reconcile path orange-clouds eligible web records — A/AAAA/
	//   CNAME for apex, www and subdomains — on both create and update; when off
	//   it preserves whatever Cloudflare already has (never silently un-proxies).
	//   Mail is ALWAYS DNS-only: applyProxyPolicy + localToParams force MX/SPF/
	//   DKIM/DMARC/mail-A off, and only A/AAAA/CNAME are proxyable at all.
	//   - CloudflareService gains ProxyWebRecordsOn(); doc/view/save + WHM toggle
	//     ("Proxy web records (orange cloud)") + guide §5c (incl. the Full(strict)
	//     SSL-mode caveat). Unit-tested (proxyableType, applyProxyPolicy mail/
	//     type/off matrix). Re-sync or Reconcile all applies it to existing zones.
	//
	// v3.1.195 — Cloudflare: automatic nameserver verification (background sweep).
	//   Operators wanted the registrar-cutover status to update itself instead of
	//   pressing "Check nameservers". New CloudflareService.SweepNameservers runs
	//   the same live check (CF zone status + a real NS lookup) for every
	//   connected, non-disabled zone and persists ns_state / ns_checked_at plus a
	//   refreshed cf_status/cf_nameservers onto the zone. A main.go goroutine runs
	//   it ~30s after boot and every 20 min, so a domain auto-flips to "active"
	//   once delegation propagates. No-op when the integration is disabled;
	//   per-zone failures never abort the sweep. The on-demand button + the
	//   /nameserver-status API (WHM + external) are unchanged. DNSZone gains
	//   ns_state / ns_checked_at (additive). Guide §5b documents the auto-verify.
	//
	// v3.1.196 — Docs: bpanel API audit — auto-verify note + fill mailbox-password gap.
	//   Audited every /api/v1/external/* endpoint against the code. openapi.yaml +
	//   API-Reference.md already covered the surface; two fixes: (1) documented the
	//   auto-nameserver-verification refresh on the nameserver-status endpoint,
	//   (2) filled a real gap — the external mailbox password-reset endpoint
	//   (POST .../mailboxes/{addr}/password, scope email:password, blank body →
	//   generated password echoed back) was undocumented. Documentation only.
	//
	// v3.1.197 — Cloudflare: "Proxy web records" now flips ALREADY-synced records.
	//   Bug: enabling proxy_web_records + re-syncing did nothing on domains that
	//   were already synced DNS-only, because a value-matched record is SKIPPED
	//   (no update issued) — so the orange-cloud toggle never reached them. Now
	//   the matched branch, when proxy is on, updates an eligible web record
	//   (A/AAAA/CNAME, non-mail) that is still grey-cloud to proxied (DNS-only ->
	//   proxied only; mail + non-proxyable never touched; counts as Updated).
	//   Fixes "DNS only, proxied hocche na" after Reconcile all / Sync all with
	//   the toggle on. (The toggle itself must be enabled + saved first.)
	//
	// v3.1.198 — Cloudflare: "Verify domain" on the Domains page + activation check.
	//   The Domains detail modal now shows, for a Cloudflare-connected domain, the
	//   assigned Cloudflare nameservers next to the current (registrar) ones and a
	//   status line; once the two match (delegated) a "Verify Domain" button
	//   appears that asks Cloudflare to activate NOW instead of waiting for its
	//   periodic scan. Active zones show "Active on Cloudflare ✓".
	//   - pkg/cloudflare.Client.ActivationCheck (PUT /zones/{id}/activation_check).
	//   - CloudflareService.VerifyDomain: activation_check (best-effort, CF rate-
	//     limits ~1/5min/zone) then recompute + persist ns_state/cf_status.
	//   - WHM POST /cloudflare/zones/:domain/verify + external POST
	//     /cloudflare/{domain}/verify (scope cloudflare:write). Modal fetches
	//     nameserver-status on open. Docs: guide §5b, API-Reference, openapi.
	//
	// v3.1.199 — Cloudflare: consistent nameservers + copy buttons in the modal.
	//   Fix: the Domains modal showed two different nameserver values — a stale
	//   WHOIS-sourced "Nameservers" row vs the live "Current (registrar)" from the
	//   Cloudflare NS lookup. The auto-verify sweep + VerifyDomain now write the
	//   live lookup back to domains.nameservers (syncDomainNameservers), and the
	//   modal's top row prefers the live value — one source of truth.
	//   UX: the Cloudflare nameservers are now listed one-per-line each with a
	//   copy button (+ "Copy all"), so a viewer can copy an NS and paste it at the
	//   registrar (clipboard with an http-safe execCommand fallback).
	//
	// v3.1.200 — Vendor (user-panel) domain detail modal, at parity with WHM.
	//   The user panel's Domains page now opens a detail modal (click the domain
	//   name) showing info + nameservers + a Cloudflare section (assigned NS with
	//   per-line copy buttons + "Copy all", current registrar NS, status + a
	//   "Verify Domain" button) + the vendor's actions (File Manager, Edit
	//   Registration, Switch PHP, Force HTTPS, Re-check, Visit, Delete).
	//   - New TENANT-SCOPED endpoints: GET /cpanel/domains/:id/cloudflare/
	//     nameserver-status + POST /cpanel/domains/:id/cloudflare/verify. Backed
	//     by DomainHandler.CloudflareNameserverStatus/Verify, which resolve the
	//     domain via GetByID (AssertOwnsDomain) so a vendor only ever reaches
	//     their own domain; the centralized owner token does the Cloudflare work.
	//   - DomainHandler.SetCloudflareService wired in main.go.
	//   - API docs page (docs/api/index.html) gains the nameserver-status + verify
	//     endpoints that were only in openapi/API-Reference before.
	//
	// v3.1.201 — Cloudflare: auto-sync DNS to Cloudflare on a panel record change.
	//   Completes the long-deferred hook: editing a DNS record (add/update/delete)
	//   in the panel for a Cloudflare-CONNECTED, enabled domain now auto-pushes to
	//   Cloudflare — no manual Sync. DNSService gains a fire-and-forget
	//   cloudflareSync hook fired from AddRecord/UpdateRecord/DeleteRecord/
	//   DeleteRecordByNameType (BulkAddRecords + UpdateRecordByNameType inherit it
	//   via those). main.go wires a per-domain TRAILING 5s debounce so a burst of
	//   edits (or a bulk add) coalesces into ONE StartSyncDomain — no missed
	//   records, no racing same-domain syncs. Gated on IsEnabled +
	//   DomainCloudflareEnabled + new DomainConnected (cf_zone_id set); mail stays
	//   protected. Unit-tested (hook plumbing). Guide §5b documents it.
	//
	// v3.1.202 — Bulk domain upload: fix "timeout of 60000ms exceeded".
	//   Root cause: DomainService.Create issues Let's Encrypt inline with a
	//   3×-retry-with-10s+20s-SLEEPS per domain (~30s/row wasted on brand-new
	//   domains whose DNS hasn't propagated), so a bulk of ~20-30 rows ran for
	//   minutes and the WHM axios client (60s) gave up. Fix:
	//   - CreateDomainRequest.DeferSSL (internal, json:"-"): the bulk path sets it
	//     so Create SKIPS its inline SSL retry loop; the row returns fast.
	//   - executeBulkRows queues created domains and issues SSL in ONE background
	//     goroutine, serially (2 light attempts/domain), off the request path;
	//     rows report SSL "queued — watch the SSL page". Force-HTTPS applied per
	//     domain once its cert is live.
	//   - Frontend WHM+cPanel bulk POST timeout 60s -> 600s (nginx already allows
	//     3600s+, so it was never the limit). Big uploads now finish; SSL fills in
	//     in the background instead of blocking + burning retry time on un-
	//     propagated domains.
	//
	// v3.1.203 — Cloudflare: never orange-cloud a subdomain the certificate can't
	//   cover (the "subdomain stopped working" incident).
	//   Root cause: the panel proxied EVERY A/AAAA/CNAME web record regardless of
	//   depth. Cloudflare free-plan Universal SSL secures only `zone` + `*.zone`
	//   (one label), so every MULTI-LEVEL subdomain (api.saas.zone, betazen.w.zone,
	//   …) that got orange-clouded had no edge certificate → TLS handshake_failure
	//   → the site "didn't work", and any 1-level frontend calling a 2-level API
	//   showed no data. The origin was always healthy (own Let's Encrypt cert).
	//   Fix (proxy policy is now depth-aware, in cloudflare_dns.go):
	//   - universalSSLCovers/hostLabelsBelowZone: a host is coverable only at the
	//     apex or one label below; deeper = not coverable on the free plan.
	//   - proxiedDecision is the single source of truth for every orange-cloud
	//     decision: mail + non-proxyable → DNS-only; uncoverable multi-level →
	//     DNS-only (unless advanced_certs); proxyWeb on → proxied; off → preserve.
	//   - The sync's matched-record path now RECONCILES both directions, so it
	//     actively un-proxies a multi-level subdomain that was wrongly proxied.
	//   - forceUncoverableDNSOnly guards CreateRecord/UpdateRecord + the server-IP
	//     sweep — mirrors forceMailDNSOnly, so no single-record write can break a
	//     deep subdomain (Cloudflare otherwise defaults new records to proxied).
	//   - New CloudflareSettings.AdvancedCerts (advanced_certs) opt-in: operators
	//     with Advanced Certificate Manager / Total TLS can still proxy multi-level
	//     subdomains. Default false = safe for free plans.
	//   Un-proxied 461 already-broken records across 43 live zones as the remedial
	//   pass. Unit-tested end to end (depth math, coverage, policy, repair path).
	//
	// v3.1.204 — Cloudflare: 3-level orange-cloud control (system → domain →
	//   record), Mongo-persisted so it survives a server migration.
	//   Builds on v3.1.203's depth-aware safety with operator-facing overrides:
	//   - System (Cloudflare settings, WHM): advanced_certs toggle — allow
	//     proxying multi-level subdomains (only with ACM / Total TLS).
	//   - Per-domain: dns_zones.proxy_mode = on | off | default(system).
	//   - Per-record: dns_records.proxy_mode = on | off | default(zone).
	//   resolveProxied is the single resolver (most-specific wins) behind the two
	//   hard-safety gates (mail + certificate coverage) that always win. Setters
	//   (CloudflareService.SetZoneProxyMode / SetRecordProxyMode) persist the
	//   choice in Mongo and immediately reconcile the live zone's proxied flags
	//   (reapplyZoneProxy — proxied-only, never create/delete). Exposed on both
	//   panels via the DNS routes (POST .../zones/:domain/proxy-mode and
	//   .../records/:id/proxy-mode), tenant-scoped by AssertCallerOwnsDomain. UI:
	//   WHM + user-panel DNS pages get a per-domain default select + a per-record
	//   proxy select; WHM Cloudflare settings gets the advanced_certs toggle.
	//   proxy_mode defaults to "" (inherit) so legacy rows + migrated/imported
	//   zones behave exactly as before. Unit-tested (resolveProxied precedence +
	//   hard-safety); both frontends type-check + build clean.
	//
	// v3.1.205 — Bulk domain upload: async job with live per-domain progress,
	//   and bulk creates never touch Cloudflare.
	//   The old bulk endpoint did the whole file synchronously and each row's
	//   inline Let's Encrypt issuance retried 3× with 10s+20s sleeps, so a
	//   modest file blew past the 60s client timeout ("timeout of 60000ms
	//   exceeded"). Bulk upload is now a durable background JOB (same pattern as
	//   the SSL bulk job): POST .../domains/bulk-upload parses + validates the
	//   file, writes a domain_bulk_jobs doc (one item per non-blank row), and
	//   returns {job_id, total} immediately. A detached worker
	//   (context.Background() + WithCallerScope so tenant isolation survives the
	//   goroutine) creates domains one row at a time, writing per-row status
	//   (pending → creating → done/failed) + counters + progress via per-field
	//   $set (never a whole-doc replace, so a concurrent cancel is not clobbered).
	//   New endpoints: GET .../domains/bulk-upload/jobs/:id (live poll) and
	//   POST .../domains/bulk-upload/jobs/:id/cancel (stops between rows). Both
	//   are owner-scoped — GetBulkUploadJob/CancelBulkUploadJob require the caller
	//   to be the job's OwnerUserID, not merely same-tenant. Stale queued/running
	//   jobs are recovered to "failed" on boot (RecoverStaleBulkUploadJobsOnBoot).
	//   The modal now polls that job: a progress bar, "Creating <domain>…", a
	//   live per-domain status list, a Remaining tile, a Cancel button, and a
	//   consecutive-poll-error cap so a dead server can't spin forever; a runId
	//   guard drops stale in-flight polls after reset/close.
	//   Bulk creates set two INTERNAL request flags — DeferSSL (SSL issued in one
	//   serial background pass, off the critical path) and SkipCloudflare (bulk
	//   create never auto-connects the domain to Cloudflare, even when the panel
	//   integration is on). Both are json:"-" so they can't be set from the wire.
	//   Local live-tested end to end (job lifecycle, live progress, per-domain
	//   status, owner-auth on poll, cancel); both frontends build clean.
	//
	// 3.1.206 (2026-08-26) — Unlimited file upload for hosted apps/projects.
	//
	//   Deployed project/app vhosts (Next.js/Node/Go reverse-proxy sites) were
	//   generated with NO client_max_body_size, so nginx's built-in 1 MB default
	//   applied and any upload > 1 MB failed with 413 Request Entity Too Large
	//   before it ever reached the app. A live audit of the box showed 0 of 317
	//   vhosts set a body-size limit. Fix: every app-vhost template now emits
	//   `client_max_body_size 0;` (unlimited) —
	//     - reverseProxyTemplate / reverseProxySSLTemplate (was 512m → 0)
	//     - the multi-domain project generator (BuildProjectVhost) 80 + 443
	//       server blocks, which previously emitted none.
	//   Existing vhosts are fixed in one shot by a global http-level default
	//   dropped into /etc/nginx/conf.d (included inside http{}, so it survives a
	//   panel-driven nginx.conf regen and covers all current + future sites).
	//   PHP domains still cap at the PHP-FPM upload_max_filesize/post_max_size
	//   set in the MultiPHP INI editor (separate layer, unchanged here).
	//
	// 3.1.207 (2026-08-28) — Per-domain "Use Cloudflare" toggle in the WHM
	// domain detail modal.
	//
	//   The per-domain provider switch (dns_zones.cloudflare_enabled) already
	//   existed in the backend (POST .../cloudflare/zones/:domain/enable|disable,
	//   WHM-only) but was not surfaced in the UI, so operators couldn't choose
	//   PER DOMAIN whether it's managed via Cloudflare or the panel's own
	//   PowerDNS. NameserverStatus now carries `cloudflare_enabled` (the resolved
	//   per-domain toggle) so the WHM Domains detail modal renders an accurate
	//   on/off switch: ON = Cloudflare-managed, OFF = switched to PowerDNS for
	//   that domain only (the Cloudflare zone is NOT deleted; sync skips it).
	//   Toggling refetches the live nameserver status. cPanel (vendor) view is
	//   unchanged — provider choice stays owner-only.
	//
	// 3.1.208 (2026-08-29) — WHM: manage whole-server DR backups (list /
	// download / delete) from the Backups page.
	//
	//   The disaster-recovery cron (scripts/bzpanel-backup.sh) writes large
	//   whole-server bundles (bzpanel-dr-<host>-<ts>.tar.gz[.enc], tens of GB
	//   each) to a local dir, but those files are NOT Mongo-tracked, so the
	//   Backups page never showed them — they silently filled the disk (a live
	//   box hit 93% with 251 GB of un-pruned DR bundles). New owner-only surface:
	//     - GET    /whm/backups/dr           — list bundles on disk (name, size,
	//       mtime, encrypted), newest first
	//     - GET    /whm/backups/dr/download?name=…  — stream one bundle
	//     - DELETE /whm/backups/dr?name=…     — delete a bundle + its
	//       .manifest.json/.sha256 sidecars
	//   All three gate on server.manage (a DR bundle contains every tenant's data
	//   + the panel Mongo brain). The name is validated (bzpanel-dr- prefix,
	//   .tar.gz[.enc] suffix, no separators / "..") on every path-taking call, so
	//   a crafted name can't traverse out of the DR directory. The WHM Backups
	//   page gains a "Server Backups (Disaster Recovery)" card with per-bundle
	//   Download + Delete. Directory is read from BZ_BACKUP_LOCAL_DIR in
	//   /etc/bzpanel/backup.conf (default /var/backups/bzpanel), matching the cron.
	//
	// 3.1.209 (2026-08-29) — Fix: per-record Cloudflare proxy override reverted
	// to "Default" on every DNS Zones refresh.
	//
	//   The 3-level proxy control (v3.1.204) persisted a per-record proxy_mode
	//   correctly (SetRecordProxyMode → dns_records.proxy_mode) but never surfaced
	//   it: DNSService.ListRecords rebuilds every row from the live PowerDNS view
	//   and merged the matched Mongo row's stable fields (id, priority, CAA, …) —
	//   but not proxy_mode. So the API always returned proxy_mode="" and the DNS
	//   Zones dropdown snapped back to "Default" after each refresh even though the
	//   value was saved (PowerDNS has no proxy concept, so Mongo is its only home).
	//   Fix: the field merge is now a single mergeDBRecordFields helper that
	//   includes ProxyMode, guarded by a regression test (TestMergeDBRecordFields).
	//   Backend-only — the frontend already read record.proxy_mode into the select.
	//
	// 3.1.210 (2026-08-29) — Hardening pass: five bugs found in a review of the
	// v3.1.204–209 changes.
	//
	//   1. Bulk-upload job could stick "running" forever: runBulkUploadJob wrote
	//      EVERY status update (incl. the terminal completed/failed) through the
	//      60-minute worker context, so a run past that cap left the job
	//      un-terminal + uncancellable until boot recovery. setJob now persists on
	//      an independent short context; only the per-row work honours the cap.
	//   2. Bulk-upload modal froze silently on lost connection: the poll give-up
	//      set an error banner that only rendered in the pre-job view, so once the
	//      live-progress view was up the bar just stopped. The client error now
	//      also renders inside the progress view.
	//   3. Bulk-upload poll had no re-entrancy guard: a poll slower than the
	//      1500 ms interval let ticks overlap and share the failure counter,
	//      tripping the 8-strike give-up early. Added an in-flight guard.
	//   4. DR backup dir detection ignored `export BZ_BACKUP_LOCAL_DIR=…` and
	//      trailing ` # comment` forms (both valid in the shell-sourced
	//      backup.conf) → silently read the wrong directory. Parser hardened.
	//   5. Removed dead constant bulkDomainStaleCutoff (never referenced).
	//   No behaviour change to the shipped features otherwise; full suite green.
	//
	// 3.1.211 (2026-08-29) — Test hardening for the DR-directory detection.
	//
	//   drBackupDir's config parsing is now the pure, unit-tested helper
	//   parseBZBackupLocalDir (TestParseBZBackupLocalDir), which also adopts
	//   shell last-assignment-wins semantics for a duplicated key. No user-visible
	//   change for a normal single-line backup.conf.
	//
	// 3.1.212 (2026-09-01) — Deploy Software: the primary domain is now OPTIONAL.
	//
	//   A service used to require a primary domain (AddServiceRequest had
	//   validate:"required" and the WHM wizard hard-blocked an empty field), so
	//   there was no way to run something on just a local port. Now a service can
	//   be created three ways:
	//     - primary domain (unchanged — served on it, own vhost + cert);
	//     - NO primary but one or more attached domains — each attached domain
	//       already gets its OWN reverse-proxy vhost + cert (AddService's
	//       AliasDomains→AttachDomain loop), so the service serves on them with
	//       no primary involved; or
	//     - NO domain at all → "port-only": the systemd unit runs on
	//       127.0.0.1:Port with no nginx vhost / SSL. The port is NOT opened
	//       publicly — reach it from the box or via an SSH tunnel — and a domain
	//       can be attached later to expose it.
	//
	//   The vhost layer already tolerated this: reconcileVhostFor no-ops on an
	//   empty primary and the deploy health-check is a port-bind check (not an
	//   HTTP-on-domain check), so port-only deploys go green. Changes:
	//     - models: dropped validate:"required" on AddServiceRequest.PrimaryDomain.
	//     - assertProjectDomainOwnership: skips the primary check when blank but
	//       still tenant-checks every attached domain (no weakening of the
	//       cross-tenant guard — covered by three new tests).
	//     - AddService user-derivation: falls back to the first attached domain's
	//       owner when there's no primary (legacy un-pinned projects only).
	//     - UpdateService: clearing the primary is now allowed — it deletes the
	//       old primary vhost and restores that domain's own base vhost.
	//     - Bulk upload: the primary_domain column is optional; blank rows create
	//       attached-only / port-only services.
	//     - WHM UI (DeploySoftwarePage): primary field no longer required in the
	//       New Project wizard, the Add-service modal, OR the Edit-service modal
	//       (all three save paths relaxed); PrimaryDomainSelect gains
	//       a "— none —" option; the "Open URL" link falls back to the first
	//       attached domain; each service card shows its serving domain or a
	//       "port-only" badge; clearing the primary with no attached domains
	//       confirms first.
	//   Backend builds linux/amd64 clean; services + handlers + pkg suites green;
	//   WHM app type-checks clean.
	//
	//   Migration + backup/restore verified safe, NO schema migration needed:
	//   the project_services.primary_domain index is already non-unique +
	//   partial (SetPartialFilterExpression primary_domain $gt ""), so many
	//   empty primaries never collide; every vhost-build path in transfer
	//   recovery (recoverProjectService, materializeReferencedDomains,
	//   healMissingVhosts) already guards on PrimaryDomain != "" and attached
	//   domains rebuild via the proxy_service_id path; DR restore is a raw
	//   mongorestore that round-trips primary_domain:"" verbatim. Empty primary
	//   was in fact already a reachable state — DomainService.Delete clears a
	//   service's primary_domain to "" when its domain is removed — so this
	//   release only makes it an intentional create/edit-time choice.
	//
	// 3.1.213 (2026-09-07) — Deploy Software: first-class NestJS support.
	//
	//   NestJS deploys are distinct from the generic node-express bucket:
	//   `nest build` (needs @nestjs/cli + typescript, both devDeps) compiles
	//   src/ → dist/, and production starts the COMPILED entrypoint
	//   `node dist/main.js` — NOT `node server.js`. Before this, NestJS had no
	//   preset (invisible in the wizard) and an IMPORTED NestJS repo was
	//   mis-detected as node-express: it `--omit=dev`'d away its build tooling
	//   and picked up the dev-mode `nest start` from scripts.start, so it
	//   crash-looped in production. Now:
	//     - New "nestjs" framework preset (app_presets.go): AppType node,
	//       DefaultPort 3000, install `npm install` (NO --omit=dev), build
	//       `npm run build`, start `node dist/main.js`, plus a minimal
	//       buildable scaffold (package.json, nest-cli.json, tsconfig[.build],
	//       src/main.ts + app.module/controller/service). Auto-appears in the
	//       WHM "Framework preset" dropdown, which fetches GET /apps/presets.
	//     - package.json auto-detect (package_detect.go): @nestjs/core now
	//       classifies as "nestjs" (ahead of the express bucket), keeps
	//       devDependencies (detectInstallCmd's keepDevDeps branch), and sets
	//       the production start to `node dist/main.js`.
	//     - Migration: frameworkToRuntimeKey maps "nestjs" → "nodejs" so a
	//       transferred NestJS service resolves the right Node runtime;
	//       resolveServiceAppType returns "node" via the preset lookup (own
	//       reverse-proxy vhost, correct port handling).
	//     - Docs: openapi.yaml + postman/API-Reference.md framework examples
	//       list nestjs and point to GET /apps/presets for the full set.
	//
	//   Migration + backup/restore verified safe, NO MongoDB migration needed:
	//   framework is a plain string field on project_services (new preset value
	//   = data, not schema — no index change). Migration replays each service's
	//   STORED install/build/start commands verbatim, so a NestJS service's
	//   keep-devDeps install + `node dist/main.js` start survive transfer; DR
	//   restore is a raw mongorestore that round-trips the row unchanged.
	//   Full linux/amd64 build clean; internal + pkg suites green (incl. new
	//   app_presets_nestjs_test.go).
	//
	// 3.1.214 (2026-09-07) — Completeness sweep for the v3.1.212 optional-primary
	// and v3.1.213 NestJS features: every doc / API / public-API / second-UI
	// surface that was still stale is now upgraded. Found via an exhaustive
	// multi-agent audit (9 surfaces) with adversarial verification (22 gaps
	// confirmed, 3 false positives dropped).
	//
	//   User Panel (cpanel) DeploySoftwarePage.tsx — was entirely MISSED by
	//   v3.1.212 (optional-primary only landed in the WHM twin). Brought to
	//   parity: create-wizard, Add-service, and Edit-service save paths no
	//   longer hard-require a primary; PrimaryDomainSelect gains a "— none —"
	//   option; labels are optional-worded; service cards show a "port-only"
	//   badge / serving domain and the Open link falls back to an alias domain;
	//   the SSL-shield chip is guarded for domain-less services.
	//
	//   Backend correctness — Provision() derived the project user only from
	//   Services[0].PrimaryDomain, so a multi-service provision whose FIRST
	//   service was port-only pinned the project to the synthetic sp-<slug>
	//   user and then rejected a later domain-bearing service as cross-tenant
	//   (full rollback). Now scans ALL services (primary + alias) for the first
	//   resolvable owner, mirroring AddService. A latent bug introduced by
	//   v3.1.212, not previously exercised.
	//
	//   NestJS reach — /apps single-deploy FALLBACK_PRESETS (both apps), the
	//   WHM bulk-upload modal's framework reference, the cpanel + whm Help
	//   pages, README's supported-frameworks list, and the CSV/XLSX bulk
	//   template (new port-only nestjs example row) all now include NestJS.
	//
	//   Docs / API — the bulk-upload modal + template now state primary_domain
	//   is optional; docs/api/index.html documents the empty primary_domain in
	//   the external deploy/services response; openapi.yaml gains the
	//   GET /api/v1/whm/apps/presets path + AppPreset schema (app.view; response
	//   is a framework-keyed object) and optional-primary wording.
	//
	//   No MongoDB migration and no migration/backup-restore impact: all
	//   changes are UI copy, docs, one backend user-derivation fix, and static
	//   preset/template data — no schema, index, or stored-shape change. Full
	//   linux/amd64 build clean; services + pkg suites green; both WHM and
	//   cpanel apps tsc --noEmit clean; openapi.yaml validates.
	//
	// 3.1.215 (2026-09-07) — Deploy Software: project IMPORT honours the
	// optional primary domain. The last surface still enforcing the pre-v3.1.212
	// rule: ProjectService.Import rejected any manifest service without a
	// primary_domain ("service[N] %q is missing primary_domain (and no override
	// supplied)"), so importing a monorepo whose internal services are port-only
	// (e.g. a NestJS control-plane + N domain-less app services, only the public
	// gateway/frontends carrying a domain) failed and rolled the whole project
	// back. Fix: an empty primary now imports the service port-only, exactly as
	// it was exported — Provision → AddService already tolerate it. Overrides
	// still apply to services that HAD a primary. The WHM Import-from-JSON
	// domain-remap grid now shows a clear "port-only — attach after import" flag
	// for domain-less services instead of an override input keyed on the empty
	// primary_domain (which collided across every port-only service). Backend
	// build clean; services suite green; WHM app tsc clean. No schema change.
	//
	// 3.1.216 (2026-09-07) — Import timeout + migration/DR hardening. An
	// adversarial multi-agent audit of the migration + backup/restore paths
	// (prompted by the optional-primary / NestJS / Provision / Import changes)
	// confirmed 3 real HIGH-severity bugs (2 false positives dropped); all fixed
	// here, plus the import-timeout blocker.
	//
	//   IMPORT TIMEOUT — a large monorepo import (e.g. a 19-service NestJS +
	//   Next.js repo) provisions synchronously and blew past the WHM client's
	//   60s axios timeout ("timeout of 60000ms exceeded — project rolled back").
	//   Fix: lib/api.ts lifts the client timeout (timeout:0) for the long build
	//   endpoints (provision / import / deploy / action / restart-rolling /
	//   add-service) centrally in the request interceptor; the Fiber
	//   Read/WriteTimeout is raised 30→60 min. nginx proxy_read_timeout was
	//   already 3600s+.
	//
	//   MIGRATION #1 (attached-only outage) — enrichDomainRegistration, the only
	//   pass that stamps proxy_service_id/proxy_port onto attached domains, ran
	//   BEFORE syncProjectServices, so on a FIRST-run transfer the destination
	//   project_services set was empty and the binding was never written. An
	//   attached-only service (primary_domain="") is reachable ONLY through its
	//   attached domain, so the app served the PHP placeholder = 100% outage
	//   (self-healed only on a manual 2nd transfer). Fix: enrich now runs after
	//   syncProjectServices (transfer_panel_records.go).
	//
	//   MIGRATION #2 (port-only file data-loss) — the file-transfer step built
	//   its user list solely from domain owners, so a wholly port-only project
	//   (synthetic sp-<slug> owner, no domain) had its /home (git source, dist,
	//   .env) never tarred and its account never created on the destination →
	//   dead services + lost code. Fix: transfer_service.go also carries the
	//   /home of any linux user owning a project tree (/home/*/projects) that
	//   isn't already scheduled, honouring the operator's linux-user selection.
	//
	//   DR RESTORE #3 (project services never revived) — the DR bundle captured
	//   only sp-app-*.service; project services run under sp-proj-* (and
	//   GitHub-deploy under sp-deploy-*), which were never backed up or restored,
	//   so every project service came back dead after a whole-server restore
	//   (port-only = silent, no vhost/502). AND restore never recreated the
	//   panel-managed linux accounts, so even a restored non-root unit failed
	//   with "unknown user". Fix: bzpanel-backup.sh + bzpanel-restore.sh now
	//   capture/restore sp-proj-*/sp-deploy-* units AND recreate the uid>=1000
	//   /home accounts (passwd/group/shadow) with their original uid/gid so the
	//   restored /home ownership matches and non-root services start.
	//
	//   Dropped (verified NOT bugs): a claimed synthetic-user divergence in
	//   AddService (assertProjectDomainOwnership pins req.User=proj.User first),
	//   and any Provision user-scan regression (sound). Backend build clean;
	//   services suite green; both DR scripts pass bash -n; WHM app tsc clean.
	//
	// 3.1.217 (2026-09-07) — DNS Zone Records: "Resync" button. The zone-records
	// page had Refresh (reloads the list only) but no way to heal drift between
	// the panel's records and the live nameserver. The backend already exposed
	// POST /dns/zones/:domain/reconcile (ReconcileZone — merges duplicate Mongo
	// rows + replace-rrset so PowerDNS matches the panel) but it was unreachable
	// from the UI. Added a Resync button (WHM DnsPage) next to Refresh that:
	//   - always reconciles Mongo↔PowerDNS and toasts the counts
	//     (rrsets_written, duplicate_rows_removed);
	//   - when the zone is Cloudflare-managed (DNSZone.provider == "cloudflare"
	//     and not per-domain-disabled) ALSO starts a local→Cloudflare sync
	//     (POST /cloudflare/sync/domains/:domain, apply_deletes=false) so "if DNS
	//     runs on Cloudflare, recheck all of them" — the CF zone is pushed to
	//     match too;
	//   - then reloads the records.
	// Frontend-only — reuses existing endpoints, no backend/schema change. The
	// DnsZone type gained provider / cf_zone_id / cloudflare_enabled (already in
	// the models.DNSZone JSON via ListZones). WHM app tsc clean.
	//
	// 3.1.218 (2026-09-08) — DR restore: fix a broken nginx state that blocked
	// EVERY domain/subdomain create on a restored box. Found in live end-to-end
	// testing (backup on one server → restore on another): after restore,
	// `nginx -t` failed with "a duplicate default server for 0.0.0.0:80 in
	// sites-enabled/serverpanel", so the panel's domain-create returned
	// "failed to create vhost: nginx config test failed" for every domain.
	// Two root causes in bzpanel-restore.sh:
	//   1. The sites-enabled re-enable loop symlinked EVERY file in
	//      /etc/nginx/sites-available/*, including the stock `default` site —
	//      whose `listen 80 default_server` collides with the panel's own
	//      default_server vhost (serverpanel). install.sh removes `default`;
	//      the restore now removes + skips it (and skips non-regular-files).
	//   2. restore_dir used `cp -a src dest`; when dest already existed as a
	//      directory (a box that already ran install.sh), that nests
	//      src INTO dest → /etc/nginx/sites-available/sites-available/… , which
	//      the loop then symlinked as a bogus vhost. Switched to `cp -aT`
	//      (no-target-directory) so contents MERGE into the existing dir.
	// The rest of the DR flow (mongorestore, /home, unit + account recreation
	// from v3.1.216, IP reassignment) verified working live on AWS. Both DR
	// scripts pass bash -n.
	//
	// 3.1.219 (2026-09-08) — install.sh: two fixes surfaced by live end-to-end
	// testing on fresh AWS boxes.
	//   1. Admin login mismatch — the installer PROMPTS for an admin email +
	//      password and PRINTS them in the final "Admin Login" summary, but the
	//      seed binary it runs creates a FIXED admin@betazeninfotech.com/admin123
	//      and ignored those values. Operators were told to log in with
	//      credentials that didn't work. Fix: after seeding, apply the chosen
	//      ADMIN_EMAIL / ADMIN_PASS to the super-admin via the bzpanel CLI
	//      (admin-email / admin-password — Mongo-only, no running service
	//      needed), so the advertised login actually works.
	//   2. Noisy "sudo: unable to resolve host <hostname>" — cloud images ship a
	//      hostname that isn't in /etc/hosts, so every later sudo (including the
	//      panel's own `sudo -u <vendor>` deploy/transfer steps) logged a
	//      resolver warning. Map the hostname to loopback in /etc/hosts when
	//      missing.
	//   No behaviour change to an existing install (install-time only). bash -n
	//   clean. (The DR-restore duplicate-default-server fix was v3.1.218.)
	//
	// 3.1.220 (2026-09-16) — Migration robustness: file-transfer timeout + the
	// Cloudflare-IP-after-migrate gap. All three surfaced in a live production
	// server-to-server migration.
	//   1. Large-home file transfer timed out — the per-user `tar /home/<user>`
	//      over SSH inherited the 90s defaultCommandTimeout (ssh_pool), so on a
	//      big account it died with "remote command timed out: context deadline
	//      exceeded" and that user's files were silently dropped (a real run hit
	//      21.8 GB across 19 users; betazeninfotech's home blew past 90s). The
	//      long tar+download ops (RemoteBackupUserFiles[Progress], RemoteBackupEmail,
	//      RemoteTarPath) now get a generous 2h deadline (env override
	//      TRANSFER_FILE_TIMEOUT), honouring a shorter caller deadline.
	//   2. Cloudflare not repointed after an IP change when the reassignment ran
	//      from the bzpanel CLI — cmd/server wires SetCloudflareService onto the
	//      ConfigService, but `bzpanel reassign-ip` (used by DR restore AND the
	//      manual CLI) built a bare ConfigService with no Cloudflare, so a
	//      restored/migrated box left every Cloudflare zone still pointing at the
	//      OLD server IP. bzpanel now wires the CloudflareService (best-effort;
	//      no-op when Cloudflare is disabled) and gets a 30-min budget.
	//   3. Diagnosability — the in-process transfer IP sweep now logs the
	//      Cloudflare web-record count and, when the CF step is skipped (usually
	//      a token that didn't come across), a clear "re-enter the Cloudflare
	//      token, then run Reassign IP" warning instead of silence.
	//   Full linux/amd64 build clean; agent + services suites green.
	//
	// 3.1.221 (2026-09-16) — Transfer page: "IP Migrate" button. The backend
	// already exposed POST /api/v1/whm/config/reassign-ip (repoints DNS A/AAAA,
	// SPF, the nginx catch-all, and — as of v3.1.220 everywhere — Cloudflare web
	// origins from an old server IP to a new one), reachable only via the bzpanel
	// CLI. Added a UI on the WHM Transfer page: enter the OLD IP, pick the
	// destination from a dropdown — "This server (<detected IP>)" or "Other IP…"
	// (which reveals a new-IP field) — and Migrate. Reports the per-type counts
	// (A / AAAA / SPF / Cloudflare) and surfaces a Cloudflare-skipped warning +
	// a "restart the panel" nudge when .env was patched. Frontend-only; reuses
	// the existing reassign-ip + /monitor/system endpoints. WHM app tsc clean.
	//
	// 3.1.222 (2026-09-16) — Migration: preserve each zone's Cloudflare CONNECTION
	// on transfer (root cause of "Cloudflare IP not changing after migrate").
	//
	// Diagnosis: the "Transfer DNS Zones" step rebuilds every zone from the
	// source's PowerDNS (pdnsutil list-zone) and inserts a FRESH dns_zones row
	// carrying ONLY the PowerDNS-authoritative fields. PowerDNS knows nothing
	// about Cloudflare, so the rebuilt destination zone silently dropped
	// provider="cloudflare", cf_zone_id, cf_account_id, cloudflare_enabled and
	// proxy_mode — and every record lost cf_record_id/proxied. transferPanelRecords
	// synced ~20 collections from the source Mongo but NOT dns_zones/dns_records,
	// so nothing ever restored those fields. With provider/cf_zone_id gone,
	// UpdateWebRecordsForServerIPChange (the CF side of the post-transfer IP sweep)
	// filtered every migrated zone OUT (its Find requires provider="cloudflare" +
	// cf_zone_id set), so the live Cloudflare origin A records were never repointed
	// old→new. Confirmed live on the destination: 40/41 zones had provider=(none)
	// and an EMPTY cf_zone_id after a real migration.
	//
	// Fix: new syncCloudflareZoneConnections pass (transfer_panel_records.go) reads
	// the source dns_zones + dns_records over SSH (RemoteMongoExport) and $sets the
	// CF-connection fields back onto the matching destination rows — zones by
	// domain, records by (zone,type,name). Non-destructive (only the CF fields;
	// never the PowerDNS data), idempotent (a panel-records-only re-run heals a
	// zone migrated before this fix), update-only. It runs INSIDE the "Sync Panel
	// Records" step immediately BEFORE the destination IP sweep, so the sweep then
	// finds the re-connected zones and repoints their live Cloudflare origins as
	// part of the same migration. Reports "cloudflare_zone_links" +
	// "cf_record_id stamped" counts in the transfer log. Full linux/amd64 server
	// build clean; services vet + transfer/cloudflare/dns suites green.
	//
	// 3.1.223 (2026-09-16) — `bzpanel cf-relink`: source-independent Cloudflare
	// zone re-link (repairs boxes migrated BEFORE v3.1.222).
	//
	// v3.1.222 keeps the Cloudflare connection on NEW migrations, but a box that
	// already migrated under an older build still has 40/41 zones sitting at
	// provider=(none)/empty cf_zone_id — so Reassign IP still skips them and their
	// live CF origins never move old→new. Re-running the whole migration just to
	// restamp metadata is heavy (it delete+recreates every PowerDNS zone) and, via
	// the sync's IP sweep, would also cut live traffic over immediately.
	//
	// New CloudflareService.ReconnectZonesFromCloudflare + `bzpanel cf-relink`
	// (aliases reconnect-cloudflare / cloudflare-relink) repair it directly from
	// the operator's Cloudflare ACCOUNT: for every local dns_zones row it looks the
	// domain up in Cloudflare (FindZoneByName) and, on a hit, $sets provider=
	// "cloudflare", cf_zone_id, cf_account_id, cf_status and cf_nameservers, then
	// lists the CF records and stamps cf_record_id (+ proxied) onto the matching
	// local rows by (type,name). A domain the account has no zone for is left
	// untouched (stays PowerDNS-only). Truth comes from Cloudflare, not the source
	// panel, so it also heals a box whose source is already decommissioned.
	//
	// SAFETY: metadata-only — it never creates/deletes/repoints a DNS record and
	// never moves live traffic; it never sets cloudflare_enabled so an operator's
	// per-domain opt-out is preserved. Idempotent. After it runs, a normal
	// `bzpanel reassign-ip <old> <new>` (or the IP Migrate button) finally repoints
	// the live Cloudflare origins. Full linux/amd64 server + bzpanel build clean;
	// services vet + cloudflare/dns/transfer suites green.
	//
	// 3.1.224 (2026-09-16) — migration: stop deleting hosting-account customers
	// whose email is "<username>@localhost" (root cause of "some data isn't
	// transferring").
	//
	// mirrorPanelUsers, after upserting a migrated user, cleans up the synthetic
	// "<username>@localhost" customer placeholder the file-transfer step seeds, so
	// two rows never share a username. The cleanup filter was
	// {username, email:"<username>@localhost", role:"customer"} — but a hosting-
	// account customer's REAL email IS "<username>@localhost" (ad7g@localhost,
	// bizenly@localhost, easycrm4u@localhost, …), so the delete matched the very
	// row just migrated and removed it. Every such customer silently vanished from
	// the destination. Confirmed live on a real migration: source had 16 customers
	// (1 real-email + 1 no-username survived, 14 "@localhost"), destination ended
	// with just 2 — the 14 hosting-account customers were inserted then instantly
	// deleted. vendor_admins (real emails) and domains/SSL/ftp were unaffected,
	// which is why only the customer roster looked short.
	//
	// Fix: the cleanup filter now excludes the just-upserted row by _id ($ne), via
	// the new localhostPlaceholderCleanupFilter helper, so it still removes a stale
	// DIFFERENT placeholder but never the migrated row. Regression test locks the
	// invariant. Re-running Sync Panel Records (or a fresh migration) now restores
	// the missing customers. Full linux/amd64 server + bzpanel build clean; services
	// vet + transfer suite (incl. new customer-loss test) green.
	//
	// 3.1.225 (2026-09-16) — migration: two real "data isn't fully transferring"
	// bugs found by auditing a live migration's own transfer_jobs log.
	//
	// (1) Email restore reported 44 bogus failures. RestoreEmail extracts the
	// per-domain mail archive into /var/vmail then unconditionally
	// `chown -R vmail:vmail /var/vmail/<domain>`. When the source domain had NO
	// stored mail the archive is empty, nothing extracts, /var/vmail/<domain>
	// never exists, and the chown hard-failed with "cannot access … No such file
	// or directory" — surfaced as "Failed to restore email for <domain>" for
	// every mail-less domain (44 on the audited migration). Now the chown/chmod
	// are guarded by an os.Stat: no maildir extracted ⇒ nothing to restore ⇒
	// clean no-op instead of a false failure.
	//
	// (2) MongoDB apps with a SHARED user migrated data but no login. RemoteMongoUsers
	// read admin.system.users with find({db:<name>}) — only users whose AUTH db is
	// that database. A multi-tenant app that connects to many dbs (bizenly_bi_*,
	// bizenly_demo_*, …) with ONE shared account defined in `admin`/a primary db
	// was never captured, so 15 dbs restored their data but emitted "no user could
	// be migrated — set a password manually" and the app couldn't authenticate.
	// The query is now find({$or:[{db:<name>},{"roles.db":<name>}]}) so a shared
	// user holding an explicit role on the db comes across too; RestoreMongoUsers is
	// _id-keyed (delete-then-insert) so restoring it once per db is idempotent.
	//
	// (Both found by reading the destination's own transfer_jobs[].logs after a real
	// old→new migration; the tenant-root-not-present warnings on the same job are a
	// downstream symptom of the v3.1.224 customer-deletion bug plus that box's
	// repeated re-migration/reseed history, not a separate clean-run defect.) Full
	// linux/amd64 server + bzpanel + agent build clean; agent + services suites green.
	//
	// 3.1.226 (2026-09-16) — migration: self-heal tenant_id integrity so projects /
	// domains can't "disappear" from a vendor's view after a transfer.
	//
	// Root cause (found by auditing a real migration): a tenant ROOT
	// (vendor_owner/vendor_admin) must carry tenant_id == its own _id, but a
	// migration inserts the root with a FRESH destination _id while normaliseDoc
	// first stamps the SOURCE self-id into tenant_id (idMap has no self-mapping at
	// row-creation time). The mirrorPanelUsers second-pass fixup normally corrects
	// this, but a destination that was re-seeded between REPEATED migrations left
	// the root pointing at a stale previous-install id — and every child row
	// (projects, domains, project_services, …) inherited that stale tenant and
	// dropped out of the vendor's scoped view even though the data was on disk and
	// serving 200s. Confirmed live: 15/20 tenant roots had tenant_id != _id and
	// 21/25 projects had an unresolvable tenant.
	//
	// New TransferService.HealTenantIntegrity (transfer_tenant_heal.go) runs at the
	// end of every Sync Panel Records pass and is exposed as `bzpanel heal-tenants`
	// (aliases fix-tenants / tenant-heal). Three conservative, idempotent, source-
	// INDEPENDENT passes: (1) enforce root.tenant_id == _id; (2) re-point a member's
	// dangling tenant to its parent's tenant; (3) re-point every child row whose
	// tenant_id no longer resolves to its OWNER's tenant (owner resolved by
	// owner_user_id → user_id → linux username). It never rewrites a tenant that
	// already resolves, so good data is untouched. Because it derives everything
	// from the destination's own users, it also repairs a box whose source is gone.
	// Full linux/amd64 server + bzpanel build clean; services vet + transfer suite green.
	//
	// 3.1.227 (2026-09-16) — `bzpanel resync-users`: recover accounts an older
	// migration dropped, without a full re-transfer.
	//
	// A box migrated before v3.1.224 is missing the "<username>@localhost" hosting-
	// account customers that bug deleted. Re-running a whole transfer to get them
	// back is heavy (re-copies files, re-dumps DBs) and cuts the IP over. New
	// TransferService.ResyncUsersFromSource + `bzpanel resync-users <src-ip>`
	// (aliases recover-users / remirror-users) run only the safe subset: mirror the
	// source panel's user roster onto this box (upsert-by-email via the fixed
	// mirrorPanelUsers — never deletes a destination account) and then
	// HealTenantIntegrity. No files copied, no DNS touched, no IP cutover; the
	// source root password is read from BZ_SRC_PASS so it never hits the command
	// line. Idempotent. Full linux/amd64 server + bzpanel build clean; services vet
	// + transfer suite green.
	//
	// 3.1.228 (2026-09-16) — migration: the v3.1.224 customer-loss fix was
	// INCOMPLETE — a second delete path still ate legitimate hosting customers.
	//
	// v3.1.224 stopped mirrorPanelUsers deleting the "<username>@localhost" customer
	// it had JUST inserted (via an _id:$ne guard). But a source panel commonly has
	// BOTH a vendor account "acme" (real email) AND a customer "acme@localhost"
	// sharing the username. While processing the VENDOR, the placeholder cleanup
	// {username:"acme", email:"acme@localhost", role:"customer"} still matched the
	// customer twin — a DIFFERENT _id, so the _id guard didn't protect it — and
	// deleted it. Caught live: a `bzpanel resync-users` run drove customers 2 → 1
	// instead of restoring 16.
	//
	// Root fix: the cleanup exists to drop a synthetic FILE-STEP placeholder, so it
	// must never run for a "<username>@localhost" that is a REAL source account.
	// mirrorPanelUsers now builds the set of source-roster emails and
	// shouldCleanupLocalhostPlaceholder skips the delete whenever the source
	// genuinely contains that "<username>@localhost" address. Regression test added.
	// Full linux/amd64 server + bzpanel build clean; services vet + transfer green.
	//
	// 3.1.229 (2026-09-17) — certbot: auto-pick the ACME account when a migration
	// left the box with more than one ("Please choose an account").
	//
	// A server transfer copies the SOURCE's /etc/letsencrypt/accounts on top of the
	// destination's own install-time account, so the box ends up with TWO ACME
	// accounts. certbot's non-interactive `certonly` then refuses to guess and dies:
	//   certbot failed: … Please choose an account
	//   Choices: ['ubuntu-24.localhost@… (9db7)', 'ubuntu-24.localhost@… (9dfa)']
	// Every SSL issue on the destination (bulk, single, panel-domain, mail-suite)
	// broke with this until an account was pinned by hand. Seen live on a migrated
	// box: panel.betazeninfotech.com SSL install failed with exactly this.
	//
	// Fix (internal/agent/certbot.go): maybeInjectAccount appends `--account <id>`
	// to any `certonly` when >1 account is registered, funnelled through the single
	// runCertbotLong path so EVERY issue call site is covered at once. The chosen id
	// is the account the most existing renewal configs already use (new certs stay
	// on the same account as issued ones), falling back to the lexicographically-
	// first account for determinism. No-op for 0/1 account and for
	// renew/certificates/revoke; an explicit --account is never overridden. Unit
	// tests cover the single-account no-op, the renewal-majority pick, and the
	// certonly-only injection. Full linux/amd64 build clean; agent suite green.
	//
	// 3.1.230 (2026-09-17) — `bzpanel ssl` now routes through the certbot funnel
	// too. v3.1.229 fixed the multi-account "Please choose an account" failure for
	// every issue path that goes through agent.RunCertbot — but the bzpanel `ssl`
	// CLI (cmdSSL) still shelled out to a RAW `certbot certonly …`, the exact
	// anti-pattern certbot.go warns against, so it kept failing on a migrated box.
	// cmdSSL now calls agent.RunCertbot, inheriting the process-wide lock, the
	// transient-retry, and the `--account` disambiguation. Full linux/amd64 bzpanel
	// build clean.
	//
	// 3.1.231 (2026-09-17) — nginx: self-heal a missing /var/cache/nginx on reload.
	//
	// A freshly migrated / re-imaged box can end up with /var/cache/nginx gone: the
	// running master keeps serving (it holds temp-dir FDs from boot), but `nginx -t`
	// then dies with `mkdir() "/var/cache/nginx/client_temp" failed (No such file or
	// directory)`, which blocks EVERY panel reload — domain create, SSL install,
	// panel-domain setup. Hit live setting up panel.betazeninfotech.com after a
	// migration. ReloadNginx now detects that specific failure (isNginxCacheDirError),
	// recreates the standard temp roots owned by the worker user (ensureNginxTempDirs),
	// and retries — same self-heal shape as the existing server_names_hash and
	// missing-cert recovery. Unit test covers the detector. Full linux/amd64 build
	// clean; agent suite green.
	//
	// 3.1.232 (2026-09-19) — domains: choose the DNS provider (Cloudflare / Betazen
	// DNS) at add time, on EVERY add path, defaulting to Cloudflare.
	//
	// Previously there was no per-domain DNS-provider choice: DomainService.Create
	// always built a PowerDNS zone and only auto-connected to Cloudflare when a
	// GLOBAL AutoEnable toggle was on; the dormant "default_provider" setting was
	// never consumed. Now CreateDomainRequest carries `dns_provider`
	// ("cloudflare"|"powerdns"|""). Create resolves it — explicit choice wins, empty
	// follows the operator's global "Default DNS Provider" (now defaulting to
	// Cloudflare), else Cloudflare — and connects the zone to Cloudflare only when
	// the result is "cloudflare" (still gated on Cloudflare being enabled, so it
	// gracefully stays on PowerDNS otherwise). NormalizeDNSProvider +
	// resolveDNSProvider + CloudflareService.DefaultProvider back it; unit tests
	// cover both.
	//
	// Threaded through every entry point: WHM single-add (passes through), cPanel
	// CPanelCreate (explicit field), programmatic /external/domains (passes
	// through), and bulk upload (new `dns_provider` form field → BulkUploadOptions →
	// processBulkRow, replacing the hard-coded SkipCloudflare). Frontend: a "DNS
	// Provider" select (default Cloudflare DNS) on the WHM + User-Panel Add-Domain
	// modals and the shared bulk-upload modal, plus the shared CreateDomainRequest
	// type. Global default flipped from powerdns→cloudflare. Full linux/amd64 build
	// + services vet green; WHM + cPanel tsc clean.
	//
	// 3.1.233 (2026-09-19) — DNS-provider-at-add refinements (extends v3.1.232):
	//   1. DEFAULT flipped back cloudflare -> PowerDNS (Betazen DNS) everywhere:
	//      resolveDNSProvider fallback, CloudflareService.DefaultProvider /
	//      viewFromDoc / Save defaults, and the WHM/cPanel/bulk form defaults.
	//   2. SUBDOMAIN inherits its parent zone's DNS nature: new zoneProvider() reads
	//      the parent's dns_zones row and OVERRIDES the requested provider for a
	//      subdomain (its records live in the parent zone, so it follows the parent).
	//   3. Cloudflare A-record PROXY vs DNS-ONLY choice at add time: new `cf_proxy`
	//      field ("on"|"off"|"") stamps the primary zone's proxy_mode before the
	//      background connect (mail always DNS-only via hard safety; a subdomain
	//      inherits the parent's proxy). Threaded through WHM, cPanel, and bulk; a
	//      conditional "Cloudflare Proxy" select appears when Cloudflare is chosen.
	// Migration-safe with no new code: provider + proxy_mode are existing dns_zones
	// fields already carried by v3.1.222 syncCloudflareZoneConnections. Full
	// linux/amd64 build + services vet + DNS-provider tests green; WHM + cPanel tsc clean.
	//
	// 3.1.234 (2026-09-19) — Nameserver management: the panel's OWN nameservers are
	// now operator-configurable (default 2, max 8) instead of hardcoded dns1..dns4.
	//
	// ConfigService gains GetNameservers (PowerDNS form, trailing dot) /
	// GetNameserverList (clean, for UI) / SetNameservers (validate 2-8 distinct
	// FQDNs via the pure normalizeNameservers helper), stored under the
	// server_config key "nameservers" (default dns1/dns2). New WHM endpoints
	// GET/PUT /config/nameservers + a "Nameserver Management" card on Server
	// Settings (add/remove rows, min 2 / max 8, Save). Every hardcoded consumer now
	// reads the configured list: domain_service.go zone-create (via a
	// SetNameserverResolver hook wired to ConfigService in main.go), transfer DNS
	// import (transfer_service.go via s.configSvc), and ReassignServerIP NS/SOA
	// re-stamp (config_service.go, same struct). agent/dns.go keeps its single
	// hardcoded SOA-primary only as a last-resort fallback (dead when any real
	// caller passes a list). MIGRATION-SAFE: syncServerSettings now copies the
	// {key:"nameservers"} doc source→dest; local backup/restore already dump the
	// whole DB so server_config rides along. Full linux/amd64 build + services vet
	// + nameserver/DNS-provider tests green; WHM tsc clean.
	//
	// 3.1.235 (2026-09-19) — nameserver management: also default the DIRECT DNS
	// zone-create path. v3.1.234 defaulted the configured nameservers only in
	// DomainService.Create (Add Domain); a zone created straight from the DNS page
	// (POST /dns/zones → DNSService.CreateZone, pure pass-through) still got NO NS
	// when the request omitted them. DNSService now takes the same
	// SetNameserverResolver hook (wired in main.go) and fills req.Nameservers from
	// the configured list (else the built-in dns1/dns2 pair) before CreateDNSZone.
	// Backend-only. Full linux/amd64 build green.
	//
	// 3.1.236 (2026-09-19) — mail: subdomain-mail opt-in + Enable-Mail action +
	// shared-mail-hostname config groundwork.
	//
	// A subdomain no longer ALWAYS gets mail: new CreateDomainRequest.SubdomainMail
	// (default false) gates SetupSubdomainMail; a primary domain still always gets
	// mail. Threaded through every add path — WHM + programmatic (pass-through),
	// cPanel (explicit field), and bulk (subdomain_mail form field →
	// BulkUploadOptions → processBulkRow) — plus a "Set up mail for this subdomain"
	// checkbox on the WHM + User-Panel Add-Domain modals and the shared bulk modal.
	// A persisted Domain.Mail flag records the state (primary=true, subdomain=opt-in)
	// so the UI + migration reflect it.
	//
	// New post-create Enable-Mail action for a web-only subdomain: DomainService.
	// EnableMail (+ EnableMailByDomain) → DNSService.SetupSubdomainMail /
	// EnsurePrimaryMail (idempotent); WHM route POST /domains/:id/enable-mail (+ a
	// row action, shown when a domain has no mail) and external API POST
	// /external/email/:domain/enable-mail (email:write, ownership-gated).
	//
	// Shared-mail-hostname groundwork: ConfigService GetMailHostname/SetMailHostname
	// (server_config key "mail_hostname", default mailmx.betazeninfotech.com), config
	// handler + WHM routes GET/PUT /config/mail-hostname, and it's added to
	// syncServerSettings for migration. NOT yet consumed by setupMailServer — that
	// (shared MX, dropping per-domain mail A) lands in the next release. Full
	// linux/amd64 build + vet green; WHM + cPanel tsc clean.
	//
	// 3.1.237 (2026-09-19) — SHARED MX architecture (mail spec points 3 + 4).
	//
	// Mail setup now advertises ONE shared mail host for every domain instead of a
	// per-domain mail.<domain>:
	//   - DNSService.setupMailServer (primary) + SetupSubdomainMail (subdomain) now
	//     point the MX at the configured shared hostname (mailHostFQDN, resolved via
	//     ConfigService.GetMailHostname; default mailmx.betazeninfotech.com) and NO
	//     LONGER create a per-domain `mail` A record. SPF/DKIM/DMARC stay per-domain.
	//   - New DNSService.mailHostnameResolver (SetMailHostnameResolver, wired in
	//     main.go) + mailHostFQDN() helper (trailing-dot content form).
	//   - ensureMailHostRecord publishes the shared host's OWN A record (-> server IP)
	//     in its own zone when that zone is managed here (idempotent, best-effort;
	//     called on every mail setup). No-op when the zone lives off-box.
	//   - EnsureMailHost export + `bzpanel mail-host` (aliases ensure-mail-host,
	//     mail-hostname-setup) to publish/verify the shared host on demand.
	//   - WHM Server Settings → "Mail Hostname" card (GET/PUT /config/mail-hostname).
	// Delivery-neutral for existing domains (their legacy per-domain MX + mail A still
	// resolve to the same server IP and are copied verbatim by backup/transfer); the
	// shared model applies to newly-created domains + the Enable-Mail action going
	// forward. Full linux/amd64 build + vet green; WHM tsc clean.
	//
	// 3.1.238 (2026-09-19) — shared-mail-host A record always uses the PANEL IP.
	//
	// Correctness fix on top of 3.1.237: ensureMailHostRecord was called with the
	// per-domain serverIP, so a domain created with a custom server_ip (or a test
	// passing 127.0.0.1) would have republished the shared mailmx A record at the
	// WRONG address — black-holing inbound mail for the whole fleet. Now:
	//   - DNSService.serverIPResolver (SetServerIPResolver, wired in main.go from
	//     cfg.ServerIP); setupMailServer + SetupSubdomainMail pass panelServerIP()
	//     (this box's own IP) to ensureMailHostRecord, never the per-domain IP.
	//   - ensureMailHostRecord hard-guards the value: it refuses to publish a
	//     non-IP / loopback / unspecified address (net.ParseIP), so a bad IP leaves
	//     the record unset rather than pointing the fleet at 127.0.0.1.
	// Full linux/amd64 build + vet green.
	//
	// 3.1.239 (2026-09-19) — nameserver delegation check + notice (mail spec point 8).
	//
	// For PowerDNS-managed domains, compare the domain's LIVE nameservers (a real NS
	// lookup) against the panel's configured nameservers and surface a notice for any
	// that still point elsewhere:
	//   - DNSService.CheckPowerDNSNameservers (per domain) + AuditPowerDNSNameservers
	//     (fleet sweep, bounded 8-worker concurrency, returns only the mismatches).
	//     Cloudflare-managed domains return state "not_powerdns" (their delegation is
	//     the Cloudflare path's job). Expected NS come from the configured-nameserver
	//     resolver; delegated = every expected NS present in the live set.
	//   - DomainService pass-throughs CheckNameserverDelegation / AuditNameserverDelegation.
	//   - WHM GET /domains/:id/nameserver-status (per domain) + GET /domains/nameserver-audit
	//     (fleet; registered before /:id so it isn't parsed as an id).
	//   - WHM Server Settings → Nameserver card "Check delegation" button lists domains
	//     not pointed at the configured nameservers + the NS to set at the registrar.
	// Read-only (no DNS writes, moves no traffic). Full linux/amd64 build + vet green;
	// WHM tsc clean.
	//
	// 3.1.240 (2026-09-19) — NS delegation check handles subdomains correctly.
	//
	// Live-test follow-up to 3.1.239: a subdomain (e.g. account.bizenly.com) has no
	// NS delegation of its own, so LookupNS returned empty and the per-domain check
	// wrongly reported lookup_failed + "point the registrar" for it. CheckPowerDNSName-
	// servers now detects a subdomain (findParentDomain), follows the PARENT zone for
	// both the provider gate and the live NS lookup, sets ParentZone, and prefixes the
	// message "subdomain of <parent> — delegation follows the parent zone". The fleet
	// audit already only iterates zones (primaries), so subdomains are never double-
	// counted. Full linux/amd64 build + vet green.
	//
	// 3.1.241 (2026-09-19) — mail logo (BIMI), publish side (mail spec point 9a).
	//
	// Upload one shared brand SVG, serve it over HTTPS from the panel, and publish a
	// per-domain default._bimi TXT pointing at it so Apple Mail / Fastmail / Gmail
	// (Gmail needs a VMC) render the logo beside a domain's mail:
	//   - BIMIService (bimi_service.go): SVG stored in server_config _id:"mail_logo"
	//     (migrated like branding). sanitizeBIMISVG HARD-rejects active/unsafe content
	//     (<script>, on*= handlers, javascript:, <foreignObject>, <image> raster, <a>,
	//     external http(s) href/use, DOCTYPE/entity, animation) and WARNS on missing
	//     BIMI PS-profile markers (baseProfile="tiny-ps"/version="1.2"/viewBox/title).
	//     32 KB cap. PublishBIMI/UnpublishBIMI use DNSService.AddRecord/DeleteRecord-
	//     ByNameType (provider-aware → PowerDNS + Cloudflare). Status reports logo_set/
	//     published + a DMARC-enforcement + VMC guidance note.
	//   - BIMIHandler: PUBLIC GET /bimi/logo.svg (image/svg+xml + strict CSP + nosniff
	//     + sandbox — safe to serve from the panel origin). Owner routes: GET/PUT/DELETE
	//     /config/mail-logo; GET/POST/DELETE /domains/:id/bimi.
	//   - WHM Server Settings "Mail Logo (BIMI)" card (upload/preview/remove + warnings)
	//     + Domains row action "Publish BIMI Logo".
	//   - mail_logo added to syncServerSettings for migration.
	// SVG-only (BIMI forbids raster). sanitizer unit tests + full linux/amd64 build +
	// vet green; WHM tsc clean. Webmail sender-logo display (point 9b) is a follow-up.
	//
	// 3.1.242 (2026-09-19) — mail spec point 9b: sender BIMI logo in webmail.
	//
	// (Change is in the SEPARATE mail-suite binary — mail-suite/, its own systemd
	// service + deploy — recorded here as the project-wide changelog.) Incoming mail
	// now shows the SENDER's BIMI logo in the mail-suite webmail, gated on DMARC:
	//   - mail-suite BIMIService: cached DNS lookup of default._bimi.<domain>, then a
	//     lazy SSRF-HARDENED https fetch of the l= SVG (custom DialContext refuses any
	//     non-public resolved IP, refuses redirects, https-only, 32 KB cap, svg
	//     content-type, sanitized) served from a same-origin proxy GET /bimi/logo/:domain.
	//   - ANTI-PHISHING GATE: SenderLogo is stamped onto a message ONLY when it passed
	//     DMARC (Authentication-Results parsed from the raw RFC822 in imap_client;
	//     dmarcPassed()). MailService.stampSenderLogos applies it before header-cache
	//     write + on message fetch. A spoofed From can't borrow a brand's logo.
	//   - webmail: Address/MessageHeader/MessageBody gain sender_logo; Inbox + Thread
	//     render it with graceful onError hide.
	// mail-suite unit tests (DMARC parse, SSRF IP filter, SVG safety, l= parse) +
	// linux/amd64 build + vet green; webmail tsc clean. Completes the 9-point mail spec.
	//
	// 3.1.243 (2026-09-20) — restore /webmail/ (Roundcube) in the bzpanel SSL vhost.
	//
	// panel.<domain>/webmail/ returned the panel's "Cannot GET /webmail/" 404 because
	// the `bzpanel ssl` nginx template (cmd/bzpanel writeNginxSSL) omitted the Roundcube
	// `location ^~ /webmail/` block that config_service.go's own panel-vhost template
	// has — so the panel's "Open webmail" button + the /webmail/sso.php SSO login both
	// 404'd. (Roundcube itself was installed + configured; only the nginx location was
	// missing, lost when an earlier `bzpanel ssl` rewrote the vhost.) Added the
	// /webmail/ alias + php8.2-fpm .php sub-location to the bzpanel SSL/plain template
	// so it survives future regenerations, and patched the live vhost. Verified live:
	// /webmail/ -> 200 (Roundcube login), /webmail/sso.php -> 400 on a bad token (alive,
	// not 404).
	//
	// 3.1.244 (2026-09-20) — fix deploy-software 429 storm (rate-limit + poll bug).
	//
	// /whm/deploy-software 429'd across the board (RATE_LIMITED). Two causes:
	//   1. The per-service deployment poller (DeploySoftwarePage) ran every 1.5s for
	//      ANY service with showDep=true — which includes ERRORED services. When a
	//      request 429'd, fetchOnce's catch left dep=null so `terminal` never flipped,
	//      so dozens of idle errored rows kept hammering /deployments/latest forever —
	//      a self-sustaining storm. Now the fast poll runs ONLY while the service is
	//      actively transitioning (deploying/pending/restarting), backs off to 2.5s,
	//      and re-evaluates on svc.status change (errored/terminal -> one fetch, stop).
	//   2. The per-IP WHM rate-limit default (200/min) was far too tight for the admin
	//      SPA's legitimate bursts. Raised the default to RATE_LIMIT_WHM=2000 (cPanel
	//      600). Kept as a safety backstop (a runaway loop / abuse can't take the box
	//      down) — real admin use never approaches it; operators tune via env. This
	//      box's .env is set higher still.
	//
	// 3.1.245 (2026-09-20) — allow UNLIMITED WHM rate limit (RATE_LIMIT_WHM=0).
	//
	// Operator choice: RateLimiter(maxRequests) now treats maxRequests <= 0 as
	// DISABLED (pass-through, no per-IP cap) instead of a limiter with Max=0 (which
	// would have blocked everything). Set RATE_LIMIT_WHM=0 to turn the WHM request
	// cap off entirely on the trusted owner surface. The login brute-force limiter
	// (LoginRateLimiter, 10/15min) is a SEPARATE guard and stays on regardless. This
	// box's .env is set to RATE_LIMIT_WHM=10000 per operator request — a high finite
	// backstop (never hit by real admin use, still caps a runaway loop / abuse).
	//
	// 3.1.246 (2026-09-20) — inline BIMI logo upload from the domain modal.
	//
	// The BIMI logo upload lived only on Server Settings, so operators on a domain's
	// "Publish BIMI Logo" action had no obvious way to add the image. That action now
	// checks GET /config/mail-logo; if no logo is set it opens a native SVG file
	// picker (pickBimiFile), uploads via PUT /config/mail-logo (32 KB / SVG-only —
	// BIMI can't use raster), then publishes default._bimi for the domain — upload +
	// publish in one click. The Server Settings "Mail Logo (BIMI)" card still works
	// for managing the shared logo. WHM tsc clean.
	//
	// 3.1.247 (2026-09-20) - visible mail on/off state in the domain modal.
	//
	// Operators couldn't tell whether mail was enabled for a domain. The domain
	// detail modal now shows a "Mail" row (emerald "On" / muted "Off" with a mail
	// icon), and the action is state-aware: a green non-clickable "Mail On" chip
	// when enabled, an amber "Enable Mail" button when off. WHM tsc clean.
	//
	// 3.1.248 (2026-09-20) - BIMI upgrade: SVG auto-fix, DMARC enforce, VMC support.
	//
	// A published BIMI logo wasn't showing because of the 3 real BIMI blockers. The
	// panel now handles them:
	//   1. SVG -> BIMI SVG Tiny 1.2 PS: SetLogo now runs normalizeToBIMIPS (adds
	//      version="1.2", baseProfile="tiny-ps", a <title>) so uploads pass the common
	//      validators; NormalizeStoredLogo re-fixes an already-stored logo.
	//   2. DMARC: BIMIService.EnforceDMARC raises a domain's _dmarc to p=quarantine
	//      (or reject) provider-aware; DMARCPolicy()/Status() report it. BIMI needs an
	//      enforced policy (p=none never shows a logo). WHM POST /domains/:id/dmarc-enforce.
	//   3. VMC (Gmail): Get/SetVMCURL + the BIMI record's `a=` tag; WHM GET/PUT
	//      /config/mail-vmc. Gmail renders a BIMI logo ONLY with a VMC (paid cert) -
	//      Apple/Yahoo/Fastmail show without one.
	// Status now carries dmarc_policy / dmarc_enforced / vmc_set / ready + precise
	// per-blocker warnings. mail_vmc added to syncServerSettings. Build + vet green.
	//
	// 3.1.249 (2026-09-20) - BIMI upgrade UI: DMARC-enforce prompt + VMC field.
	//
	// Frontend for 3.1.248: the Domains "Publish BIMI Logo" action, after publishing,
	// checks the returned status and - if DMARC isn't enforced - offers a one-click
	// "Enforce DMARC" (p=quarantine), then reminds that Gmail needs a VMC. Server
	// Settings "Mail Logo (BIMI)" card gains a VMC URL field (GET/PUT /config/mail-vmc).
	// WHM tsc clean.
	//
	// 3.1.250 (2026-09-21) - serialize deploys per project (fix monorepo race).
	//
	// A monorepo's services share ONE node_modules + shared workspace packages at
	// the project root; their install/build do `rm -rf node_modules/@scope && npm
	// install` and `npm run build:packages` there. With the 4-worker pool and no
	// per-project serialization, a "Deploy all" on a 47-service monorepo ran up to 4
	// concurrently, so one service's `rm -rf node_modules/@scope` wiped the workspace
	// symlinks a sibling was mid-`tsc` against -> "Cannot find module '@scope/…'"
	// (TS2307); ~half of deploys failed. runDeploy now takes a per-project mutex
	// (deployLocks, keyed by project id); if held, the job backs off 2s and re-enqueues
	// so the worker stays free for OTHER projects. Same-project deploys run serially
	// (required — shared build tree); different projects still parallelize. Build + vet
	// green.
	//
	// 3.1.251 (2026-10-05) - real Cloudflare->PowerDNS switch + provider reconcile.
	//
	// Switching a domain from Cloudflare to the panel's own PowerDNS used to only
	// set cloudflare_enabled=false; dns_zones.provider stayed "cloudflare" (that
	// string was never written to "powerdns" anywhere), and the PowerDNS
	// nameserver audit read the RAW provider string, so a switched-off domain was
	// dismissed as "not_powerdns" and its panel-NS delegation was never verified —
	// the panel kept showing Cloudflare. On a migrated box the stored provider is
	// only ever a copy of source Mongo (never derived from on-server reality), so
	// every migrated PowerDNS domain was mislabelled. Fixes:
	//   - SetDomainCloudflareEnabled now also flips provider (disable->powerdns,
	//     enable->cloudflare) so stored == effective. cf_zone_id kept for switch-back.
	//   - effectiveZoneIsPowerDNS() (honours cloudflare_enabled=false) replaces the
	//     raw-string gate in CheckPowerDNSNameservers + AuditPowerDNSNameservers.
	//   - DNSService.SwitchDomainToPowerDNS(): ensure the pdns zone exists (rebuild
	//     from Mongo if a migration left it behind), flip the flags, return the
	//     live panel-NS delegation status. Route POST /whm/dns/zones/:domain/
	//     switch-to-powerdns (server.manage).
	//   - DNSService.ReconcileProvidersFromReality(): correct every zone's provider
	//     to match LIVE registrar NS (panel NS -> powerdns, Cloudflare NS ->
	//     cloudflare; unresolved/third-party left untouched). Route POST /whm/dns/
	//     reconcile-providers, `bzpanel reconcile`, and auto-run at the end of the
	//     post-transfer rehydrate so the NEXT migration self-heals. Migration-safe:
	//     classifies by NS hostname, which doesn't change across a server move.
	//   - WHM domain modal: a "Betazen DNS (PowerDNS)" card shows the nameservers
	//     to set at the registrar + live delegation status + Re-check, and the
	//     Cloudflare toggle's OFF path calls the real switch endpoint.
	//   - SSL: friendlier message for Let's Encrypt CAA-recheck timeouts (a
	//     transient reachability hiccup on self-hosted single-IP nameservers, not a
	//     misconfiguration). Live-verified on prod: 4 migrated domains correctly
	//     flipped to powerdns, 37 real Cloudflare domains untouched. Build/vet/tests
	//     green.
	//
	// 3.1.252 (2026-10-05) - lean DNS defaults: www-only CNAME + shared MX on every
	// new domain AND subdomain.
	//
	// Two operator-requested changes to what a new domain/subdomain gets:
	//   1. Drop the legacy `cname.<domain>` flat-alias default. A fresh zone (and a
	//      new subdomain) now gets ONLY the `www` CNAME alias (plus apex A / NS).
	//      Removed from: agent.CreateDNSZone (pdns), DNSService.CreateZone (Mongo),
	//      DomainService.Create's subdomain branch, and the Let's Encrypt SAN lists
	//      in DomainService.Create + app auto-SSL (app_helpers) — a SAN for a name
	//      that no longer resolves would fail HTTP-01, so those had to move together.
	//   2. Shared Betazen MX on by default for SUBDOMAINS too (previously opt-in via
	//      SubdomainMail, v3.1.236). DomainService.Create now always runs
	//      SetupSubdomainMail, so every new subdomain gets MX -> the shared mail host
	//      (mailHostFQDN) + SPF/DMARC/DKIM + Postfix/OpenDKIM registration. A bare MX
	//      without that registration would bounce (virtual_mailbox_domains is a static
	//      list). Primary domains already did this via setupMailServer. Persisted
	//      domains.Mail flag is now always true.
	//   + DNSService.ReconcileMailMX: a conservative one-time sweep (bzpanel reconcile
	//     + post-transfer rehydrate) that repoints a legacy per-domain `mail.<fqdn>`
	//     MX onto the shared host and removes the dead `mail.<fqdn>` A record. It
	//     ONLY touches the panel's own legacy mail host — a custom external MX
	//     (Google Workspace, a third-party relay) or an already-shared MX is left
	//     untouched, so it can never break a domain that points mail elsewhere.
	//     New DNSService.MailHost() accessor for operator tooling. Build/vet/tests green.
	//
	// 3.1.253 (2026-10-05) - mailbox UI shows the shared mail host + shared-host
	// mail SSL is now the default IMAP/POP3/SMTP cert.
	//
	// The Mailbox Details / Connect panels showed `mail.<domain>` as the incoming/
	// outgoing server. Under the shared-MX model that host no longer resolves (it
	// pointed at the OLD server after migration) and has no matching cert, so
	// clients got TLS name-mismatch errors. Now every mailbox shows the ONE shared
	// mail host (mailHostFQDN, e.g. mailmx.betazeninfotech.com) — the host that
	// actually carries the valid cert.
	//   - Backend: EmailHandler.MailHostname + GET /{whm,cpanel}/email/mail-hostname
	//     (resolver wired in main.go from ConfigService.GetMailHostname), so BOTH
	//     panels read one source of truth.
	//   - Frontend: WHM + cPanel EmailPage fetch it and render it for every
	//     Incoming/Outgoing Server row (replacing mail.<domain>); the stale
	//     "run bzpanel mail-ssl / cert may not cover mail.<domain>" notes rewritten.
	//   - bzpanel mail-host-ssl: makes the shared host the DEFAULT Postfix
	//     (smtpd_tls_cert_file) + Dovecot (base ssl_cert) certificate — ensures the
	//     A record, issues the LE cert if missing, validates dovecot config before
	//     reload (restores on failure), installs a renewal deploy hook. One cert for
	//     every mailbox; run post-migration so the destination stops presenting the
	//     snakeoil/self-signed default. Live-verified: 993/995/465/587 now present
	//     CN=mailmx.betazeninfotech.com. Build/vet/tests green.
	//
	// 3.1.254 (2026-10-05) - repoint ALL legacy MX to the shared host + mail
	// backup/restore/migration safety.
	//
	//   - ReconcileMailMX now catches EVERY panel-legacy per-domain mail host, not
	//     just an apex `mail.<own-fqdn>`: it repoints any `mail.<host>` whose host
	//     lives inside a managed zone (incl. a subdomain MX pointing at a parent's
	//     mail.<domain>) to the shared host, and still leaves a custom external MX
	//     (Google, Outlook, a relay — never `mail.<our-zone>`) untouched. The dead
	//     `mail.<host>` A is derived from the value, so a subdomain cleans up the
	//     right record. Fixes 152 legacy subdomain MX the exact-match version skipped.
	//   - Migration: the post-transfer rehydrate now runs `bzpanel mail-host-ssl`, so
	//     a migrated box wires the shared host as its DEFAULT IMAP/POP3/SMTP cert
	//     instead of keeping its install-default snakeoil/self-signed cert.
	//   - Restore: bzpanel-restore.sh runs `bzpanel mail-host-ssl` after the service
	//     restarts (Dovecot's 10-ssl.conf base ssl_cert isn't in the captured set,
	//     so the shared-host default is re-wired idempotently from the restored
	//     /etc/letsencrypt cert). Backup already captures /etc/letsencrypt +
	//     /etc/postfix. Build/vet/tests green.
	//
	// 3.1.255 (2026-10-09) - Deploy Software: live per-app RAM + CPU usage.
	//
	// The Deploy Software page now shows how much memory and CPU each software
	// (project) is using. Every backend service runs as a `sp-proj-*` systemd
	// unit with cgroup accounting on, so the numbers come straight from systemd
	// (MemoryCurrent = the whole process tree: npm + sh + next-server), not a
	// single PID.
	//   - agent.SystemdUnitStats: one batched `systemctl show` (~0.2s for ~120
	//     units) sampled twice ~700ms apart to derive CPU% from CPUUsageNSec.
	//   - ProjectService.ServiceStats + GET /whm/projects/stats (deploy.manage):
	//     per-service, per-project aggregate, and a fleet total. Static services
	//     (nginx-served, no unit) report state only.
	//   - WHM Deploy Software page: each project row shows RAM / CPU% / "N/M up",
	//     plus an "All software" total bar; polls every 8s. Build/vet/tests green.
	//
	// 3.1.256 (2026-10-09) - fix: Deploy Software stats showed 0 for every app.
	//
	// The stored systemd_unit has NO ".service" suffix (sp-proj-<slug>-<name>),
	// but `systemctl show` reports the fully-qualified Id (…​.service), so the
	// stats map keyed by Id never matched the bare-name lookup and every project
	// read 0 MB / 0% / 0 up. Both sides now normalise off the ".service" suffix.
	// Caught by the live cross-check (endpoint 0 vs 122 units ≈ 16.9 GB direct).
	//
	// 3.1.257 (2026-10-09) - Deploy Software: per-service RAM/CPU in the drawer.
	//
	// The project detail drawer now shows each service's live RAM + CPU on its
	// metadata row (e.g. "transport · :3627 · 182 MB · 0.4% CPU"), fed from the
	// per-service data /projects/stats already returns (keyed by service id) via
	// the parent's 8s poll — no new backend call. Shown only for services with a
	// running systemd unit; static ones stay as before. Frontend-only.
	//
	// 3.1.258 (2026-10-09) - DNS: multi-select + bulk delete of records.
	//
	// The WHM DNS Zones page now has a checkbox per record + a header select-all;
	// picking rows shows a "Delete selected" bar that removes them in one call.
	//   - POST /whm/dns/zones/:domain/records/bulk-delete (dns.manage) + DNSService
	//     .DeleteRecordsBulk: deletes each id via DeleteRecord (Mongo wipe + pdns
	//     rrset reconcile), collecting failures instead of aborting, so one stale /
	//     already-gone id doesn't block the batch; returns {deleted, failed}.
	//   - Only rows with a real Mongo id are selectable (a heal-on-read/all-zeros
	//     row keeps its single-delete by-name fallback). Build/vet/tests green.
	//
	// 3.1.259 (2026-10-09) - Dashboard capacity/analytics + SSL issuance resilience.
	//
	// Two changes, shipped together.
	//
	// (1) WHM Dashboard — real capacity, not just bars.
	//   - ServerStatus DTO + GetServerStatus enriched: absolute bytes for
	//     mem/swap/disk (total/used/free/available), swap %, CPU core count,
	//     1/5/15 load averages, uptime seconds. CPU% is now a 2-sample
	//     /proc/stat delta (busy over ~250ms) instead of a since-boot average,
	//     so it reflects current load. Disk reads `df -B1` (byte-accurate,
	//     portable across build targets).
	//   - ActiveApps BUG fix: GetWHMStats counted the empty legacy `apps`
	//     collection (always 0 since the Deploy Software migration). Now counts
	//     running `project_services`; owner sees all, other roles are scoped to
	//     their tenant's projects (userProjectIDs).
	//   - DashboardPage renders "X of Y" for each resource, a swap bar when the
	//     host has swap, cores + load, colour-coded by utilisation (green/amber/
	//     red, red >=90%), and polls server-status every 8s so the card is live.
	//
	// (2) SSL issuance resilience — stop the Let's Encrypt rate-limit cascade.
	//   Root-caused live on prod: 4085 failed validations over 5 days (1600 DNS
	//   "query timed out" from LE's multi-perspective validators against a
	//   single-IP self-hosted nameserver, which then tripped the account rate
	//   limit — "too many failed authorizations (5) per hostname per hour").
	//   IssueLetsEncrypt now funnels certbot through issueWithResilience:
	//     - Pre-flight: resolve the domain from a PUBLIC resolver (1.1.1.1 /
	//       8.8.8.8). If it doesn't resolve publicly, skip certbot entirely
	//       rather than burn an LE failed-auth slot on a not-yet-propagated /
	//       misconfigured domain.
	//     - Bounded retry: on a transient DNS/CAA validation timeout AND only
	//       when the domain actually resolves to THIS server's IP, retry once
	//       after a short pause (LE multi-perspective flakiness is transient).
	//     - Never retry a rate-limit error (that only extends the cooldown).
	//   SSLService gains SetServerIP (wired from cfg.ServerIP in main.go) for
	//   the "points here" check. Net effect: fewer total LE attempts (broken
	//   domains skipped) + transient timeouts self-heal. Build/vet/tests green.
	//
	// 3.1.260 (2026-10-09) - Branded default welcome + error pages for every site.
	//
	// New customer-facing default pages, embedded in the binary (migration/
	// transfer-safe by construction — nothing external to copy), self-healing on
	// boot, and retrofitted onto EXISTING sites.
	//   - internal/agent/defaultpages.go + defaultpages/*.html (go:embed): the
	//     branded welcome page (new-domain placeholder) + the full 4xx/5xx error
	//     set. EnsureDefaultWebAssets writes the error pages to /var/www/sp-errors
	//     (kept OFF /opt/serverpanel so hardening the install dir can't 403 them)
	//     + installs two nginx snippets. WelcomeHTML injects the CMS logo.
	//   - nginx.go: every content-serving vhost (php/static/static-site + their
	//     :443 variants) `include`s the full error set; reverse-proxy vhosts get
	//     GATEWAY errors only (502/503/504, no proxy_intercept_errors) so an
	//     app's own JSON 4xx/5xx passes through untouched.
	//   - system.go CreateDomainDirectory writes the branded welcome page (guarded
	//     by the existing has-landing check so migrated content is never clobbered).
	//   - branding_service.go: new welcome_logo_data_url (CMS), validated to a
	//     real base64 image + HTML-escaped on inject (no attribute-breakout XSS);
	//     Save re-materialises the pages. ServerSettingsPage.tsx: upload field.
	//   - bzpanel default-pages + transfer rehydrate: retrofit EXISTING sites —
	//     add the include to every already-created vhost (nginx -t gated, full
	//     rollback on failure; inserted once per server block; placeholder/
	//     suspended vhosts skipped) and upgrade OLD "Welcome" placeholders to the
	//     branded page. The welcome upgrade matches an exact embedded sentinel, so
	//     real customer content — including an edited welcome page — is never lost.
	//   - Boot ensure is SYNCHRONOUS + EnsureNginxHealthy writes the snippets
	//     before its nginx -t and restarts nginx if a now-valid config left it
	//     down, so a migrated/rebooted box with includes-but-no-snippet self-heals
	//     instead of staying offline. install.sh pre-creates the snippet files.
	//   Reviewed (Opus) for data-loss/nginx-outage/XSS; built+vetted+tested green.
	//
	// 3.1.261 (2026-10-10) - Deploy Software: surface SSL failures in the panel.
	//
	// A Deploy Software deploy builds the service's nginx vhost but treats a
	// certbot failure as non-fatal (HTTP-only) — and that failure was stderr-
	// only, invisible in the panel (operators had to read journalctl to learn
	// WHY https wasn't live). Now:
	//   - models.ProjectService gains a PERSISTED `ssl_error` (distinct from the
	//     transient SSLWarning). CreateService sets it after reconcileVhostFor
	//     when the primary domain ended up with no Let's Encrypt cert on disk
	//     (agent.LetsEncryptCertExists == false) — a human-readable "HTTPS not
	//     active for <domain> …" note.
	//   - suppressHealedSSLError blanks it at read time (ListServices / the
	//     WithContext list / GetService) the moment a cert IS present, so a
	//     later reissue / DNS-propagation clears the banner with no stale note.
	//     Only ever CLEARS (never invents) — an intentionally HTTP service with
	//     no domain is never flagged. A single os.Stat per service, cheap.
	//   - WHM + cpanel DeploySoftwarePage render an amber "HTTPS not active yet"
	//     banner from svc.ssl_error (display-only, React-escaped).
	// Purely additive — no change to deploy success/failure control flow.
	// Also this session: pruned 70 *.deleted-* orphan project dirs (~102G, disk
	// 74%->47%) and diagnosed that a deleted failed-deploy erases its panel
	// record (why the bizenly-platform-dev run wasn't visible). Build/vet/tests/
	// tsc all green.
	//
	// 3.1.262 (2026-10-11) - Deploy Software: async "Import project from JSON".
	//
	// A multi-service import (the reported case: 63 services, ~1h) ran
	// synchronously in the HTTP handler, so it 504'd, the request context was
	// cancelled, and Provision's ATOMIC ROLLBACK deleted the half-built project
	// ("project rolled back" + piles of *.deleted-* dirs). Now the import is an
	// async background job:
	//   - project_import_jobs collection + models.ProjectImportJob.
	//   - StartImportJob runs Provision on a DETACHED context (caller scope
	//     copied via WithCallerScope) so a client/nginx disconnect can't cancel
	//     it. NO per-import deadline on purpose — a timeout would re-trigger the
	//     cancel→rollback→delete at the deadline boundary (each Provision step
	//     keeps its own command timeout; boot-recovery clears a truly-stuck job).
	//   - Handler returns 202 + the job; GET /projects/import-jobs/:id polled by
	//     the WHM import modal (spinner + "keeps running even if you close this";
	//     refreshes the project list on completion; shows the one-line error +
	//     the preserved build log on failure).
	//   - Guards (Opus review): synchronous manifest validation (400 on a bad
	//     submit), a duplicate-import guard (no second Provision racing on
	//     slug/domain uniqueness → no "name-2" dup), full build-log kept on the
	//     job (error_details) so the modal still shows it, a clear "a partial
	//     project may exist — delete it before re-running" message when a
	//     process restart interrupts an import, and RecoverStaleImportJobsOnBoot.
	//   Scope/tenant assignment is byte-for-byte identical to the old inline
	//   call (verified). Built via Sonnet + Opus review + Haiku verify — green.
	//
	// 3.1.263 (2026-10-11) - Live per-service progress for the async import (WS).
	//
	// Watch an "Import project from JSON" unfold in real time instead of a
	// coarse running→done poll. The import now emits live progress:
	//   - import_progress.go: an ImportProgressHub keyed by job id + a nil-safe
	//     ImportProgressReporter carried through Provision via context. Provision
	//     reports each stage (cloning / provisioning) and each service
	//     (building → done{running|needs_env_vars} / failed) — pure side-effects
	//     that can NEVER alter provisioning control flow (nil reporter on a
	//     normal New-Project create, so that path is untouched).
	//   - jobProgressReporter persists services_progress + stage on the job row
	//     AND publishes to the hub. ProjectImportJob gains Stage +
	//     ServicesProgress ([]ImportServiceProgress).
	//   - WS /ws/import-progress/:id (token+role auth, TENANT-GATED to match
	//     GetImportJob — a tenant-scoped caller may only watch their own tenant's
	//     job). The modal seeds from the job poll then streams live deltas, with
	//     the 4s poll kept as a fallback if the socket drops.
	// Reviewed (Opus): Provision hook proven side-effect-only, no races/
	// deadlocks/goroutine leaks, data-safe; the one finding (WS tenant gate) is
	// fixed. Sonnet built the live UI, Haiku verified — build/vet/tests/tsc green.
	//
	// 3.1.264 (2026-10-11) - Export JSON: include service ids + full snapshot.
	//
	// The project "Export JSON" was a portable re-import template that omitted
	// the service id and host-specific fields. It now ALSO carries, as
	// INFORMATIONAL fields (ignored on import — the destination mints fresh
	// ids): the project id + slug, and per-service id, status, systemd_unit,
	// install_dir. So the export reads as a complete per-service record (id,
	// name, port, domain, commands, status, unit, …) — e.g. the service ids for
	// /api/v1/external/* calls — while staying fully re-importable (Import uses
	// only the re-provision fields; the export/import round-trip test is green).
	// ExportProjectInfo + ExportServiceInfo gained the fields; ProjectService
	// .Export populates them from svc.ID/Status/SystemdUnit/InstallDir.
	// 3.1.265 (2026-10-15) — Panel's own HTTPS self-heals after a migration /
	// IP change (no more "Welcome page + wrong cert" on the panel domain).
	//
	// Symptom (live, post-transfer): after migrating a box to a new IP, the
	// hosted accounts came across fine but https://<panel-domain> served a
	// different vhost's cert + the default "Welcome to your new website!" page,
	// and every /whm /user-panel path 404'd — the panel was only reachable by
	// raw IP. Root cause: the panel's OWN Let's Encrypt cert
	// (/etc/letsencrypt/live/<panel-domain>/) doesn't travel with a migration,
	// so on the destination nginx couldn't bring up the panel's :443 block
	// (ReloadNginx quarantines a vhost whose ssl_certificate file is missing),
	// and the panel domain fell through to a hosted account's SSL default.
	// ReconcilePanelDomain (the boot-time self-heal) previously just bailed when
	// the cert was absent ("nothing we can do without a cert to bind").
	//
	// Fix: ReconcilePanelDomain now self-issues the panel's cert when it's
	// missing, then (re)writes the :443 vhost and reloads nginx — so a migrated
	// box recovers its own HTTPS on the next service start with no manual
	// `bzpanel ssl`. Hard-gated so a boot self-heal can never rate-limit us:
	// issuance is attempted only when the panel domain already resolves to THIS
	// box (so the HTTP-01 webroot challenge will pass — a failed validation
	// still burns LE's 5/hostname/hour budget) AND at most once per 1h cooldown
	// (marker file at /var/lib/serverpanel/.panel-cert-selfheal), so a
	// crash-looping service can't hammer Let's Encrypt. ACME contact email reads
	// the vendor_owner row (falls back to admin@<domain>). Preserves the 3.1.97
	// default_server gating (buildPanelVhostSSL with !maintenanceCatchAllActive)
	// and the "leave custom edits alone" conservatism — it only rewrites when
	// the vhost isn't already serving our cert on :443. Best-effort throughout;
	// any failure is swallowed and the server still comes up. Linux build + vet
	// + services tests green.
	//
	// 3.1.264 (2026-10-11) - Export JSON: include service ids + full snapshot.
	//
	// 3.1.266 (2026-10-15) — Server transfer: never ship stale TS incremental
	// build caches (fixes a monorepo coming up "0/N services" after migration).
	//
	// Symptom (live, post-transfer): easycrm4u's 84-service Bizenly monorepo
	// came up 0/84 after a Full transfer. Every shared-package build died with
	// `tsc` TS2307 ("Cannot find module '@bizenly/<x>'") cascading across the
	// workspace, surfaced in the panel only as the opaque `npm error code 2`.
	//
	// Root cause: the per-user file transfer (transferTarExcludes) strips the
	// emitted output dirs (`dist`, `build`) to keep the tarball small, but it
	// KEPT the TypeScript incremental caches (`*.tsbuildinfo`). The base tsconfig
	// uses composite/incremental, so on the destination `tsc -p tsconfig.json`
	// read the stale `tsbuildinfo`, decided every file was already emitted, and
	// produced NO `dist/` — while the matching `dist/` had been excluded from the
	// transfer. Each package's package.json `types`/`main` then pointed at a
	// non-existent `dist/index.d.ts`, so every downstream package/app failed to
	// resolve it. Shipping an incremental cache without its output is strictly
	// worse than shipping neither.
	//
	// Fix: add `*.tsbuildinfo` and `.turbo` to transferTarExcludes so stale
	// incremental caches never ride a transfer — the destination's first build
	// does a clean emit from source. New regression test
	// (TestTransferExcludesDropIncrementalCaches) locks the invariant: if the
	// list strips build output it must also strip the incremental cache.
	// (Operational note: already-migrated boxes self-heal with a one-time
	// `find . -name '*.tsbuildinfo' -delete && npm run build:packages`.)
	// Linux build + vet + agent tests green.
	//
	// 3.1.267 (2026-10-16) — Deploy Software import: actionable hint on a
	// private-repo clone failure instead of raw git plumbing.
	//
	// Symptom: importing a project whose repo is private, without pasting a
	// PAT, surfaced only the raw `exit status 128: ... fatal: could not read
	// Username for 'https://github.com': No such device or address ... expected
	// flush after ref listing` — giving the operator no clue that the fix is to
	// paste a Personal Access Token (the export intentionally never carries one).
	//
	// Fix: sanitiseGitError now appends a short, actionable hint via gitCloneHint
	// for the recognised shapes — auth failure ("could not read Username" /
	// "authentication failed" / "terminal prompts disabled") and
	// "repository not found" — distinguishing "no PAT supplied" from "PAT is
	// invalid/expired/insufficient-scope", and naming the exact scope needed
	// (`repo` classic / Contents:Read fine-grained). Unrecognised errors are
	// passed through unchanged; the token is still redacted. New tests in
	// project_helpers_git_test.go. Linux build + services tests green.
	//
	// 3.1.268 (2026-10-16) — Deploy Software: per-service serial number
	// ("SL No") + strictly ordered, serial "Deploy all".
	//
	// Each service now carries an integer sl_no (serial / deploy order) within
	// its project. The service list, export, and "Deploy all" all sort by it
	// (sl_no asc, created_at tiebreak). New services auto-assign the next free
	// serial (max + 1); the Edit Service modal lets the operator set one to
	// re-order. Carried through BOTH JSON surfaces — the whole-project
	// export/import manifest AND the per-project bulk services JSON — so a
	// cloned project keeps its deploy order (a pre-3.1.268 manifest without
	// sl_no imports by array position, preserving order).
	//
	// "Deploy all" is now deterministic AND serial: previously it enqueued every
	// service onto the shared worker pool, where per-project
	// re-enqueue-on-contention could reorder them. runDeploy was split into a
	// pool-worker lock wrapper + runDeployLocked (the body); the "Deploy all" /
	// webhook fan-out path (runProjectPullAndEnqueue) now holds the project
	// deploy mutex for the whole batch and runs each service inline, in sl_no
	// order, one-after-another (each with its own 15-min budget). A boot
	// backfill (BackfillServiceSlNo) assigns serials to pre-existing services
	// per project in creation order — idempotent, runs once.
	//
	// Touches: models (ProjectService/AddService/UpdateService/ExportServiceInfo
	// + bulk ProjectServiceExport), project_service.go (ordering, AddService,
	// Import, UpdateService, runDeploy refactor, backfill), project_services_json
	// .go (bulk add/edit), main.go (boot hook), WHM + User-Panel Deploy Software
	// pages (SL No badge on rows + editable field), and the public API docs
	// (openapi.yaml + API-Reference.md). New tests: project_slno_test.go. Linux
	// build + vet + services/agent tests green; both SPAs build clean.
	//
	// 3.1.269 (2026-10-16) — fix: sl_no backfill matched no rows (missing-field
	// query bug). Caught by live verification right after the 3.1.268 deploy:
	// all 47 existing services stayed sl_no-less. Cause — a MISSING field does
	// NOT match {sl_no: {$lte: 0}} in MongoDB, and every pre-3.1.268 row has no
	// sl_no field at all, so BackfillServiceSlNo's Distinct/Find selected
	// nothing and assigned zero serials. Fixed to match NOT(>=1), which covers
	// absent, null, and 0. nextServiceSlNo (sort sl_no desc) was already correct
	// (missing sorts as null/lowest). No API/UI change.
	//
	// 3.1.270 (2026-10-16) — fix: private-repo clone/pull fails with a VALID PAT
	// ("could not read Username") when GitHub redirects the request.
	//
	// Symptom (live): creating/importing a project from a private repo with a
	// correct PAT still died — `warning: redirecting to …/bizenly.git/` then
	// `fatal: could not read Username for 'https://github.com'`. Root cause: the
	// panel embedded the token in the clone URL (`https://<token>@github.com/…`).
	// Git DROPS a URL-embedded credential across an HTTP redirect (a security
	// behaviour), and GitHub redirects the git-upload-pack request (trailing-
	// slash canonicalisation), so the redirected request went out unauthenticated
	// → 401 → username prompt → fail. A dummy token reproduced "Authentication
	// failed" (no redirect, rejected on first request) which masked the issue;
	// only a valid token got far enough to be redirected.
	//
	// Fix: authenticate via a host-scoped git CREDENTIAL HELPER instead of a
	// URL-embedded token (agent.GitAuthArgs). The helper answers git's auth
	// challenge on EVERY request — including the redirected one — feeding
	// "x-access-token:<pat>" (GitHub's canonical form; token base64'd so shell
	// metacharacters can't break the snippet). Applied to GitClone, inPlaceSync
	// (fetch), and recloneInPlace; remotes are now stored WITHOUT the token
	// (StripURLToken), keeping the PAT out of .git/config. An http.extraheader
	// was tried first but doesn't answer the 401 challenge, so it was insufficient.
	// Verified on the box: dummy token now reaches "Authentication failed" at the
	// redirected URL (so a valid token authenticates); public clones unaffected.
	// New tests: git_auth_test.go (host parse, URL-token strip, helper form).
	// 3.1.271 (2026-10-24) — Mail survives a server IP change: SPF stops
	// hard-coding the box IP, and reconcile heals legacy MX + stale SPF fleet-wide.
	//
	// Symptom (live, post-migration): after the box moved to a new IP, many
	// domains' email broke BOTH ways — inbound mail vanished and outbound was
	// rejected/spam-filtered. Root causes, all in the mail-DNS layer:
	//   1. Domain bootstrap wrote SPF as `v=spf1 ip4:<server-IP> ~all` — a
	//      hard-coded literal. When the server IP changed, every domain's SPF
	//      kept authorising the DEAD old IP, so receivers failed the new box's
	//      mail (outbound "jachhe na").
	//   2. Reassign-IP only rewrites the ONE old IP it's given, and on Cloudflare
	//      zones it deliberately SKIPS mail records entirely — so SPF/MX/mail-A on
	//      CF domains (and any domain carrying an even older IP generation) never
	//      moved. A real case: sayantankar.com still had MX→mail.sayantankar.com
	//      and SPF ip4:187.127.172.193 (the ORIGINAL box IP, two migrations back).
	//   3. Legacy per-domain MX (mail.<domain>) pointing at the dead IP meant
	//      inbound mail went to a dead server ("asche na").
	//
	// Fix:
	//   - SPF is now emitted as `v=spf1 a:<mailhost> ~all` at EVERY domain-add
	//     path (single / bulk / API all funnel through setupMailServer +
	//     setupMailForSubdomain → DNSService.canonicalSPF). Authorizing the shared
	//     mail host BY NAME means a future IP change updates ONE record (the mail
	//     host's own A) instead of stranding every domain's SPF on a dead literal.
	//   - ReconcileMailMX now ALSO normalizes existing SPF: any bootstrap-shape
	//     `v=spf1 ip4:<X> ~all` whose literal <X> is one of THIS panel's own
	//     historical IPs (current + previous + ip_history on the server-identity
	//     row) is rewritten to the canonical a:<mailhost> form. Hard-gated by
	//     ip_history so a custom SPF, or one authorising a genuine third-party
	//     sender, is NEVER touched (unit-tested: dns_spf_normalize_test.go).
	//     Applied to Mongo + PowerDNS, and propagated to Cloudflare via the sync
	//     hook when run in the (CF-wired) server process.
	//   - The WHM "Reconcile Providers" endpoint now runs ReconcileMailMX as a
	//     best-effort side-effect, giving operators a reliable path that heals MX
	//     + SPF fleet-wide AND reaches Cloudflare zones (the short-lived `bzpanel
	//     reconcile` CLI can't, since its CF sync goroutines die on exit — the CLI
	//     now says so and reports the SPF counts).
	// Linux build + vet + full services/handlers tests green.
	// 3.1.272 (2026-10-24) — Per-zone Resync now upgrades an existing domain's
	// SPF to the IP-change-proof a:<mailhost> form (one-click, reaches Cloudflare).
	//
	// 3.1.271 gave NEW domain-adds the canonical `v=spf1 a:<mailhost> ~all` and
	// taught the fleet reconcile to normalize existing SPF, but the only UI path
	// to the fleet reconcile is an owner curl — so an operator eyeballing a single
	// zone still saw the stale `v=spf1 ip4:<box-IP> ~all` with no obvious button
	// to fix it. ReconcileZone (the per-zone "Resync" button, already wired and
	// already CF-pushing) now runs the SAME ip_history-gated SPF normalization:
	// any bootstrap-shape `v=spf1 ip4:<X> ~all` whose literal is one of THIS
	// panel's own historical IPs is rewritten in Mongo, pushed to PowerDNS by the
	// existing rrset-replay pass, and carried to Cloudflare by an explicit
	// fireCloudflareSync at the end. So clicking Resync on a domain upgrades its
	// SPF in place (report.spf_normalized surfaces the count). Custom / third-party
	// SPF is still never touched (same normalizeBootstrapSPF gate + unit tests).
	// Linux build + vet + services/handlers tests green.
	//
	// 3.1.271 (2026-10-24) — Mail survives a server IP change: SPF stops
	// hard-coding the box IP, and reconcile heals legacy MX + stale SPF fleet-wide.
	// 3.1.273 (2026-10-24) — One-click "Reconcile all (mail/SPF)" button on the
	// WHM DNS Zones page — fixes every domain's mail routing at once.
	//
	// v3.1.271/272 shipped the fix (canonical SPF + ip_history-gated reconcile)
	// but the only all-domains trigger was an owner curl to /dns/reconcile-
	// providers; per-zone Resync handled one domain at a time. The DNS Zones page
	// now has a "Reconcile all (mail/SPF)" button that calls that endpoint and
	// reports what it fixed (SPF upgraded / MX repointed / providers corrected).
	// The endpoint now returns {providers, mail} (it had no other consumer) so the
	// button can surface the mail counts. One click repoints legacy mail.<domain>
	// MX to the shared host and upgrades stale `ip4:<box-IP>` SPF to the
	// IP-change-proof `a:<mailhost>` form across every zone, Cloudflare included.
	// Frontend tsc + Linux build green.
	//
	// 3.1.272 (2026-10-24) — Per-zone Resync now upgrades an existing domain's
	// SPF to the IP-change-proof a:<mailhost> form (one-click, reaches Cloudflare).
	// 3.1.274 (2026-10-26) — Raise fd/task ceilings (deployed apps froze under
	// high concurrency: WhatsApp-campaign bot hit the default ~1024 fds -> EMFILE).
	// Safe design: no app is ever restarted by default.
	//   - CreateSystemdUnit + CreateSystemdService emit LimitNOFILE=65536:1048576
	//     (soft:hard) + finite TasksMax=16384 (new / redeployed / migration-
	//     recovered units).
	//   - bzpanel heal-unit-limits (aliases fix-unit-limits, raise-fd-limits) and
	//     WHM POST /api/v1/whm/maintenance/heal-unit-limits: non-destructive
	//     systemd drop-in (<unit>.service.d/limits.conf; hard clamped to
	//     fs.nr_open) on every sp-proj-*/sp-app-* unit + daemon-reload ONLY.
	//     Restart is opt-in (--restart / body {"restart":true}) and only bounces
	//     running units whose effective LimitNOFILE is still low (skips failed/
	//     activating/already-fixed). Also an atomic, backed-up, nginx -t-guarded
	//     worker_rlimit_nofile 1048576 in nginx.conf (lower values raised).
	//   - Post-transfer rehydrate applies drop-ins only (never restarts).
	//   - ConfigService.UpdateNginx template emits worker_rlimit_nofile 1048576.
	// 3.1.275 (2026-10-26) — One-click "Update Panel" in WHM > Maintenance.
	// GET  /api/v1/whm/maintenance/panel-update/check  (git fetch, behind count)
	// POST /api/v1/whm/maintenance/panel-update/apply  (launches `bzpanel deploy`
	//      via systemd-run in its own transient unit so it survives the serverpanel
	//      restart; deploy builds everything BEFORE restarting, so a failed build
	//      never restarts or bricks the running panel)
	// GET  /api/v1/whm/maintenance/panel-update/status (marker + log tail; UI polls
	//      through the restart blackout). State: /var/lib/serverpanel/panel-update.json,
	//      logs: /var/log/serverpanel/panel-update-<ts>.log.
	//   Hardening: owner-only (vendor_owner) on all three routes; log dir 0750,
	//   log + marker 0600, log_tail redacted (URL userinfo, ghp_/github_pat_ tokens);
	//   check cached ~60s; apply serialized by a mutex; distinct audit action
	//   "panel.selfupdate". TRUST MODEL: self-update does `git reset --hard
	//   origin/<checked-out-branch>` + build + run as root with NO commit/tag
	//   signature check, so push access to the origin repo == root on this panel
	//   — hence owner-only.
	//
	// 3.1.276 (2026-11-05) — One-click "Clear build cache & rebuild" (WHM).
	// Stale build caches (the *.tsbuildinfo / node_modules / .turbo family that
	// caused earlier "0/N build" failures) can now be cleared from the panel —
	// no SSH. Per-item AND bulk on both deploy surfaces, plus a server-side
	// panel-cache flush:
	//   POST /api/v1/whm/apps/:name/clear-cache                      (app.deploy)
	//   POST /api/v1/whm/apps/clear-cache-all                        (app.deploy)
	//   POST /api/v1/whm/projects/:id/services/:svc/clear-cache      (deploy.manage)
	//   POST /api/v1/whm/projects/:id/clear-cache                    (deploy.manage)
	//   POST /api/v1/whm/maintenance/clear-cache                     (server.manage)
	// Applications page: per-row "Clear cache" + toolbar "Clear all caches &
	// rebuild". Deploy Software: per-service "Clear cache" + per-project "Clear
	// all caches". Maintenance: "Clear panel cache" (authcache.InvalidateAll;
	// the Linux page cache is left alone by design).
	//   Safety (reviewed): services/cache_clear.go clears ONLY regenerable
	//   dep/tool caches (node_modules, .turbo, .cache, .parcel-cache, .vite,
	//   .eslintcache, .pytest_cache, .next/cache, *.tsbuildinfo, __pycache__)
	//   and NEVER the built OUTPUT (.next/dist/build/out) — so a failed async
	//   project rebuild leaves the last-served artifact in place (no silent
	//   site-down) and never touches source/.env/.git/uploads/DB. safeCacheWorkDir
	//   gates every delete to a deep path under /home|/opt|/srv|/var/www (no "..",
	//   clean, min depth), and the find passes run via exec args (no shell, so a
	//   custom InstallPath can't inject). Per-service clear on a shared-root
	//   monorepo (no subpath) is refused and steers to the project-level clear so
	//   siblings aren't left without deps. App clear is synchronous (surfaces
	//   build failures); bulk runs on a cancel-detached context so a client
	//   timeout can't leave an app half-built. Built via multi-agent (Sonnet
	//   build + Haiku verify + Opus security, per the established mix).
	//
	// 3.1.277 (2026-11-06) — Port is checked free BEFORE a Deploy Software
	// deploy (parity with Apps). A backend project service's port is now
	// validated up front — before the multi-minute clone/install/build —
	// instead of being silently reallocated AFTER the build:
	//   - Explicit busy port → clear error ("port N is already in use on the
	//     server — pick a free port, or leave it 0 to auto-allocate"). Port 0
	//     still auto-allocates. Mirrors AppService.Deploy, which already did
	//     this; the old project path silently moved the operator's port.
	//   - Wizard pre-check: GET /api/v1/whm/projects/check-port?port=&exclude=
	//     (deploy.manage, literal route before /:id) → {port, free, in_use_by,
	//     suggested}. The New-Software-Project / add / edit forms show live
	//     ✓free / ✗in-use (by which app/service) with a one-click "Use
	//     <suggested free port>".
	//   - Migration-safe: Import sets AutoReassignPort (json:"-", not client-
	//     settable) so a port taken on the DESTINATION box auto-reallocates
	//     instead of hard-failing the whole project import; the reassigned port
	//     propagates to the systemd PORT=, start command, persisted row AND the
	//     nginx vhost (traced: no dead upstream after migration).
	//   - UpdateService validates a port CHANGE the same way (self-exclusion).
	//   Correctness: new shared services.reservePort/decidePort (app_helpers.go)
	//   checks DB (collectUsedPorts: apps + project_services) + OS (isPortFree)
	//   + an in-memory reservedPorts set under one mutex, returning an
	//   idempotent release() held until deploy returns — closing the
	//   check-then-bind TOCTOU so two concurrent deploys can't grab the same
	//   "free" port. AppService.Deploy now routes through the SAME helper, so
	//   an app and a project service can no longer collide on a port (previously
	//   app deploys consulted the apps collection only). DB-free decidePort unit
	//   tests (port_check_test.go). Built via multi-agent (Sonnet build + Haiku
	//   verify + Opus security review — GO, no HIGH findings; the Apps-parity
	//   gap Opus flagged is fixed here).
	//
	// 3.1.278 (2026-11-14) — WHM Backups surfaces & deletes INCOMPLETE DR
	// bundles (disk-fill root cause), + stop leaking them, + MongoDB logrotate.
	//
	// Diagnosed live: prod disk at 86%→75% was NOT the old .deleted-* project
	// junk (already 0) but 175 GB of whole-server DR bundles stranded in the
	// backup STAGING dir (/var/backups/bzpanel/work) plus a 12 GB never-rotated
	// mongod.log. Root cause in scripts/bzpanel-backup.sh: a bundle is built as
	// $RAW_BUNDLE in WORK_ROOT, then encrypted/moved into LOCAL_DIR; when a late
	// step failed ("No space left" writing the ~36 GB .enc), the script die()d
	// and the EXIT trap only removed $STAGE — never $RAW_BUNDLE — so each failed
	// run leaked another tens-of-GB copy into work/, which retention (LOCAL_DIR
	// only) never prunes and the WHM Backups page never listed. Fixes:
	//   - dr_backup_service: ListDRBackups now merges LOCAL_DIR (completed) with
	//     the work/ staging dir (BZ_BACKUP_WORK_DIR, else /var/backups/bzpanel/
	//     work), flagging the latter Incomplete=true (deduped by name, completed
	//     wins). DRBackupPath/DeleteDRBackup resolve across both dirs, so the
	//     owner can download/DELETE a stranded bundle straight from WHM Backups.
	//     The validDRName traversal gate is unchanged (bare filename only).
	//   - WHM BackupsPage: red "Incomplete" badge + tooltip ("failed/partial run
	//     — safe to delete"); encryption column shows "—" for those. Delete
	//     already wired → one-click reclaim.
	//   - bzpanel-backup.sh: cleanup() now also rm -f "$RAW_BUNDLE" on EXIT, so a
	//     failed run no longer orphans its raw bundle (stops the recurrence).
	//   - install.sh: installs /etc/logrotate.d/mongodb (daily, 4-day maxage,
	//     compress, SIGUSR1 reopen) so mongod.log can't grow unbounded again.
	// Applied live same day: deleted 4 stale bundles + rotated the 12 GB log +
	// set retention=1 → disk 75%→36% (249 GB free). Backend build/vet + new DR
	// tests (work/ scan, cross-dir delete/path, dedup) + WHM build all green.
	//
	// v3.1.279 — SECURITY HARDENING. Authorized self-audit of the panel's attack
	// surface ("can the SSL port be hacked / can any port be injected to enter
	// the server?"). No UNauthenticated hole found: JWT validation enforces HMAC
	// (rejects alg:none / RS256 confusion), the Go backend binds 127.0.0.1 behind
	// nginx, and agent mTLS :8443 + mongo(27017)/mysql(3306) are not opened in
	// ufw. But a multi-agent code audit surfaced several AUTHENTICATED
	// privilege-/tenant-escape bugs, all fixed here (each verified by hand):
	//   CRITICAL — self-service "change my password" (reachable by ANY account,
	//     customer included) fed a user-chosen password into
	//     `bash -c "echo 'user:<pw>' | chpasswd"`; a password containing a quote
	//     broke out → remote code execution as root. chpasswd AND pure-pw (FTP)
	//     now receive the secret over STDIN via agent.RunCommandStdin — never a
	//     shell string — with newline/':' injection guarded (setPasswordViaChpasswd).
	//   CRITICAL — the token-authenticated external email API had 3 cross-tenant
	//     IDORs: WebmailLink / CreateMailbox / CreateForwarder accepted a full
	//     address whose domain was not constrained to the ownership-checked
	//     :domain, so any vendor's API token could mint a webmail SSO login into,
	//     create a mailbox on, or redirect inbound mail of ANY other tenant's
	//     domain (mailbox takeover / DKIM-signed impersonation / mail intercept).
	//     All three now enforce the address is under :domain
	//     (ProgrammaticHandler.assertAddressUnderDomain), matching resolveMailboxID.
	//   HIGH — SetupDKIM took a raw :domain URL param into several `bash -c`
	//     (incl. an UNQUOTED `cat <keyDir>/mail.txt`) with no validation → root
	//     RCE; now validator.IsSafeDNSName-gated and the cat moved to argv.
	//   HIGH — migration RestoreMySQL interpolated a SOURCE-server-controlled DB
	//     name into `bash -c "gunzip|mysql <name>"` and a `CREATE DATABASE`
	//     identifier → root RCE / SQLi when migrating FROM a hostile box; now
	//     isSafeMySQLName-gated.
	//   MED — SetDocumentRoot wrote docRoot verbatim into the nginx `root`
	//     directive behind only an absolute-prefix check → nginx-directive
	//     injection; now validator.IsSafeAbsPath-gated.
	//   MED — SSH-key Delete was scoped by _id only, so any User-Panel user (incl.
	//     a customer via CPanelDelete) could delete another tenant's ssh_keys row;
	//     now scoped {_id, user}. SSH-key Add now rejects multi-line keys and
	//     requires a known key-type prefix (authorized_keys option-injection).
	//   LOW — domain-create now gates req.User with IsSafeDNSName (not just
	//     req.Domain, which already was — it reaches the FTP shell command too);
	//     CORS AllowOrigins is now configurable via CORS_ALLOW_ORIGINS (default
	//     "*" stays safe here — Bearer-token auth, no ambient cookie).
	//   TLS (the literal "SSL port" question) — every :443 vhost (panel +
	//     per-domain) now `include`s a shared /etc/nginx/snippets/betazen-ssl.conf
	//     pinning TLS 1.2/1.3 + a modern forward-secret cipher list + HSTS,
	//     dropping nginx's inherited TLS 1.0/1.1 default. Written by
	//     EnsureDefaultWebAssets (boot/self-heal) + pre-created in install.sh, and
	//     retrofitted onto existing vhosts via ApplySSLHardeningToExistingVhosts
	//     (rollback-safe, nginx -t gated), wired into `bzpanel default-pages`.
	// REPORTED to the owner, NOT changed here (need a product decision): (1) 2FA
	// is advertised but unimplemented — Enable2FA/Verify2FA are stubs and login
	// never checks TOTP; latent only, since nothing sets two_factor_enabled=true.
	// (2) is_super_admin bypasses server.manage in RequirePermission, so an owner
	// granting it to a vendor_admin unintentionally unlocks server-level ops
	// (transfer-token issue → root's SSH private key). Backend server + bzpanel
	// build + go vet + agent package tests all green. Not live until bzpanel deploy.
	//
	// v3.1.280 — SECURITY: is_super_admin no longer bypasses server.manage
	// (closes the v3.1.279 "reported, not fixed" #2). RequirePermission used to
	// let ANY is_super_admin=true user skip EVERY permission check, including
	// server.manage — the gate on ~50 host-ROOT endpoints: reboot, Mongo/MySQL
	// admin + raw config + credential rotation, server IP reassign, cross-tenant
	// /admin/vendors management, and the account-transfer surface whose token
	// Issue writes an attacker-supplied key into /root/.ssh and whose public
	// redeem returns root's PRIVATE key. So an owner who promoted a vendor_admin
	// to super-admin "for their tenant" unintentionally handed them server root.
	// Fix: a super-admin still bypasses TENANT-level permissions but must now
	// hold server.manage EXPLICITLY (only the platform owner does by default) to
	// pass a server-root route — it falls through to the normal permission check
	// instead of short-circuiting. vendor_owner is unaffected (bypasses at the
	// role check above); normal staff with an explicit server.manage grant are
	// unaffected. BEHAVIOR CHANGE: a promoted super-admin vendor_admin now gets
	// 403 on server-level WHM surfaces — use the owner account, or have the owner
	// grant server.manage explicitly. Backend build + go vet green.
	//
	// v3.1.281 — FIX: a server transfer/migration left STATIC-FRONTEND project
	// sites serving the generic "Welcome to your new website!" placeholder
	// instead of their built SPA. Root cause: a Deploy-Software frontend/static
	// service is served by a project vhost whose nginx `root` is the build
	// output (build_dir, e.g. .../dist). A transfer re-registers the domain and
	// writes the DEFAULT domain vhost (root=/home/<u>/domains/<d>/public_html,
	// PHP), and the post-transfer rehydrate rebuilt mail/DNS/FTP/MySQL/WP/
	// ssh-keys but NEVER rebuilt project vhosts — so the static site's
	// dist-pointing vhost was clobbered and never restored. Confirmed live after
	// a migration to a new IP on 2 sites (menu.hoteldreamsinn.com,
	// theangelglobal.com): build/deploy succeeded, the panel showed the service
	// "inactive" (a static site has no process, so that was cosmetic), but nginx
	// served public_html's stale welcome page. Fix:
	// ProjectService.ReconcileAllProjectVhosts rebuilds every static-frontend
	// project vhost from live DB state (merged spec → root = build_dir),
	// certbot-FREE (reuses the existing cert, so a bulk run can't trip the LE
	// rate limit) and nginx -t guarded via CreateProjectVhost (which cleans up
	// the clobbering generic vhost first). Wired into RunAllRehydrates so it runs
	// automatically on every future migration AND on the manual WHM "Rehydrate
	// all" button + `bzpanel heal-after-transfer` (ProjectService now wired into
	// the bzpanel heal path too). Backends keep their reverse-proxy vhost through
	// a transfer, so they're intentionally left untouched (no churn). New unit
	// tests cover the static-frontend selection. Backend server + bzpanel build +
	// go vet + tests green. Not live until bzpanel deploy.
	//
	// v3.1.282 — FEATURE: bulk GitHub-token (PAT) update across projects. The WHM
	// Deploy Software page gains a "Git Token" button that opens a picker — select
	// any number of projects (with search + select-all), paste ONE new PAT, and
	// apply it to all of them at once, instead of editing each project's token by
	// hand after a token rotation/expiry. Backend: POST /projects/bulk/rotate-pat
	// (ProjectService.BulkRotatePAT) encrypts the token ONCE and applies it via a
	// single TENANT-SCOPED UpdateMany — a non-owner can only touch their own
	// tenant's projects (closes the cross-tenant id gap that per-project
	// rotate-pat left open), and the response reports updated-vs-requested + the
	// masked token (secret never echoed). Route registered as a literal
	// /bulk/rotate-pat before /:id so Fiber doesn't parse "bulk" as an id. New
	// unit tests cover id parsing + the empty-PAT / no-valid-ids guards. Backend
	// server + bzpanel build + go vet + tests + WHM tsc --noEmit all green. Not
	// live until bzpanel deploy (frontend needs a full turbo build on the VPS).
	//
	// v3.1.283 — FIX: duplicate "Required DNS records" row when a service's
	// primary domain is ALSO durably attached to it. attached_domains is built
	// from every Domain row whose proxy_service_id points at the service, and a
	// primary domain legitimately carries that link (its vhost reverse-proxies to
	// the service too) — so the panel rendered the primary BOTH as the primary
	// chip and as an "additional" attached domain, and DnsHint printed its A
	// record twice. Backend: new additionalDomainNames / pure excludePrimaryDomain
	// strips the primary from the attached list at every API + export site
	// (ListServicesWithContext, ListServices, GetService, AddService, project
	// export) — fixes existing live data on display with NO DB migration (the
	// primary keeps its proxy link, it's just not double-counted). UpdateService
	// now clears a stale proxy link when a primary is CHANGED to an already-
	// attached domain, preventing the bad state at the source (and a server_name
	// collision). Frontend: DnsHint dedupes aliases + drops any equal to the
	// primary, and the attached-domain chips filter the primary out, so even a
	// stale cached response can't double-render. New unit test for
	// excludePrimaryDomain. Backend server + bzpanel build + go vet + tests + WHM
	// tsc --noEmit all green. Not live until bzpanel deploy.
	//
	// v3.1.284 — FIX: static-frontend reconcile no longer serves a hard 500 when
	// the build is missing. ReconcileAllProjectVhosts (v3.1.281) repoints a
	// migrated static site's nginx root at its build_dir; if the migration
	// brought the service's DB row across but NOT its built dist, that root has
	// no index.html and nginx's SPA fallback (try_files $uri /index.html) loops
	// on the missing /index.html → a bare 500 (worse than the welcome
	// placeholder it replaced). Seen live on theangelglobal.com after a
	// heal-after-transfer (menu.hoteldreamsinn.com, whose dist WAS present, came
	// up 200). New guard staticServeMissingIndex: a pure static serve (root set,
	// nothing proxied) whose build_dir has no index.html is now SKIPPED — the
	// existing vhost is left in place (no 500) and rebuildProjectVhostNoCert
	// returns a distinguishable errStaticNotBuilt. ReconcileAllProjectVhosts
	// counts it as Skipped (not Failed) and names the domains needing a redeploy
	// in the heal summary Note, so the operator sees exactly which sites to
	// rebuild. The real fix for such a site stays "redeploy to build the dist";
	// this just stops a missing build from degrading to a hard 500 on every
	// future migration. New unit test staticServeMissingIndex (temp-dir, covers
	// missing/present index + proxied + no-root). Backend server + bzpanel build
	// + go vet + tests all green. Not live until bzpanel deploy.
	//
	// v3.1.285 — FIX: "GitHub token diye o upgrade hochhe na" — a large Deploy
	// Software project (e.g. 84-service "Bizenly Platform") 429'd the operator's
	// OWN session mid-deploy, so Rotate-PAT + Deploy silently failed and git kept
	// pulling with the stale/revoked token ("remote: Invalid username or token.
	// Password authentication is not supported for Git operations.").
	//   ROOT CAUSE: the Deploy Software drawer polled GET
	//   /projects/:id/services/:svc/deployments/latest once PER service row while
	//   any was transitioning (WHM every 2.5s, User-Panel every 1.5s). On 84
	//   services that is ~2000 req/min — at or over the per-IP rate limit
	//   (RATE_LIMIT_WHM default 2000; RATE_LIMIT_CPANEL 600) — so the operator's
	//   Rotate-PAT POST and Deploy POST got 429 "Too many requests". The rotate
	//   never persisted (handleRotatePAT shows the error toast, keeps the old
	//   token), and the next deploy decrypted the OLD project PAT → GitHub reject.
	//   FIX (structural): new batched endpoint GET /projects/:id/deployments/latest
	//   (ProjectService.LatestDeploymentsForProject — one $sort+$group aggregation
	//   returns the latest deployment per service, keyed by service-id hex),
	//   registered on both the WHM and cPanel project groups. The drawer now polls
	//   this ONCE per interval and feeds each ServiceDetail row its deployment via
	//   a `sharedDep` prop (pollManaged); rows no longer self-poll. Per-project
	//   deploy-progress load drops from O(services) to O(1) — a flat ~1 req/3s
	//   regardless of service count — so a Deploy-all can't 429 the operator out
	//   of rotating a token or deploying.
	//   FIX (diagnosis): gitCloneHint now also matches GitHub's CURRENT bad-PAT
	//   wording ("invalid username or token", "password authentication is not
	//   supported") — the old matcher only knew "...or password", so this exact
	//   failure surfaced with no "paste a fresh PAT" guidance. New unit test
	//   TestGitCloneHint_InvalidToken_ModernGitHubWording.
	//   Verified: GOOS=linux server build + go vet (services/handlers/routes) +
	//   native services tests + WHM & cPanel tsc --noEmit all green. Not live
	//   until bzpanel deploy.
	//
	// v3.1.286 — IMPROVE: Deploy "Health check (port bind)" crash diagnosis. A
	// backend service that prints its env banner then exits before binding its
	// port (seen on Lamda Infotech Waapi / node-express :4151 after the
	// 189.72.154.9 migration) failed with only the generic "Port :N never opened
	// — service crashed on start" + raw journal, so the operator read it as a
	// PORT problem when it is really the app crashing. diagnoseStartCrash now
	// recognises the dominant post-migration cause — a backing service
	// (MongoDB/Postgres/MySQL/Redis/external API) being unreachable: Mongo
	// server-selection / network / auth errors, generic ECONNREFUSED / ETIMEDOUT
	// / ENOTFOUND, and DB-port markers (5432/3306/6379) — plus missing-required-
	// env-var aborts and a generic unhandled-rejection fallback. Each hint names
	// the likely fix (the env var usually still points at the OLD host after a
	// transfer) so the operator fixes the connection string instead of chasing a
	// phantom port bug. Panel-side diagnosis only — a genuinely unreachable DB
	// still needs the operator to correct the env var / reachability. New
	// table-driven unit test TestDiagnoseStartCrash (11 cases). GOOS=linux server
	// build + go vet + native services tests green. Not live until bzpanel deploy.
	//
	// v3.1.287 — FEATURE: FTP account management in BOTH panels (User Panel +
	// WHM). Pure-FTPd virtual users existed in the backend (agent/ftp.go,
	// ftp_accounts collection, one auto-created root account per domain, package
	// max_ftp_accounts) but had NO management surface — vendors couldn't even see
	// their auto-created FTP credentials, let alone add accounts. New FTPService
	// (list / create / reset-password / delete) mirrors DatabaseService's
	// tenant-scoping (ownership via domain OR stamped owner username); new
	// FTPHandler + routes under /api/v1/whm/ftp (perm-gated: ftp.view/create/
	// manage) and /api/v1/cpanel/ftp (tenant-scoped in the service layer). New
	// permissions ftp.view/create/manage granted to owner/admin/staff/customer
	// (full) and developer/support (view). Create enforces the package
	// MaxFTPAccounts cap (best-effort — skipped when the package is unresolved),
	// blocks duplicate usernames, and sanitises the username suffix to [a-z0-9_];
	// the domain's primary (root) account cannot be deleted. Passwords are shown
	// once (Pure-FTPd stores only a hash). New WHM + cPanel "FTP Accounts" pages
	// (sidebar + routes) with create/reset/delete + copy-once credential modal.
	// FIX (latent): the auto-created root FTP row now stamps `user` (the owner),
	// which user-delete cleanup and transfer-sync already query by — previously
	// left empty, so a deleted user's root FTP row leaked; List also heals it on
	// read from the domain owner. New unit test TestSanitiseFTPSuffix. Verified:
	// GOOS=linux server build + go vet + native services test + WHM & cPanel
	// tsc --noEmit all green. Not live until bzpanel deploy.
	//
	// v3.1.288 — FEATURES: (1) Betazen Mail (webmail) forgot-password + recovery
	// email, and (2) editable forwarder keep-copy. Both migration-safe.
	//   (1) FORGOT PASSWORD / RECOVERY EMAIL. New `recovery_email` field on the
	//   Mailbox doc (so it rides along in a server transfer — mailboxPrepare
	//   copies whole docs — with no extra migration step). New PUBLIC, rate-
	//   limited panel endpoints /api/v1/mail-reset/{recovery-email,recovery-
	//   email/get,forgot,reset} (handlers/mail_reset_handler.go + EmailService
	//   methods in email_mailbox_reset.go): set/get recovery email re-auth with
	//   the mailbox password (doveadm auth test); forgot emails a hashed, 30-min,
	//   single-use token link to the recovery address via the panel mailer (no
	//   account enumeration — always 200); reset consumes the token and re-sets
	//   the Dovecot password through the existing UpdateMailbox path (re-seeds
	//   webmail SSO too). TTL index on mailbox_reset_tokens. The mail-suite proxies
	//   these for the webmail (same-origin, forwards X-Forwarded-For so the
	//   panel's per-IP limiter throttles the real client), and the webmail gains a
	//   "Forgot password?" link + /forgot + /reset pages + a Settings → Accounts
	//   "Recovery email" section. Config WEBMAIL_PUBLIC_URL builds the reset link.
	//   (2) FORWARDER KEEP-COPY EDIT. New EmailService.UpdateForwarder + PUT
	//   /email/forwarders/:id (WHM + cPanel) edits an existing forwarder's
	//   destinations and keep-a-copy setting in place (source immutable), re-
	//   applying the Postfix alias. WHM + cPanel Email pages get an Edit action +
	//   modal. Transfer-safe: forwarder rows (incl. keep_copy) already sync whole-
	//   doc by domain + the Postfix map is rehydrated post-transfer.
	//   Verified: GOOS=linux panel server build + go vet + native services tests;
	//   mail-suite backend build + vet; webmail + WHM + cPanel tsc all green. Not
	//   live until bzpanel deploy (+ a webmail `vite build` for the mail-suite).
	//
	// v3.1.289 — FIX: freshly issued SSL certs now cover www.<domain> by default,
	// so https://www.<domain> works out of the box. Root cause (seen live on
	// konsultkaro.com: apex loaded, www failed with a wrong-principal TLS error):
	// the nginx vhost already lists www in server_name, but a cert with ONLY the
	// apex SAN makes the www 443 handshake fail. Previously only Reissue added
	// www — and it added www+cname UNCONDITIONALLY, which could fail a reissue on
	// a domain without a www record. Now a single central helper
	// (SSLService.ensureWWWAliases) runs on EVERY issue path (fresh, reissue,
	// reuse-check): it adds www.<d> + cname.<d> only when they resolve to THIS
	// server (preflightDNS pointsHere), so an unreachable or Cloudflare-proxied
	// www is simply omitted — no whole-cert failure, and CF SSL is left alone.
	// Reissue no longer force-adds www; it relies on the preflighted central
	// path. Existing apex-only certs (incl. migrated ones, which copy the
	// source's cert material verbatim) are healed by a Reissue. New unit test
	// TestMergeAlias. GOOS=linux server build + go vet + services tests green.
	// Not live until bzpanel deploy.
	//
	// v3.1.290 — FIX: SSL issuance no longer aborts on a single transient DNS
	// timeout. The panel's authoritative nameservers (ns1/ns2.<panel>, PowerDNS)
	// run on one IP, so a public recursor (1.1.1.1/8.8.8.8) intermittently times
	// out querying them — and preflightDNS did ONE lookup, so one unlucky timeout
	// made issueWithResilience return "DNS not ready" and skip certbot entirely,
	// even though the record is present and the site answers on :80. Seen on
	// maasaradatransport.com (NS=ns1/ns2.betazeninfotech.com, apex A timed out
	// from 1.1.1.1 while www resolved + :80 = 200, cert = panel default → no cert
	// issued). preflightDNS now retries the lookup up to 3× (5s each, 2s apart,
	// stops early if the caller's ctx is cancelled) before declaring the domain
	// unresolvable, so a flaky single-IP NS no longer blocks issuance. The
	// durable alternative for such domains is moving DNS to Cloudflare (reliable
	// anycast NS + edge SSL) via the existing WHM Cloudflare connect flow.
	// GOOS=linux server build + go vet green. Not live until bzpanel deploy.
	//
	// v3.1.291 — FEATURE: "Open with terminal" on the WHM Deploy Software project
	// drawer (next to "Open folder") — opens a web terminal that lands in the
	// project's root directory. Frontend-only. The button opens /whm/terminal in
	// a new tab with ?user=<project.user>&cwd=<project.project_dir> (falls back to
	// /home/<user> or /home when project_dir isn't stamped). TerminalPage now
	// reads those deep-link params: it connects the shell as the requested user
	// (owner-only; backend re-validates) and, on the FIRST connect only, injects
	// a `cd '<dir>'` keystroke so a token-refresh reconnect doesn't yank the
	// operator back. The cd goes through the normal stdin path, so the per-user
	// shell sandbox still applies (a dir outside $HOME is rejected by the rcfile,
	// not silently granted) — and a project dir lives under its user's home, so
	// it is reachable. Single-quote-escaped against odd path characters. WHM
	// tsc --noEmit green. Not live until a full frontend build (served from disk).
	// v3.1.292 — FIX: nightly DR backup no longer pins one core for an hour and
	// the box no longer freezes under it. Diagnosed live on the migrated 31 GB
	// Hostinger box (189.72.154.9): a daily ~09:00 IST CPU spike + freeze was the
	// whole-server backup (bzpanel-backup, OnCalendar 03:17 UTC) single-threaded
	// `tar -czf` over ~130 GB of /home — which included a 61 GB leftover
	// `/home/migration.tar` — and the box had ZERO swap (the old install.sh swap
	// gate only fired under 4 GB RAM), so the memory+IO spike had no cushion and
	// stalled every process.
	//   - scripts/bzpanel-backup.sh: both heavy tars now run through pigz
	//     (parallel gzip; already installed) via --use-compress-program, so the
	//     spike is spread across cores and far shorter. Output stays standard
	//     gzip → restore (`tar xz`) is unchanged; gzip fallback is byte-identical
	//     to the old `tar -czf`. The /home capture now excludes leftover
	//     migration tarballs, stray DR bundles (*.tar.gz.enc) and .deleted-*
	//     graveyards so junk can't bloat the bundle / fill the disk mid-run.
	//   - install.sh: ensure a swap cushion on EVERY box (not just <4 GB RAM) —
	//     create a min(RAM,8 GB)/floor-2 GB swapfile when none exists, vm.swappiness=10.
	// Operator still runs (I'm gated from prod writes): delete /home/migration.tar,
	// add swap now, move the backup OnCalendar off IST-peak, and restart the
	// crash-looping sp-proj-bizenly-platform-dev-web-workstation app (its own
	// `TypeError …'bind'` loop — not a panel bug). Both scripts `bash -n` clean;
	// server build + go vet green. Not live until bzpanel deploy (ships scripts).
	//
	// v3.1.293 — FIX: a flaky auto-added www/cname alias can no longer fail the
	// apex cert. Root-caused live on 189.72.154.9: "SSL eto time nichhe" was
	// Let's Encrypt's mandatory multi-perspective validation timing out against
	// the panel's SINGLE-IP authoritative nameserver (ns1 AND ns2 both resolve
	// to 189.72.154.9; PowerDNS itself is healthy — 186 µs latency, ZERO udp
	// drops, ~0.7 qps — so the loss is on the upstream path to that one IP, not
	// local). The certbot log showed 552 "DNS problem: query timed out", the
	// biggest single bucket being 130 on www.gsgs.easycrm4u.com. Because certbot
	// validates every SAN in ONE atomic order, that one wobbly www alias — which
	// the panel auto-adds as a best-effort nicety (ensureWWWAliases) — was
	// failing the WHOLE cert, including the apex that would have validated,
	// which then burned LE's 5-failed-auths/hour/host slots and cascaded the
	// account into rateLimited.
	//   - ensureWWWAliases now RETURNS the aliases it added (www./cname.).
	//   - issueWithResilience gained an apex-only fallback: on any non-rate-limit
	//     failure when best-effort aliases were auto-added, it strips them
	//     (removeHosts) and retries with the apex alone — the apex already
	//     preflighted as pointing here, so it issues even when www is flaky.
	//     Rate-limits are still NEVER retried (another attempt deepens the
	//     cooldown); operator-requested SANs are never stripped.
	// Does NOT fix the apex-level timeouts (vghftf/pnlmatrix/mail.* — the pure
	// single-IP-NS cases); the real remedy there is a SECONDARY nameserver on a
	// different IP/network so LE's remote validators have a second path. New
	// TestRemoveHosts; existing SSL tests + go vet + GOOS=linux server build
	// green. Not live until bzpanel deploy.
	//
	// v3.1.294 — FEATURE: DNS record management on the external programmatic API
	// (/api/v1/external/dns/:domain). The zone bootstrap seeds only the apex A +
	// the single www CNAME (the legacy flat cname.<apex> was dropped in
	// v3.1.252), and the external API previously had NO DNS-record endpoint — so
	// an integrator who added a domain via the API could not create a
	// cname.<domain> alias record programmatically (only from the panel UI),
	// which in turn meant a subsequent API SSL issue couldn't cover it. New
	// endpoints, each per-domain-ownership gated (RequireDomainOwnership route
	// gate AND the service's own assertCallerOwnsDomain — double-checked, same
	// as SSL/Email):
	//   - GET    /api/v1/external/dns/:domain            (scope dns:read)  list records
	//   - POST   /api/v1/external/dns/:domain            (scope dns:write) add a record
	//   - DELETE /api/v1/external/dns/:domain/records/:id (scope dns:write) delete one
	// Body is the panel's models.CreateRecordRequest, so e.g.
	// {"type":"A","name":"cname","value":"<server-ip>"} or
	// {"type":"CNAME","name":"cname","value":"<domain>."} creates the alias.
	// Adds scopes dns:read/dns:write to AllAPITokenScopes; ProgrammaticHandler
	// gains a SetDNSService setter (constructor signature unchanged), wired in
	// cmd/server/main.go. Thin wrapper over the existing DNSService.{List,Add,
	// Delete}Record — behaviour/validation/tenant-scope identical to the panel.
	// go vet + GOOS=linux server build green. Not live until bzpanel deploy.
	//
	// NOTE (not a code fix — infra): the live "SSL eto time nichhe" / erp-demo.
	// easycrm4u.com ERR_CERT_COMMON_NAME_INVALID is the single-IP-NS limitation —
	// ns1..ns4+dns1/dns2.betazeninfotech.com ALL resolve to the one IP
	// 189.72.154.9, so LE's multi-perspective DNS validation intermittently
	// times out (worst on the big 248-record easycrm4u.com zone) → failed-auth
	// rate-limit → no cert → nginx serves the panel's own cert → CN mismatch.
	// Durable remedy: put the affected zones on Cloudflare (as betazeninfotech.
	// com already is) or stand up a real secondary NS on a different network.
	//
	// v3.1.295 — FIX: a missing /var/cache/nginx can no longer brick nginx.
	// Found live during the 3.1.294 deploy: the serverpanel vhost sets
	// `client_body_temp_path /var/cache/nginx/client_temp;`, and on the migrated
	// box /var/cache/nginx was GONE — the running master kept serving off
	// boot-time FDs, but `nginx -t` died with mkdir()…failed, which blocks EVERY
	// reload (SSL install, domain create) AND would make nginx fail to START on
	// the next reboot → all sites down. The agent reload path already self-heals
	// this reactively (ensureNginxTempDirs, v3.1.231), but the CLI/boot paths
	// didn't, so a freshly migrated box sat on a landmine. Now closed two ways:
	//   - EnsureDefaultWebAssets (runs on every serverpanel/bzpanel start, i.e.
	//     every deploy) proactively calls ensureNginxTempDirs — an existing box
	//     is healed on its next restart, before any reload is attempted.
	//   - install.sh drops /etc/tmpfiles.d/bzpanel-nginx-cache.conf so systemd
	//     recreates the temp/cache roots early on EVERY boot, before
	//     nginx.service — covering the reboot-to-outage path the runtime heal
	//     can't (nginx would already have failed to start).
	// Applied live on 189.72.154.9 this session (dirs created + tmpfiles rule) —
	// `nginx -t` now passes. bash -n install.sh + go vet + GOOS=linux server &
	// bzpanel build green. Not live until bzpanel deploy.
	//
	// v3.1.296 — subdomain-mail opt-in restored + cname.<domain> removed
	// end-to-end, consistently across EVERY path (manual / bulk / API / heal /
	// transfer). Two operator-requested changes:
	//
	//  A. MAIL is opt-in again. v3.1.252 had made DomainService.Create wire mail
	//     (MX/SPF/DMARC/DKIM + Postfix/OpenDKIM) UNCONDITIONALLY, ignoring the
	//     subdomain_mail field + "Set up mail for this subdomain" checkbox that
	//     the UI, the request model and the docs all still advertised as opt-in.
	//     So a web-only subdomain (e.g. restaurant.easycrm4u.com) got mail records
	//     it never asked for. Now a single `domainHasMail` decision drives BOTH
	//     the persisted Domain.Mail flag AND whether any mail wiring runs:
	//       - SUBDOMAIN: mail only when subdomain_mail=true (any path) — default OFF.
	//       - PRIMARY: always on via UI/bulk (unchanged); the external API
	//         (Source=="api") never auto-provisions mail — opt in with
	//         subdomain_mail:true or POST /email/{domain}/enable-mail.
	//     Gated SetupSubdomainMail (subdomain branch), CreateZone's setupMailServer
	//     (new internal CreateZoneRequest.SkipMail), and the EnsureDKIMForDomain
	//     safety-net. The handlers/frontend/bulk plumbing already carried the flag
	//     (WHM+cpanel send subdomain_mail; bulk maps opts→req) — only the service
	//     gate was missing. Enable-later works on every path via EnableMail.
	//
	//  B. cname.<domain> flat alias REMOVED everywhere. v3.1.252 dropped it from
	//     the single-create + app SAN lists but MISSED the bulk SSL SAN
	//     (domain_bulk_service), the project SAN/server_name builder
	//     (project_helpers.expandImplicitAliases, also used by transfer recovery),
	//     ensureWWWAliases, the nginx vhost server_name templates (PHP-FPM, proxy,
	//     static, suspended — Go-template + fmt.Sprintf forms), and the bzpanel
	//     heal-dns backfill + heal-www cert/server_name heal — all of which still
	//     referenced a cname record that no longer gets created, so certbot kept
	//     requesting a cname SAN that fails HTTP-01 and burns an LE failed-auth
	//     slot. All now www-only. An operator-stored cname.<x> alias already on a
	//     project is preserved (not stripped, not expanded). Need a cname.<domain>?
	//     create it explicitly via the new external DNS API (v3.1.294).
	//
	//  Docs: openapi.yaml + docs/postman/API-Reference.md + the Postman collection
	//  updated for the DNS endpoints, the dns:read/dns:write scopes, the
	//  subdomain_mail field + API mail-off-by-default, and the cname removal.
	//  New TestExpandImplicitAliases_{NoCname,PreservesOperatorCname}; full
	//  internal/... tests + GOOS=linux build of all 4 binaries green. Not live
	//  until bzpanel deploy.
	//
	// v3.1.297 — FEATURE: enable mail later, from every surface. The companion to
	// v3.1.296's mail-off-by-default: a domain/subdomain created web-only (and
	// every API-created domain) can now be flipped to full mail on demand, so the
	// operator can "turn the mail server on in the future, then add mailboxes".
	// Single enable already existed (WHM UI + external API); this adds BULK enable
	// everywhere + the missing cPanel single, all through one tenant-safe choke
	// point:
	//   - DomainService: BulkEnableMail(ids) + BulkEnableMailByName(domains), and
	//     EnableMail now routes through GetByID (tenant scope). enableMailFor
	//     gained a per-domain ownership check (GetCallerScope.AssertOwns) so EVERY
	//     path — UI single, UI bulk, API single, API bulk — is confined to the
	//     caller's own domains; a non-owned domain just fails its row.
	//   - Routes: WHM POST /domains/bulk-enable-mail; cPanel POST
	//     /domains/:id/enable-mail (was missing) + /domains/bulk-enable-mail;
	//     external API POST /email/bulk-enable-mail (scope email:write). Response
	//     is the bulk shape {total,success,failed,items[{domain,success,error}]}.
	//   - Frontend: WHM bulk "Enable Mail" in the selection action bar (single
	//     per-row already existed); cPanel per-row "Enable Mail" (shown when
	//     mail is off) + bulk. tsc --noEmit clean both apps.
	//   - Docs: openapi.yaml + API-Reference.md + Postman collection document the
	//     single + bulk enable-mail endpoints.
	// New models.Bulk{EnableMailRequest,EnableMailByNameRequest,MailItem,
	// MailResponse}. internal/{services,handlers} tests + GOOS=linux server &
	// bzpanel build green. Not live until bzpanel deploy.
	//
	// v3.1.298 — FIX: enforce "no mail on app / opted-out domains" from our side +
	// honour an email-less guest link. Two panel behaviours were quietly producing
	// dead email accounts:
	//   1. EmailService.CreateMailbox created a mailbox ROW on a domain with mail
	//      OFF — no MX, not a Postfix virtual_mailbox_domain — so the account could
	//      never send or receive. It gated nothing. Now it (and CreateForwarder)
	//      REFUSE a known-but-mail-off domain with a clear "enable mail first"
	//      error. This is the single service choke point, so it covers the UI
	//      single-create, bulk upload, the programmatic API, AND guest links at
	//      once. Primary domains added via UI/bulk are always Mail=true; API-added
	//      and opted-out subdomains are mail-off until Enable Mail / subdomain_mail
	//      — so the operator turns mail on (v3.1.297), then adds the mailbox.
	//      Unknown-to-panel domains keep the legacy /var/vmail fallback untouched.
	//      v3.1.89 removed the internal admin@ auto-create, so no setup path is
	//      affected.
	//   2. Guest-link max_mailboxes:0 was silently coerced to 5 (if maxMb<=0 → 5),
	//      so an integrator could never mint an email-less link and an app-domain
	//      guest login always offered ≥1 (dead) mailbox. MintGuestLinkRequest
	//      .MaxMailboxes is now *int: unset → 5, explicit 0 honoured, negative
	//      clamps to 0 — AND a mail-off domain FORCES the cap to 0 regardless
	//      (resolveGuestMailboxCap, unit-tested). The guest Session now returns
	//      mail_enabled; GuestLinkPage shows an "Email isn't available for this
	//      domain" notice instead of the mailbox/forwarder UI when mail is off.
	// Docs: openapi.yaml + API-Reference.md + Postman updated for the mailbox
	// mail-enabled precondition (400) and the guest-link 0 / mail-off semantics.
	// New services.EmailService.DomainMailEnabled. TestResolveGuestMailboxCap +
	// full internal/... tests + GOOS=linux all-4-binaries build + cpanel tsc green.
	// Not live until bzpanel deploy.
	//
	// v3.1.299 — FEATURE: "Mail DNS Setup" — host mailboxes on the panel while the
	// domain's DNS / main server lives elsewhere. Answers the operator's question
	// "mail create amar ekhane habe but DNS onno jaigai — ami take ki DNS setup
	// korte bolbo?". Mailbox creation was ALREADY DNS-independent (CreateMailbox
	// registers the domain in Postfix virtual_mailbox_domains + OpenDKIM locally),
	// but there was no surface telling the operator which records to publish at the
	// external DNS provider, and Enable-Mail hard-errored without a PowerDNS zone.
	//   - New read-only DNSService.MailDNSSetup(domain) → models.MailDNSSetup: the
	//     exact records to publish wherever DNS is authoritative — MX → shared mail
	//     host, SPF (a:<mailhost>), DKIM (mail._domainkey, read off disk; empty
	//     until a key exists), DMARC, + an informational mail-host A — PLUS
	//     mail-client (IMAP 993 / POP3 995 / SMTP 587) settings for Outlook /
	//     Thunderbird / the Betazen Mail Flutter app. Reports dns_managed_here +
	//     live-NS delegated + mail_enabled so the UI can say "publish these at your
	//     provider" vs "already done". Tenant-scoped (AssertOwnsDomain). Helpers:
	//     zoneExists, readDKIMValue (falls back to a subdomain's parent selector),
	//     domain2zoneKey.
	//   - Endpoints: cpanel + WHM GET /email/dns-setup/:domain (perm email.view),
	//     external API GET /email/:domain/dns-setup (scope email:read). EmailHandler
	//     gained a DNSService ref (SetDNSService, wired in main.go);
	//     ProgrammaticHandler.MailDNSSetup.
	//   - Enable-Mail now works for EXTERNAL-DNS domains: enableMailFor branches on
	//     zone existence — panel subdomain → SetupSubdomainMail, primary w/ zone →
	//     EnsurePrimaryMail, else → new EmailService.RegisterLocalMailDomain (Postfix
	//     + OpenDKIM only, no DNS). Without this the v3.1.298 mail-off guard could
	//     trap a zoneless external-DNS domain (no way to flip Mail=true).
	//   - Frontend: whm + cpanel EmailPage get a "Mail DNS Setup" button → modal
	//     (records table w/ copy buttons + status chips + mail-client settings),
	//     domain picked via the page's existing selector. New models/mail_dns.go.
	//   - Docs: openapi.yaml (MailDNSSetup/MailDNSRecord/MailClientSettings schemas
	//     + path), API-Reference.md, Postman — new endpoint + external-DNS enable.
	// internal/{services,handlers} tests + GOOS=linux all-4-binaries + whm & cpanel
	// tsc green. Not live until bzpanel deploy.
	//
	// v3.1.300 — FIX: Cloudflare nameserver MISMATCH detection + self-healing stamp.
	// Real-world failure (konsultkaro.com went fully dark): the panel's Cloudflare
	// token saw a zone whose assigned nameservers were one pair (hayes/priscilla),
	// but the domain was actually delegated/active on a DIFFERENT Cloudflare account
	// with a different pair (alfred/meera). The old CheckNameservers reported this as
	// a generic "not yet delegated to Cloudflare", and the WHM domain drawer told the
	// operator to "point the registrar's nameservers to the Cloudflare ones above" —
	// i.e. copy the WRONG pair — which takes the domain down. The operator had to
	// discover the real pair in Cloudflare's own dashboard and fix the registrar by
	// hand.
	//   - New pure, unit-tested deriveNameserverState(zoneStatus, cfNS, current,
	//     lookupFailed) adds state "nameserver_mismatch": when the registrar's LIVE
	//     nameservers are all Cloudflare but are NOT this zone's assigned pair, it
	//     returns an explicit warning naming BOTH pairs and telling the operator NOT
	//     to copy the panel's pair (the live zone is in another CF account / was
	//     re-created). Helpers nsLooksCloudflare, allCloudflare.
	//   - CheckNameservers now self-heals the stored dns_zones stamp on every live
	//     read (new refreshZoneStamp: cf_zone_id/cf_status/cf_nameservers) so a
	//     re-created zone's NEW pair + id propagate everywhere without a manual
	//     verify, and no non-live consumer ever shows a stale pair. The assigned pair
	//     changes whenever a CF zone is deleted + re-created — the stale-state trap.
	//   - Frontend (whm DomainsPage): the CF status block renders the mismatch state
	//     as a red "Nameserver mismatch" + full-width warning banner instead of the
	//     misleading "copy the pair above" line. CloudflarePage already surfaces
	//     state+message in a toast, so it inherits the fix. Cloudflare is owner-only
	//     (server.manage), so cpanel is unaffected.
	// TestDeriveNameserverState (8 cases, incl. the mismatch + both pairs in the
	// message) + full internal/services tests + GOOS=linux all-4-binaries + whm tsc
	// green. Not live until bzpanel deploy.
	//
	// 3.1.301 (2026-12-09) — Trustworthy CPU/RAM history + top-processes on the
	// dashboard. "server er CPU history dekhte pabo + kon process CPU khachhe" —
	// the history infra existed but was buggy, and neither it nor the process
	// view was where the operator looks (the dashboard). Fixes + surfacing:
	//   - CPU was MISMEASURED: MonitoringService (LiveMetrics + the 60s
	//     collectAndStoreMetrics) used `top -bn1 | grep Cpu(s) | awk '{print $2}'`
	//     = the `us` (user) field ONLY, undercounting real CPU (ignored
	//     sy/ni/wa/...). Both now reuse getCPUPercent() (dashboard_service.go:
	//     /proc/stat busy% = 100-idle, 250ms sample) so the Monitoring page,
	//     live metrics, and the dashboard all agree.
	//   - History read was TRUNCATED: HistoricalMetrics did Find().Sort(asc).
	//     Limit(500) and ignored interval, so a 24h view returned only the oldest
	//     ~500 samples (~8h); 7d/30d far worse. Rewritten to a time-bucket
	//     aggregation ($group floor-to-bucket + $avg) that spans the WHOLE period
	//     with bounded points. New metricsBucketSeconds(period, interval) ladder
	//     (1h→60s … 30d→7200s) with a ≥900-bucket safety clamp so the $limit can
	//     never drop the newest points. The handler's interval default was "5m"
	//     (and the UI never sends interval) → every call forced a 300s bucket →
	//     7d/30d exceeded $limit 1000 and, under the ascending sort, SILENTLY
	//     dropped the newest ~3.5 days; default is now "" so the period ladder
	//     applies (Opus HIGH fix). metric=="" guarded (no cross-metric $avg).
	//   - 1-minute load average is now stored as a history metric; retention
	//     raised 7d→31d so the 7d/30d views actually have data.
	//   - WHM Dashboard gains a CPU & RAM history mini-chart + a "Top processes
	//     by CPU" card (reuses GET /monitor/history and /processes?sort=cpu).
	//     Monitoring page gains a Load(1m) chart + top-processes panel; its
	//     formatTime now includes the date on 7d/30d so multi-day points don't
	//     collapse onto one clock-time key (Opus MED fix). Shared components
	//     HistoryMiniCharts + TopProcessesCard (no duplication).
	//   TestMetricsBucketSeconds (incl. the clamp + real long-range cases).
	//   Built via multi-agent (2× Sonnet build + Haiku verify + Opus design
	//   review — NO-GO on the 7d truncation, fixed here + re-verified green).
	//   Not live until bzpanel deploy.
	//
	// 3.1.302 (2026-12-13) — FIX: in-panel "Update Panel" self-update failed
	// with `go: module cache not found: neither GOMODCACHE nor GOPATH is set`
	// / `bzpanel: build server: exit status 1`.
	//
	// Root cause: the "Update Panel" button runs `bzpanel deploy` inside a
	// transient systemd unit spawned from the serverpanel service — a root
	// process whose environment has no usable HOME. Go's os.UserHomeDir() on
	// Unix reads ONLY $HOME, so without it the toolchain can't derive GOPATH
	// and every `go build` aborts. (The frontend npm/turbo step survived
	// because Node's os.homedir() falls back to getpwuid; Go does not — which
	// is exactly why the operator saw the SPA bundles refresh and then only
	// the Go builds die.) The manual SSH `bzpanel deploy` never hit this
	// because an interactive login shell already exports HOME=/root.
	//   - cmd/bzpanel: new goBuildEnv() resolves a real home (env → passwd db
	//     → /root) and sets HOME + a sane PATH on BOTH `go build` execs (the
	//     cmdRebuild 4-binary loop + rebuildMailSuite). It deliberately does
	//     NOT force GOPATH/GOMODCACHE/GOCACHE — once HOME is set Go derives
	//     them itself and still honours any `go env -w` cache relocation.
	//     Overridden keys are filtered from the inherited env first so there's
	//     exactly one of each (glibc getenv returns the first match).
	//   - internal/handlers/panel_update.go: the self-update's systemd-run now
	//     passes --setenv=HOME=<home> so the whole deploy (git/npm/go) gets a
	//     correct environment — belt-and-suspenders with goBuildEnv.
	//   No behaviour change for the interactive SSH deploy (HOME=/root already
	//   → identical effective env). Reviewed by an Opus adversarial pass (one
	//   LOW go-env-override regression it found is fixed here). build+vet+
	//   handler tests green.
	//   BOOTSTRAP: the fix lives in the very binaries that are currently
	//   broken, so the button can't self-deploy it — the operator must run
	//   `bzpanel deploy` over SSH ONCE to seat the new binaries; thereafter
	//   the in-panel Update works.
	//
	// 3.1.303 (2026-12-13) — MongoDB cache default scales with RAM (was a flat
	// 0.5 GB). "server a application gulo eto aste cholche keno" on 189.72.154.9
	// (32 GB RAM, ~100 hosted apps sharing one mongod): the WHM MongoDB config
	// page defaulted CacheSizeGB to 0.5 whatever the box size, so the first Save
	// (to enable remote access) wrote cacheSizeGB: 0.50 into mongod.conf. With
	// ~2 GB of tenant data and a 512 MB cache, one tenant's un-indexed 2-second
	// poll (waapiapp.messages COLLSCAN, 1.14 M docs, ~800 ms) re-read the whole
	// collection each time and evicted every OTHER app's pages: 260 M page
	// reads in 8 h, mongod pinned at ~60% CPU, tiny createIndexes taking 15-29 s.
	//   - recommendedMongoCacheGB(MemTotal): RAM/8 rounded to 0.25, clamped to
	//     [0.5, 8] (0.25 under 2 GB; legacy 0.5 when RAM is unknown). RAM/8, not
	//     mongod's own ~RAM/2, because the box is shared with the hosted apps.
	//   - GetMongoDBConfig: the default is now that recommendation, the on-disk
	//     cacheSizeGB overlays the saved value (so a raw edit / the heal below is
	//     what the next Save writes back), and the response carries
	//     recommended_cache_size_gb (bson:"-", never stored).
	//   - HealMongoCacheOnBoot: one-time (marker in server_config) lift of a
	//     mongod still on the legacy <=0.5 GB cap to the recommendation —
	//     applied LIVE via wiredTigerEngineRuntimeConfig (new
	//     agent.SetMongoCacheSizeRuntime), no mongod restart, then persisted to
	//     mongod.conf + the saved config. A value the operator raised above 0.5,
	//     or a conf with no cacheSizeGB line, is left alone.
	//   - whm EditMongoDBConfigPage: shows the recommendation and an amber
	//     "too small for this server's RAM" warning with a one-click fix.
	// Live box already fixed by hand (cache 4 GB at runtime + conf, the missing
	// createdAt/updatedAt indexes, loopback /etc/hosts for self-called
	// Cloudflare-proxied API hosts): avg TTFB over 102 vhosts 0.289 s -> 0.038 s.
	// TestRecommendedMongoCacheGB / TestParseMongodCacheGB /
	// TestReplaceMongodCacheGB + internal/services + internal/agent tests +
	// GOOS=linux all-4-binaries + whm tsc green. Not live until bzpanel deploy.
	//
	// 3.1.304 (2026-12-13) — WHM "Disk Cleanup" page (Server → Disk Cleanup,
	// owner only). "ei sob delete korar system ache admin panel a?" — until now
	// freeing a full disk meant SSH: on 189.72.154.9 the disk sat at 88% (a
	// 61 GB stray migration.tar, old DR bundles, expired File Manager trash,
	// apt cache) and the nightly backup had been failing on ENOSPC for a week.
	// The page shows what is reclaimable and deletes ONLY what the owner ticks
	// and confirms — nothing here ever runs on a timer.
	//   - GET  /whm/disk-cleanup        scan (read-only): disk bar + categories
	//     + stray large files (>= 500 MB, idle >= 1 h, in /home /root /tmp
	//     /var/tmp). `partial` when the 90 s scan budget ran out.
	//   - POST /whm/disk-cleanup/clean  {categories:[...]} — the request names
	//     categories, never paths; every category is RE-SCANNED server-side.
	//     Categories: removed/failed deploy dirs (*.deleted-<ts> / *.failed-<ts>
	//     older than 7 d — the sweep softDeleteDir's comment promised), File
	//     Manager trash older than 15 d (admin + every account), rotated logs
	//     older than a day, apt cache (`apt-get clean`), incomplete DR bundles
	//     in work/ (> 6 h old), older DR bundles, systemd journal (keep 200 MB).
	//     The last two are "caution" and unticked by default. One run at a
	//     time (409 while busy), 9-minute budget.
	//   - POST /whm/disk-cleanup/delete-file {path} — one stray large file; the
	//     path must match a fresh scan exactly, plain unlink of a regular file.
	//   - GET  /whm/disk-cleanup/usage  "what is using the disk": nice'd
	//     `du -x` of the main system dirs + each home, cached 10 min.
	//   Safety, hardened after an Opus security review (verdict was NO-GO on
	//   the first draft; findings 1-6, 8, 9 fixed here):
	//   - A DR bundle only counts as a backup when its .sha256 sidecar exists
	//     (bzpanel-backup.sh writes it last). DRBackup gains has_checksum; a
	//     bundle without it is never the "newest backup we keep" and is never
	//     offered for deletion. This is a real incident, not theory: during the
	//     manual cleanup the newest file WAS a truncated bundle from the failed
	//     run, it was kept, and the four good bundles were deleted. The Backups
	//     page now badges such a bundle "Unverified — no checksum".
	//   - Anything inside an account home is deleted with THAT account's
	//     uid/gid (setpriv … rm -rf --one-file-system), never as root, so a
	//     tenant swapping a directory for a symlink between scan and delete
	//     gains nothing. The identity comes from the home directory's OWNER and
	//     must be a hosting uid (>= 1000, not nobody) — a directory merely
	//     NAMED /home/mongodb or /home/root never becomes a privileged delete.
	//   - Root-side log deletes go through os.Root on /var/log and only unlink
	//     a regular file (no RemoveAll); log dirs owned by a hosting account
	//     are skipped. auth.log / wtmp / btmp / lastlog / faillog / sudo /
	//     fail2ban / audit are never offered.
	//   - A trash item that could not be fully removed keeps its .meta.json
	//     (otherwise it vanished from the trash list while still on disk);
	//     directory reads are batched and ctx-aware (a tenant cannot balloon
	//     panel memory with a million entries); rm stderr is capped.
	//   Not covered yet: *.no-git-<ts> / .src / .reclone deploy leftovers.
	// internal/services/disk_cleanup_service.go (+ _owner_unix/_owner_other,
	// 21 TestDiskCleanup_* tests), handlers/disk_cleanup_handler.go, whm
	// DiskCleanupPage + sidebar entry. internal/services + agent + handlers
	// tests, GOOS=linux all-4-binaries, go vet, whm tsc green. Not live until
	// bzpanel deploy (needs the frontend build too).
	//
	// v3.1.305 — FIX: "Unit sp-proj-… not found" when a project was migrated
	// while it was being deployed. The unit file is never copied by a migration
	// and the source's in-flight status was: the new server showed "Deploying…
	// 40%" forever and Run answered with a raw systemctl error.
	//   - Start / Restart / Run (service and project level) on a service with no
	//     unit on this server queue a full deploy instead of failing; the API
	//     answers data.deploy_queued=true + a message. Stop records "stopped".
	//     Rolling restart deploys such services afterwards instead of aborting.
	//   - Migration: in-flight service / deployment rows are closed on copy and
	//     named in the transfer log; re-running no longer duplicates history.
	//     Recovery takes the project's deploy lock, runs in sl_no order, checks
	//     the port before reporting "running", keeps needs_env_vars services
	//     stopped, and records a "migration" deployment with the failure reason.
	//     It also built static frontends inside dist/ (not copied, so every SPA
	//     failed) and used a second framework list that lost pinned runtimes.
	//   - Boot: deploys interrupted by a panel restart are closed (the queue is
	//     in memory), which also clears rows already stuck by this bug.
	//   - A deploy that exceeded its 15 min budget could not save its failure
	//     and stayed "Deploying…"; progress is now saved on its own context.
	//     Install/build no longer die at RunCommand's 5 min cap.
	//   - Abandoned .git/*.lock files (>15 min) are removed before a sync.
	//   - Apps: Redeploy installs a missing sp-app-* unit; Start/Restart say so.
	// project_unit_recovery.go + tests; boot sweep, Run, Restart all and the
	// expired-budget path also exercised against a real MongoDB. The systemd
	// start itself is NOT yet verified on a Linux host. Not live until bzpanel
	// deploy (needs the frontend build too).
	//
	// v3.1.306 — mail after a server transfer, duplicate domains, tenant and
	// system-account isolation, backup space check, Go security updates.
	//   - MAIL FLAG: a transfer did not carry Domain.mail, and domains older than
	//     the flag never had it, so New mailbox / forwarder was refused on
	//     domains whose mail works. The transfer now copies it, and every start
	//     (and post-transfer rehydrate) turns it on where there is a mailbox, a
	//     forwarder, or a zone apex whose MX points here. Never turned off.
	//   - UNUSED SUBDOMAIN MAIL DNS: v3.1.252–295 wrote MX/SPF/DMARC for every
	//     subdomain and a transfer copied them all. A transfer now leaves those
	//     of subdomains without mail behind (panel-generated shape only; if the
	//     source's mailboxes cannot be read, everything is copied). Cloudflare
	//     sync no longer pushes them. Existing servers: `bzpanel mail-cleanup`
	//     lists them, `--apply` removes them from panel + PowerDNS after saving a
	//     copy. Nothing is removed automatically; Cloudflare is never deleted
	//     from.
	//   - Transfer DKIM tables: a substring grep skipped example.com when
	//     shop.example.com was already listed, leaving its mail unsigned.
	//   - ADD DOMAIN: a name that already exists answers 409 and says who has it,
	//     before any folder or nginx file is written (was a raw Mongo E11000
	//     after the vhost had been replaced).
	//   - SECURITY: a panel user or migrated row named after a Linux system
	//     account (root, www-data, …) can no longer run jobs, apps, projects or
	//     terminals as that account. App detail / start / stop / logs / webhook
	//     check the owner (any tenant could reach any app by name). The unused
	//     User Panel /deploy API, which ran tenant build commands as root, is
	//     gone; /deployments opens Deploy Software.
	//   - BACKUP: free space is checked before a DR bundle is built.
	//   - DISK CLEANUP: offers .src/.reclone temp clones and .no-git-<ts> folders.
	//   - Go modules: fiber, fasthttp, jwt, mongo-driver and others updated for
	//     known CVEs. Some x/* and excelize advisories need a newer Go and remain.
	// Not yet exercised on a live server: a full transfer with the new mail
	// filter, and mail-cleanup --apply against a real PowerDNS.
	//
	// v3.1.307 — FIX: sites showing "Welcome to your new website!" after a server
	// transfer although their app was running (theangelglobal.com and four
	// Bizenly apps, 2026-12-14).
	//   - The per-user file copy skipped every folder named env, dist, build or
	//     target. That dropped real source (scripts/env/, so ~40 apps failed to
	//     build) and built sites. Only unambiguous cache names are skipped now;
	//     virtualenvs and Cargo targets are recognised by content.
	//   - A service that failed to build during a transfer kept the plain
	//     public_html nginx config, and no later deploy corrected it: deploys
	//     reported success while visitors saw the default page. The config is now
	//     checked after every successful deploy, at the end of a transfer (also
	//     for backends, not just static sites) and at panel start. Only the plain
	//     default config is replaced; suspended, maintenance and hand-written
	//     ones are left alone, and the old file is restored if nginx refuses the
	//     new one. A repaired domain without a certificate gets one on deploy.
	//   - Services that fail during a transfer are deployed once more at its end,
	//     and the transfer log names every app domain that still needs attention.
	// The copy rules are tested with real GNU tar. A complete server-to-server
	// transfer with this version has not been run yet. The copy rules come from
	// the DESTINATION panel, so the new server must run v3.1.307 or later.
	// v3.1.308 — sites that did not load, or loaded only part of the time, after a
	// server move because DNS still had the old server's IP.
	//   - Transfer: the old server's IP was guessed from each domain's main A
	//     record. For a domain whose main site is on another machine that moved the
	//     wrong records: the other machine's names were pointed at the new server
	//     and the old server's subdomains were left behind. The addresses now come
	//     from the old server itself; every other address is kept, also in SPF.
	//   - Reassign IP: for subdomains the PowerDNS change was written under a
	//     doubled name (new.example.com.example.com), so the real record kept the
	//     old IP. Fixed, and such doubled records are removed. Other values of the
	//     same name (a second A record, a Google verification TXT) and the TTL are
	//     now kept, and failures are written to the transfer log.
	//   - Cloudflare: a name with both the old and the new IP loads only part of
	//     the time. The IP sweep and every sync now remove the second record when
	//     it is an address this panel moved away from; an unknown second address is
	//     reported in the sync log. Mail hosts are never touched.
	//   - Former server IPs are carried over in a transfer, so an address from two
	//     moves ago is still recognised.
	//   - New: bzpanel stale-ips [--apply] [<old-ip>...] lists (and removes) these
	//     left-overs at Cloudflare.
	// stale-ips was run on the live server. A complete server-to-server transfer
	// with this version has not been run yet; install it on the new server first.
	// v3.1.309 — the platform owner can move a domain or subdomain to another
	// account.
	//   - A new subdomain could already go to any vendor, but one that existed
	//     under another account could only be deleted and added again. WHM → Domains
	//     now has "Move to account", and adding a domain that exists under another
	//     account offers the move instead of failing.
	//   - Files, PHP user, document root, FTP logins and WordPress entry follow the
	//     account; DNS, SSL and mailboxes belong to the name and are unchanged. The
	//     nginx config is edited in place, so proxies, maintenance and hand-made
	//     changes stay. Any failing step puts everything back.
	//   - FTP passwords are replaced and open guest links closed, so the old
	//     account loses access. A folder already at the new account is kept aside.
	//   - Refused while an app or project service of another account uses the domain.
	// POST /api/v1/whm/domains/:id/move {"user": "..."}; platform owner only.
	// 3.1.310 — what a server move leaves outside the server
	//   * Nameserver addresses at the domain registry: after a move the registry
	//     can still hand out the old server's IP for ns1/ns2, so every domain on
	//     the panel's own nameservers loads only sometimes. No record on the
	//     server can correct it. The WHM dashboard, the transfer log and
	//     `bzpanel stale-ips` now say which names, and what to set at the registrar.
	//   * mail.<domain> at Cloudflare follows the server when the panel runs the
	//     domain's mail (it was skipped, so mail apps kept the old address).
	//   * Certificates stuck on a name that no longer exists (cname.<site>) are
	//     renewed without it, once a day or with `bzpanel renew-repair`.
	//   * nginx reloads after certbot's own renewals, so it serves the new one.
	//   * A refused Let's Encrypt check is no longer repeated six times.
	// 3.1.311 — the per-domain mail host mail.<domain> is retired
	//   * Every domain's MX already pointed at the shared mail host (Server
	//     Settings → Mail Hostname). The old mail.<domain> records, MX records that
	//     still name them, and SPF records with an old server IP are removed or
	//     corrected at Cloudflare, in PowerDNS and in the panel; so are the
	//     mail.<domain> certificates with their Postfix/Dovecot SNI entries. Only
	//     names whose every address is this server (or a former one) are touched.
	//     A copy is saved under /var/backups/bzpanel first.
	//   * Runs once a day and after Reassign IP; `bzpanel mail-host-cleanup
	//     [--apply]` lists (and removes) on demand.
	//   * No mail.<domain> certificate is issued after a site certificate any
	//     more, the hourly mail-ssl-sweep cron is removed, a transfer no longer
	//     copies mail.<domain> certificates, and the Mail Suite's Enable Mail sets
	//     the shared host instead of mail.<domain>.
	//   * Cloudflare A records of a mail host are no longer moved to the new IP
	//     (3.1.310): they are removed instead.
	// 3.1.312 — the mail host clean-up changes DNS first, then the certificates.
	//   `certbot delete` waited for the renewal timer's run, about two minutes
	//   per certificate, so on the live server the clean-up was stopped before it
	//   reached DNS, and the running renewal brought some certificates back. The
	//   files are now removed directly (after the backup), and lineages known only
	//   by their renewal config or an empty folder are found too.
	// 3.1.313 — a name that already has the right SPF loses the old one instead
	//   of getting a second copy (Cloudflare refused that, and two SPF records
	//   make SPF fail for every message). thewaapi.com and 14 subdomains had both.
	//
	// 3.1.314 — a subdomain "got no DNS": its parent domain had been added again
	//   after a server move as a zone of the panel's own, while its nameservers
	//   are at Cloudflare (in the panel's account). Records written for it stayed
	//   on this server, the old server's A record stayed live beside the new one
	//   (404 / time-outs), and the certificate request failed and was never
	//   repeated.
	//   - LinkCloudflareZone (cloudflare_adopt.go): a zone whose live nameservers
	//     are the pair of its zone in the panel's Cloudflare account is linked to
	//     it. The panel first takes over Cloudflare's records where the two
	//     differ (copy saved under /var/backups/bzpanel), so linking never changes
	//     live DNS; then the records only the panel has are sent. Runs when a
	//     domain is added without Cloudflare chosen, and once a day. Skipped: a
	//     zone in another Cloudflare account, on the panel's nameservers, or with
	//     Cloudflare turned off for the domain.
	//   - `bzpanel cf-link [<domain>] [--apply]`: the same by hand; with a linked
	//     domain it shows where the panel and Cloudflare differ.
	//   - ProjectService.IssueMissingCerts: once a day, an app domain without a
	//     certificate that now reaches this server gets one and HTTPS is turned
	//     on. Reachability is tested first with a file in the challenge folder.
	//
	// 3.1.315 — two things the first live comparison showed. The take-over from
	//   Cloudflare keeps a DKIM key the panel has (it is the key this server
	//   signs with; Cloudflare had the old server's), and skips a Cloudflare
	//   name written twice over ("menu.example.com.example.com"), which the
	//   panel would have read as "menu".
	//
	// 3.1.316 — local answers for sites that call their own address. A site on
	//   this server that calls its own API by the public name goes out through
	//   Cloudflare and back: measured 2-6 s for a call that takes 1 ms on the
	//   server (waapiapp.com home page 5-8 s). The remedy, a line in /etc/hosts,
	//   was a hand-made list that every server move lost.
	//   - WHM > Maintenance > "Local answers for self-hosted domains" (owner
	//     only). The panel checks every name nginx serves and shows which can be
	//     answered locally. A name qualifies only when: nginx here answers it
	//     over https with a certificate a strict client accepts; its public DNS
	//     is not already this server; a random test file comes back through
	//     every public address; and the front page answers with the same status
	//     over the public route and here. The owner turns each name on; nothing
	//     is ever turned on automatically, because an app that refuses to send
	//     webhooks to local addresses can no longer deliver to such a name.
	//   - Once a day the chosen names are proven again; one that no longer
	//     passes is taken out. A check that could not be completed keeps the
	//     name, for at most 7 days without a new proof. The lines /etc/hosts
	//     already had (bzpanel-loopback block) become the first choice, so the
	//     upgrade changes nothing by itself. A copy of the old file goes to
	//     /var/backups/bzpanel; the cloud-init hosts template gets the same
	//     block. `bzpanel loopback-hosts [--apply] [--add n] [--remove n]`.
	//   - The panel's own webhook/notification guard and the certificate DNS
	//     checks now use the public address of such a name. Before, a webhook to
	//     a name in that block was refused as "non-public address 127.0.0.1".
	//
	// 3.1.317 — activate Cloudflare for a domain straight from the Domains
	//   drawer. The WHM Domains detail drawer gains an "Activate Cloudflare"
	//   button for a domain still on the panel's own DNS (PowerDNS): one click
	//   finds/creates its Cloudflare zone, turns Cloudflare on for the domain,
	//   and shows the assigned Cloudflare nameservers to set at the registrar —
	//   no trip to the separate Cloudflare page. Switching back (Cloudflare →
	//   PowerDNS) was already the drawer's "Use Cloudflare" toggle.
	//   - The button only shows when Cloudflare is configured, the domain has no
	//     zone yet, and it is not a subdomain. Creating the zone changes nothing
	//     at the registrar and the site keeps resolving through PowerDNS until
	//     the nameservers are moved; the Cloudflare card is filled from the
	//     connect result so the nameservers always show even if the follow-up
	//     live delegation check fails.
	Major = 3
	Minor = 1
	Patch = 317
)

// Number returns the semantic version as "MAJOR.MINOR.PATCH". The
// Patch component auto-increments via .github/workflows/bump-version.yml
// on every code-touching push to main.
func Number() string {
	return fmt.Sprintf("%d.%d.%d", Major, Minor, Patch)
}

// Info is the JSON shape returned by GET /api/v1/version.
type Info struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Major   int    `json:"major"`
	Minor   int    `json:"minor"`
	Patch   int    `json:"patch"`
}

// Get returns the current version info. Cheap — no allocation-heavy work.
func Get() Info {
	return Info{
		Name:    Name,
		Version: Number(),
		Major:   Major,
		Minor:   Minor,
		Patch:   Patch,
	}
}
