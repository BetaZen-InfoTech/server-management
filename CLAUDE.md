# CLAUDE.md — Betazen Server Panel (WHM/cPanel Management)

## Project Overview

Betazen Server Panel is a modern, self-hosted WHM/cPanel-style server management platform by **BetaZen InfoTech**. It serves two SPAs from a single domain:

- **`/whm/*`** — platform-owner (`vendor_owner`) panel.
- **`/user-panel/*`** — vendor / team / customer panel (`vendor_admin`, `vendor_staff`, `developer`, `support`, `customer`). Formerly `/cpanel/*`; the old path still 301-redirects here for one release.

Login is strictly split: the WHM login rejects non-owners, and the User Panel login rejects `vendor_owner`. The server-side root redirect (`GET /`) sends each role to its correct surface. The API mirrors this: `/api/v1/whm/*` (owner + any staff with explicit perms) vs `/api/v1/cpanel/*` (vendors + their team + customers).

## Architecture

```
┌─────────────────────────────────────────────┐
│  Single Domain (panel.betazeninfotech.com)  │
│  ┌──────────────┐  ┌──────────────────────┐ │
│  │ /whm/*       │  │ /user-panel/*        │ │
│  │ Owner only   │  │ Vendors / team /     │ │
│  │              │  │ customers            │ │
│  └──────┬───────┘  └──────────┬───────────┘ │
│         └──────────┬──────────┘              │
│            Go Fiber API Server               │
│            (JWT + RBAC Auth)                 │
│                    │                         │
│              MongoDB 8.0+                    │
└─────────────────────────────────────────────┘
         │ mTLS (port 8443)
         ▼
┌─────────────────┐
│  Agent Daemon   │  ← runs on each managed VPS
│  (lightweight)  │
└─────────────────┘
```

## Tech Stack

| Layer       | Technology                                      |
| ----------- | ----------------------------------------------- |
| Backend     | Go 1.24 (`go.mod`), Fiber v2, MongoDB driver    |
| Frontend    | React 18, TypeScript 5, Vite 5, Tailwind CSS 3  |
| Monorepo    | Turbo 2.8.10 (npm workspaces)                   |
| State       | Zustand                                          |
| Auth        | JWT (access + refresh tokens), RBAC (6 roles); optional 2FA (TOTP) |
| Database    | MongoDB 8.0+ (local dev) / Atlas (production)   |
| Agent Comm  | mTLS on port 8443                                |
| Deploy      | **Manual** — no CI/CD in the repo (see Deployment note); single binary (prod), Docker Compose (dev) |
| PWA         | Both SPAs ship a service worker + web manifest  |

## Project Structure

```
whm-cPanel-management/
├── backend/                    # Go backend
│   ├── cmd/                    # 4 binaries — all built for linux/amd64 in prod
│   │   ├── server/             # Main API server entry (serves both SPAs)
│   │   ├── agent/              # VPS agent daemon (mTLS)
│   │   ├── seed/               # Database seeder (demo users)
│   │   └── bzpanel/            # SSH-facing admin CLI (see below)
│   ├── internal/
│   │   ├── agent/              # Agent-side logic shared by cmd/agent + bzpanel
│   │   ├── config/             # Env-based configuration
│   │   ├── database/           # MongoDB connection
│   │   ├── handlers/           # HTTP handlers (45+)
│   │   ├── middleware/         # Auth, RBAC, tenant scope, API-token, guest-auth, CORS, rate limit, audit
│   │   ├── models/             # Data models (30+)
│   │   ├── routes/             # Route definitions (whm / cpanel / agent / auth / guest / api)
│   │   └── services/           # Business logic (many; +extensive *_test.go coverage)
│   ├── pkg/                    # Shared utilities
│   │   ├── authcache/          # Auth/permission caching
│   │   ├── cloudflare/         # Cloudflare API client
│   │   ├── constants/          # Shared constants
│   │   ├── crypto/             # Secret encryption (at-rest tokens/keys)
│   │   ├── geoip/              # IP geolocation (login/audit)
│   │   ├── githubsig/          # GitHub webhook signature verify
│   │   ├── jwt/                # Token generation/validation
│   │   ├── logger/             # Zerolog setup
│   │   ├── mailer/             # Outbound panel email/notifications
│   │   ├── password/           # Bcrypt hashing
│   │   ├── response/           # Standardized API responses
│   │   ├── uaparse/            # User-agent parsing (sessions)
│   │   ├── validator/          # Request validation
│   │   └── version/            # Single source of truth for product version
│   ├── go.mod / go.sum
│   └── Dockerfile
├── frontend/                   # React monorepo (Turbo)
│   ├── apps/
│   │   ├── whm/                # WHM owner panel (React SPA, served at /whm/*)
│   │   └── cpanel/             # User Panel SPA (served at /user-panel/*; dir name is legacy)
│   ├── packages/
│   │   ├── api-client/         # Shared Axios API client
│   │   ├── types/              # Shared TypeScript types
│   │   ├── ui/                 # Shared UI components
│   │   └── tailwind-config/    # Shared Tailwind preset
│   ├── turbo.json
│   └── package.json
├── docs/                       # DEPLOYMENT sits at root; guides live here
│   ├── api/                    # API reference (served at /docs/api/)
│   ├── postman/                # Postman collection
│   ├── cloudflare-guide.md, cloudflare-integration-plan.md
│   ├── server-transfer.md, server-migration-domain-safety.md
│   └── backup-dr-gap-analysis.md, bsp-admin-console.md, server-panel-upgrade.md
├── scripts/                    # Ops: backup/restore timers, mail diag, e2e/smoke (Python)
│   ├── bzpanel-backup.{service,timer,sh}, bzpanel-restore.sh, DISASTER-RECOVERY.md
│   └── _e2e_*.py / _smoke_*.py / _diag_*.py  (dev-only test harnesses)
├── install.sh                  # One-shot VPS installer (nginx templates, systemd units)
├── DEPLOYMENT.md               # Full VPS deploy guide (⚠ auto-deploy section is stale — see below)
├── docker-compose.yml
├── Makefile
├── .env.example                # Template for environment vars
├── .env.local                  # Local dev overrides
├── .env.dev                    # Development environment
└── .env.prod                   # Production environment
```

> **No `.github/` in the repo** — there is **no GitHub Actions workflow**. Production deploy is manual (see the Deployment note under *Important Notes*).

## Common Commands

```bash
# Development
make dev                 # Start backend (Air) + frontend (Vite) concurrently
make dev-backend         # Backend only with hot-reload
make dev-frontend        # Frontend only (Turbo dev servers)

# Build
make build               # Build everything for production
make build-backend       # Go binaries: server + agent + seed + bzpanel
make build-frontend      # Frontend SPAs via Turbo (npm ci + turbo run build)

# Docker
make docker-up           # Start all services
make docker-down         # Stop all services
make docker-build        # Build images

# Quality
make lint                # golangci-lint + turbo lint
make test                # go test + turbo test

# Setup
make setup               # go mod download + npm install
make clean               # Remove all build artifacts
```

## Roles & Tenancy

Six RBAC roles (see `CreateUserRequest` in `internal/models/user.go`):

- **`vendor_owner`** — platform owner; WHM only. Bypasses every `RequirePermission` check.
- **`vendor_admin`** — tenant root (a vendor). User Panel.
- **`vendor_staff`**, **`developer`**, **`support`**, **`customer`** — created inside a tenant. User Panel.

Tenancy: every user carries a `TenantID` (equals own `_id` for tenant roots; the parent vendor's `_id` for members) and a `ParentUserID`. List queries are tenant-scoped in the service layer (`callerCtx` / `tenant_scope`) so a vendor only sees their own data. `is_super_admin` grants full **permissions** within a scope (bypasses `RequirePermission`) but **not** cross-tenant visibility. Users support soft-delete (15-day trash) and optional TOTP 2FA with recovery codes.

## Feature Surface

Broad map of what already exists (each is a handler+service pair, often with `*_test.go`). Check here before building something that may already be present:

- **Domains & DNS** — domain add/list/bulk, WHOIS cron, DNS records, bulk TTL, per-record edits.
- **Cloudflare** — centralized panel token; per-domain connect/verify, nameserver assignment, DNS sync job, 3-level proxy (orange-cloud) control (system/domain/record). See `[[cloudflare-integration]]` / `[[cloudflare-multilevel-proxy-fix]]` memory.
- **SSL** — Let's Encrypt issue/reissue, async **bulk** issuance with per-domain live progress (job-id + poll).
- **Email / Mail** — mailboxes, forwarders (+ bulk), mail suite deployment, mail diagnostics, incoming/mail logs, panel mail.
- **Deploy Software / Projects** — app presets (WordPress, Vue, etc.), project bulk ops, per-service domain link/unlink, PATs (encrypted).
- **WordPress** — install/manage.
- **Backups & Disaster Recovery** — per-account backups + whole-server DR bundles (list/download/delete); off-server backup timer (`scripts/bzpanel-backup.*`) + restore.
- **Server Migration / Transfer** — transfer tokens, panel-record rehydrate, domain-safety guards (a fragile, well-tested area — read `[[migration-domain-loss-fixes]]`).
- **Programmatic API** — `/api/v1/external/*` token-authenticated surface (scoped API tokens), webhooks (endpoints, deliveries, signature), guest links (one-time scoped login URLs).
- **Server ops** — firewall, cron, file manager, SSH keys, processes, monitoring, resources, logs, software/runtimes, maintenance tools, **terminal** (WebSocket at `/ws/`).
- **Platform** — packages, branding, public home/landing page (`home_page.enabled`), audit log, notifications, dashboard, config.

## Key Conventions

### Backend (Go)

- **Framework:** Fiber v2 — Express-style routing
- **Pattern:** Handler → Service → Database (clean separation)
- **Auth:** JWT with access (15m) + refresh (7d) tokens; token fields use `snake_case` (`access_token`, `refresh_token`)
- **Response format:** All API responses use `pkg/response` helpers for consistency
- **Config:** All config loaded from env vars via `internal/config`
- **Logging:** Zerolog (structured JSON logging)
- **Validation:** go-playground/validator with struct tags
- **Error handling:** Services return errors, handlers translate to HTTP status codes

### Frontend (React/TypeScript)

- **Routing:** React Router v6 with path-based separation (`/whm/*`, `/user-panel/*` — `/cpanel/*` redirects to the latter)
- **State:** Zustand stores (e.g., `useAuthStore`)
- **API calls:** Centralized in `packages/api-client` using Axios
- **Styling:** Tailwind CSS with dark theme support
- **Icons:** Lucide React
- **Notifications:** React Hot Toast
- **Charts:** Recharts for data visualization

### API Routes

- `POST /api/auth/login` — Login (returns `access_token`, `refresh_token`)
- `POST /api/auth/refresh` — Refresh token
- `/api/v1/whm/*` — WHM endpoints (owner + any staff with the required perm; server-level ops like software/maintenance/resources.summary stay behind `server.manage`)
- `/api/v1/cpanel/*` — User Panel endpoints — allowlisted to `vendor_admin`, `vendor_staff`, `developer`, `support`, `customer`; tenant scoping is done in the service layer via `callerCtx(role, tenantID)`
- `/api/agent/*` — Agent communication (mTLS)

### Environment Files

- `.env` — **Gitignored** — actual secrets, never commit
- `.env.example` — Template with placeholder values (committed)
- `.env.local` — Local dev overrides (committed, no secrets)
- `.env.dev` — Development environment config (committed, no secrets)
- `.env.prod` — Production environment config (committed, no secrets)

## Important Notes

- Token field names use **snake_case** (`access_token`, not `accessToken`) — this was a critical bug fix
- Frontend apps are at `/whm` and `/user-panel` paths (`/cpanel` 301-redirects to `/user-panel`). The Go server serves both SPAs.
- Email is **globally unique** across every vendor, their team, and all customer accounts — enforced case-insensitively at the service layer plus a unique MongoDB index. Don't weaken this per-tenant; tenant identity is separate from email identity.
- Agent communication uses mTLS on port 8443 — never expose this publicly
- MongoDB auth uses `authSource=admin` — connection strings must include this
- Prod binaries are Linux (`GOOS=linux GOARCH=amd64`) even though dev is on Windows
- `frontend/package-lock.json` is committed for reproducible builds
- **Deployment is MANUAL — there is NO CI/CD.** `git push` to `main` does **not** deploy. Production (VPS `187.127.172.193`, `/opt/serverpanel/`) is updated by SSHing in and running `/opt/serverpanel/scripts/deploy.sh` (git pull → `go build` the 4 binaries → `npm ci && turbo build` → `systemctl restart serverpanel`). The "GitHub Actions auto-deploy" section of `DEPLOYMENT.md` is **aspirational/stale** — no `.github/` exists. See `[[deploy-mechanics]]` memory.
- **Stale-UI footgun:** each SPA is served from a **gitignored `dist/`** on disk. A binary-only redeploy leaves the old UI in place — a change that touches the frontend needs a **full** `turbo build` on the VPS, not just a new `server` binary. See `[[deploy-frontend-dist]]` memory.
- **`bzpanel` CLI** (`cmd/bzpanel`, installed at `/opt/serverpanel/bin/bzpanel`, symlinked to `/usr/local/bin/bzpanel`) is the SSH-facing admin console: `info`, `admin-email`, `admin-password`, `domain`, `ssl`, `restart`, `status`. It reuses the panel's `.env`/Mongo config and rewrites nginx from the same templates as `install.sh`.
- nginx app vhosts must set `client_max_body_size 0` (unlimited) — the default 1 MB caps uploads at 413. See `[[nginx-upload-limit]]` memory.
- **Version** lives ONLY in `backend/pkg/version/version.go` (`Major`/`Minor`/`Patch`, currently on the `3.1.x` line — `3.1.211` as of this writing). Frontend `package.json` versions are placeholder `0.0.0` — do NOT treat them as app-version refs. Add a changelog comment block above the `Major =` line for each release (the file is a large accumulated changelog — append, don't rewrite).
- **Local build/test note:** the local Go toolchain here is `windows/386`, so a plain `go build ./cmd/server` fails on the (correct) 10 GB `BodyLimit` int literal — build/test with `GOOS=linux GOARCH=amd64` (the deploy target). On a loaded machine add `-buildvcs=false` (Go's git-stamping subprocess can be killed → `error 0xc000026b`).

## Project Maintenance & Release Rule

Follow this for every update / dependency-, package-, framework-, or config-upgrade / maintenance task.

1. **Complete all updates/upgrades first.** Finish every code change, dependency update, migration, config change, and compatibility fix. Run the relevant tests, builds, lint, and type checks. **Do NOT bump the version while the work is still incomplete.**
2. **After everything passes:** determine the appropriate new version, bump it in `backend/pkg/version/version.go` (+ a changelog comment), update any other genuine version references consistently, then run the final verification again.
3. **Git — always use `main`:** review all changed files, commit the complete verified changes with a clear message ending in `(vMAJOR.MINOR.PATCH)`, and push directly to `main`. Never push incomplete, unverified, or failing work — if a check fails, fix it before committing. Do not fold unrelated pre-existing working-tree edits into the commit.

**Mandatory order:** complete updates → run tests/checks → bump version → verify final version → commit → push to `main`. Never bump or push before the update work has successfully finished.
