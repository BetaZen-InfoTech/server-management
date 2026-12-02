// Package routes — api_routes.go wires three things:
//
//  1. /api/v1/whm/developer/* and /api/v1/cpanel/developer/* — the
//     JWT-authenticated surface for managing API tokens and webhooks. Lives
//     under the existing whm/cpanel groups so it inherits Auth, InjectScope,
//     RateLimiter, and AuditLogger from the parent.
//
//  2. /api/v1/external/* — the token-authenticated programmatic surface used
//     by API-token bearers. Each endpoint declares the scope it needs via
//     middleware.RequireTokenScope.
//
// Both surfaces reuse the panel's existing services so behaviour and tenant
// scoping stay identical between human and programmatic access.
package routes

import (
	"github.com/betazeninfotech/whm-cpanel-management/internal/config"
	"github.com/betazeninfotech/whm-cpanel-management/internal/handlers"
	"github.com/betazeninfotech/whm-cpanel-management/internal/middleware"
	"github.com/betazeninfotech/whm-cpanel-management/internal/services"
	"github.com/gofiber/fiber/v2"
	"go.mongodb.org/mongo-driver/mongo"
)

// DeveloperHandlers is the small handler bundle for the Developer page.
type DeveloperHandlers struct {
	APIToken     *handlers.APITokenHandler
	WebhookEP    *handlers.WebhookEndpointHandler
	Programmatic *handlers.ProgrammaticHandler
}

// RegisterDeveloperRoutes wires the JWT-authenticated developer-management
// surface onto the parent group. Both WHM and cPanel routes get an identical
// set of endpoints; tenant scoping in the services keeps vendor visibility
// limited to their own rows.
func RegisterDeveloperRoutes(parent fiber.Router, h *DeveloperHandlers) {
	dev := parent.Group("/developer")

	tokens := dev.Group("/tokens")
	tokens.Get("/scopes", h.APIToken.Scopes)
	tokens.Get("/", h.APIToken.List)
	tokens.Post("/", h.APIToken.Create)
	tokens.Post("/:id/rotate", h.APIToken.Rotate)
	// 3.1.94 — edit a token's scope set in place. Same RBAC gate as
	// Create so an operator can't grant a scope they don't hold.
	// Bearer string stays valid; only the authorization grant changes.
	tokens.Patch("/:id/scopes", h.APIToken.UpdateScopes)
	tokens.Delete("/:id", h.APIToken.Revoke)
	// Hard delete — permanently removes the token row (Revoke only flips status).
	// Distinct path so DELETE /:id stays the soft-revoke the API already documents.
	tokens.Delete("/:id/permanent", h.APIToken.Delete)

	webhooks := dev.Group("/webhooks")
	webhooks.Get("/events", h.WebhookEP.Events)
	webhooks.Get("/deliveries", h.WebhookEP.Deliveries)
	webhooks.Get("/", h.WebhookEP.List)
	webhooks.Post("/", h.WebhookEP.Create)
	webhooks.Patch("/:id", h.WebhookEP.Update)
	webhooks.Delete("/:id", h.WebhookEP.Delete)
	webhooks.Post("/:id/rotate", h.WebhookEP.Rotate)
	webhooks.Post("/:id/test", h.WebhookEP.TestFire)
}

// RegisterProgrammaticAPI wires the /api/v1/external/* token-authenticated
// surface. Each endpoint requires an API token whose scope set covers the
// operation. Rate limit defaults to 600/min (cfg.RateLimitWHM is reused so
// operators have a single dial to turn).
func RegisterProgrammaticAPI(app *fiber.App, cfg *config.Config, db *mongo.Database, tokens *services.APITokenService, h *DeveloperHandlers) {
	root := app.Group("/api/v1/external",
		middleware.APITokenAuth(tokens),
		middleware.APITokenRateLimit(cfg.RateLimitWHM),
	)

	// Domains
	domains := root.Group("/domains")
	domains.Get("/", middleware.RequireTokenScope("domain:read"), h.Programmatic.ListDomains)
	domains.Post("/", middleware.RequireTokenScope("domain:write"), h.Programmatic.CreateDomain)

	// DNS — list and manage a domain's zone records. RequireDomainOwnership
	// gates the whole group (per-domain), matching SSL/Email; the service layer
	// re-checks ownership too. This is what lets an integrator create a
	// cname.<domain> alias record via the API so a later SSL issue covers it.
	dns := root.Group("/dns/:domain", middleware.RequireDomainOwnership(db, "domain"))
	dns.Get("/", middleware.RequireTokenScope("dns:read"), h.Programmatic.ListDNSRecords)
	dns.Post("/", middleware.RequireTokenScope("dns:write"), h.Programmatic.CreateDNSRecord)
	dns.Delete("/records/:id", middleware.RequireTokenScope("dns:write"), h.Programmatic.DeleteDNSRecord)

	// Guest links — mint a one-time, 30-minute, browser-locked login URL
	// scoped to a single domain (email + restricted DNS for main domains,
	// email-only for subdomains). The end-user is redirected to the returned
	// URL; no panel account is involved.
	root.Post("/guest-links", middleware.RequireTokenScope("guest:create"), h.Programmatic.MintGuestLink)

	// SSL — keyed by domain. RequireDomainOwnership gates the whole group so a
	// tenant-scoped token can only issue/force SSL on its OWN domains (no-op for
	// a platform-owner token).
	ssl := root.Group("/ssl/:domain", middleware.RequireDomainOwnership(db, "domain"))
	ssl.Post("/issue", middleware.RequireTokenScope("ssl:write"), h.Programmatic.IssueSSL)
	ssl.Post("/force", middleware.RequireTokenScope("ssl:write"), h.Programmatic.ForceSSL)

	// Email under each domain. The :domain segment scopes per-domain
	// operations and lets the API consumer omit "@<domain>" when posting
	// a mailbox short name. RequireDomainOwnership gates the ENTIRE group so
	// every mailbox/forwarder operation is confined to the caller's own domains
	// — closing the cross-tenant IDOR (RequireTokenScope alone only proves the
	// token holds the scope, not that it owns :domain).
	email := root.Group("/email/:domain", middleware.RequireDomainOwnership(db, "domain"))
	email.Get("/mailboxes", middleware.RequireTokenScope("email:read"), h.Programmatic.ListMailboxes)
	email.Post("/mailboxes", middleware.RequireTokenScope("email:write"), h.Programmatic.CreateMailbox)
	email.Get("/mailboxes/:addr/stats", middleware.RequireTokenScope("email:read"), h.Programmatic.GetMailboxStats)
	email.Delete("/mailboxes/:addr", middleware.RequireTokenScope("email:write"), h.Programmatic.DeleteMailbox)
	email.Post("/mailboxes/:addr/webmail-link", middleware.RequireTokenScope("email:webmail"), h.Programmatic.WebmailLink)
	// Password rotation. Distinct from email:write because creating new
	// mailboxes (provisioning flow) and rotating existing ones (account-
	// recovery flow) are usually held by different service accounts —
	// granting one shouldn't grant the other.
	email.Post("/mailboxes/:addr/password", middleware.RequireTokenScope("email:password"), h.Programmatic.ResetMailboxPassword)
	email.Get("/forwarders", middleware.RequireTokenScope("email:read"), h.Programmatic.ListForwarders)
	email.Post("/forwarders", middleware.RequireTokenScope("email:write"), h.Programmatic.CreateForwarder)
	email.Delete("/forwarders/:id", middleware.RequireTokenScope("email:write"), h.Programmatic.DeleteForwarder)
	// Enable mail on a domain (the post-create action for a web-only subdomain).
	email.Post("/enable-mail", middleware.RequireTokenScope("email:write"), h.Programmatic.EnableMail)
	// Mail DNS setup — the MX/SPF/DKIM/DMARC records to publish wherever this
	// domain's DNS is managed, plus IMAP/SMTP client settings. Read-only.
	email.Get("/dns-setup", middleware.RequireTokenScope("email:read"), h.Programmatic.MailDNSSetup)

	// Bulk enable mail across many of the caller's domains in one call (body:
	// {"domains":[...]}). Registered at the root — not under /email/:domain —
	// because it addresses many domains; ownership is enforced per domain in the
	// service. Scope email:write, same as single enable-mail.
	root.Post("/email/bulk-enable-mail", middleware.RequireTokenScope("email:write"), h.Programmatic.BulkEnableMail)

	// Cloudflare under each domain. Same per-domain ownership gate as SSL /
	// Email. Lets a reseller integration, after adding a domain, connect it to
	// the panel's Cloudflare account and GET the assigned nameservers to hand
	// back to the customer for their registrar. Uses the panel owner's
	// centralized Cloudflare token; no-op with a clear error when Cloudflare
	// isn't enabled on the panel.
	cf := root.Group("/cloudflare/:domain", middleware.RequireDomainOwnership(db, "domain"))
	cf.Get("/", middleware.RequireTokenScope("cloudflare:read"), h.Programmatic.CloudflareStatus)
	cf.Get("/nameservers", middleware.RequireTokenScope("cloudflare:read"), h.Programmatic.CloudflareNameservers)
	cf.Get("/nameserver-status", middleware.RequireTokenScope("cloudflare:read"), h.Programmatic.CloudflareNameserverStatus)
	cf.Post("/connect", middleware.RequireTokenScope("cloudflare:write"), h.Programmatic.CloudflareConnect)
	cf.Post("/verify", middleware.RequireTokenScope("cloudflare:write"), h.Programmatic.CloudflareVerify)

	// Deploy Software — flat service inventory + per-service domain
	// link/unlink. The /services list is the "give me everything you
	// run" endpoint integrators ask for first; per-service ops use
	// the per-id sub-group below.
	root.Get("/deploy/services",
		middleware.RequireTokenScope("deploy:read"),
		h.Programmatic.ListServices)

	deploy := root.Group("/deploy/projects/:id/services/:svc")
	deploy.Post("/link-domain", middleware.RequireTokenScope("deploy:link"), h.Programmatic.LinkDomain)
	deploy.Delete("/link-domain/:domain", middleware.RequireTokenScope("deploy:link"), h.Programmatic.UnlinkDomain)
}
