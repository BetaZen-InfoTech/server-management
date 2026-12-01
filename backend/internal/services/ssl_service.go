package services

import (
	"context"
	"fmt"
	"math"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type SSLService struct {
	db       *mongo.Database
	notifier *NotifierService
	serverIP string // this server's public IP, for the issuance DNS pre-flight
}

func NewSSLService(db *mongo.Database) *SSLService {
	return &SSLService{db: db}
}

// SetServerIP wires this server's public IP (from config) so the issuance
// pre-flight can tell "domain points at us" from "domain points elsewhere".
// Called from main.go after construction; empty is tolerated (the pre-flight
// then only checks that the domain resolves publicly at all).
func (s *SSLService) SetServerIP(ip string) { s.serverIP = strings.TrimSpace(ip) }

// SetNotifier wires the shared NotifierService so Issue + Renew can
// email the owning vendor on success / failure. Called from main.go
// after NotifierService is constructed. Leaving it nil is safe — the
// service simply doesn't send.
func (s *SSLService) SetNotifier(n *NotifierService) { s.notifier = n }

func (s *SSLService) List(ctx context.Context) ([]models.SSLCertificate, error) {
	col := s.db.Collection(database.ColSSLCerts)
	filter := bson.M{}
	if scope := GetCallerScope(ctx); scope != nil {
		filter = scope.ApplyDomainScope(ctx, s.db, "domain", filter)
	}
	cursor, err := col.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "domain", Value: 1}}))
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)

	var certs []models.SSLCertificate
	if err := cursor.All(ctx, &certs); err != nil {
		return nil, err
	}

	// Compute days remaining dynamically
	now := time.Now()
	for i := range certs {
		if certs[i].ExpiresAt != nil {
			days := int(math.Ceil(certs[i].ExpiresAt.Sub(now).Hours() / 24))
			if days < 0 {
				days = 0
			}
			certs[i].DaysRemaining = days
		}
	}

	if certs == nil {
		certs = []models.SSLCertificate{}
	}
	return certs, nil
}

func (s *SSLService) GetByDomain(ctx context.Context, domain string) (*models.SSLCertificate, error) {
	// Tenant gate: every per-cert op (Renew, Revoke, ForceSSL, Delete,
	// plus cpanel Get) funnels through here, so one AssertOwnsDomain
	// is enough to stop a vendor reading or mutating another tenant's
	// certs by guessing the domain name. Matches the pattern on
	// database_service and the new wordpress_service id lookups.
	if scope := GetCallerScope(ctx); scope != nil {
		if err := scope.AssertOwnsDomain(ctx, s.db, domain); err != nil {
			return nil, fmt.Errorf("SSL certificate not found")
		}
	}
	col := s.db.Collection(database.ColSSLCerts)
	var cert models.SSLCertificate
	if err := col.FindOne(ctx, bson.M{"domain": domain}).Decode(&cert); err != nil {
		return nil, err
	}
	if cert.ExpiresAt != nil {
		days := int(math.Ceil(cert.ExpiresAt.Sub(time.Now()).Hours() / 24))
		if days < 0 {
			days = 0
		}
		cert.DaysRemaining = days
	}
	return &cert, nil
}

// friendlyCertbotError unwraps certbot's multi-line stderr into the
// short, actionable message an operator actually needs. The stock
// wrapping looks like:
//
//	certbot failed: command failed: exit status 1: Saving debug log …
//	An unexpected error occurred:
//	too many failed authorizations (5) for "foo.tld" in the last 1h0m0s,
//	retry after 2026-04-20 20:06:33 UTC: see …
//
// We surface only the "too many failed authorizations … retry after …"
// line (plus a couple of other well-known LE failure modes) so the UI
// toast stays readable. On anything we don't recognise, we return the
// original error so we don't hide unknown failures.
func friendlyCertbotError(err error) error {
	if err == nil {
		return nil
	}
	msg := err.Error()

	// Rate limit — failed authorizations per hostname per account per hour.
	if m := reRateLimitFailedAuth.FindStringSubmatch(msg); len(m) >= 3 {
		return fmt.Errorf("Let's Encrypt rate limit: too many failed attempts for %q in the last hour — retry after %s UTC", m[1], m[2])
	}
	// Rate limit — duplicate certs per registered domain (5 / week).
	if strings.Contains(msg, "too many certificates") && strings.Contains(msg, "exact set of domains") {
		return fmt.Errorf("Let's Encrypt rate limit: too many duplicate certificates issued for this domain in the last 7 days — wait or revoke an existing cert before retrying")
	}
	// CAA recheck timed out — Let's Encrypt's multi-perspective validators could
	// not get a CAA answer from the domain's nameservers in time. This is a
	// TRANSIENT reachability hiccup (common on self-hosted single-IP nameservers
	// under a burst of renewals), not a misconfiguration: retrying usually
	// succeeds. Surface it as retryable so the operator doesn't chase a non-bug.
	if strings.Contains(msg, "CAA") && (strings.Contains(msg, "timed out") || strings.Contains(msg, "DNS problem")) {
		return fmt.Errorf("Let's Encrypt's CAA check timed out reaching this domain's nameservers (transient) — retry issuance; if it persists for one zone, that zone's nameservers are intermittently unreachable from Let's Encrypt")
	}
	// DNS / challenge reachability.
	if strings.Contains(msg, "DNS problem") || strings.Contains(msg, "NXDOMAIN") {
		return fmt.Errorf("DNS lookup failed for the domain — verify its A record points to this server and has propagated")
	}
	if strings.Contains(msg, "Connection refused") || strings.Contains(msg, "Timeout during connect") {
		return fmt.Errorf("Let's Encrypt could not reach this server on port 80 — check firewall / that the domain's A record resolves here")
	}
	if strings.Contains(msg, "unauthorized") || strings.Contains(msg, "Invalid response") {
		return fmt.Errorf("ACME challenge failed — nginx served the wrong content at /.well-known/acme-challenge/. Re-issue after confirming /var/www/certbot is reachable through the vhost")
	}
	// Fall through: short-form the certbot exit-status preamble but keep
	// the core message so we never fully hide unknown failures.
	short := msg
	if i := strings.Index(short, "An unexpected error occurred:"); i >= 0 {
		short = strings.TrimSpace(short[i+len("An unexpected error occurred:"):])
	}
	// Strip the "see logfile / community" boilerplate.
	for _, cut := range []string{"\nAsk for help", "\nSee the logfile", "\nsee https://"} {
		if i := strings.Index(short, cut); i >= 0 {
			short = short[:i]
		}
	}
	short = strings.TrimSpace(short)
	if short == "" {
		return err
	}
	return fmt.Errorf("certbot failed: %s", short)
}

// reRateLimitFailedAuth captures the hostname + retry-after timestamp
// from Let's Encrypt's "too many failed authorizations" error so the
// friendly message can echo them back without the surrounding stack.
var reRateLimitFailedAuth = regexp.MustCompile(`too many failed authorizations \(\d+\) for "([^"]+)".*?retry after ([0-9\-: ]+) UTC`)

// isRateLimited reports whether a certbot error is a Let's Encrypt rate-limit
// (failed-authorizations-per-hour, duplicate-cert-per-week, or the generic
// rateLimited ACME error). These must NEVER be retried — another attempt only
// adds to the failure count and extends the cooldown.
func isRateLimited(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "rateLimited") ||
		strings.Contains(m, "too many failed authorizations") ||
		strings.Contains(m, "too many certificates")
}

// isTransientValidationTimeout reports whether a certbot error is a transient
// DNS/CAA reachability timeout from Let's Encrypt's multi-perspective
// validators — the hiccup a single-IP self-hosted nameserver occasionally
// produces under load ("query timed out looking up A for ..."). These are
// worth one retry; a persistent misconfiguration (NXDOMAIN, wrong content,
// connection refused) is not.
func isTransientValidationTimeout(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	if strings.Contains(m, "query timed out") {
		return true
	}
	if strings.Contains(m, "timed out") && (strings.Contains(m, "DNS problem") || strings.Contains(m, "CAA")) {
		return true
	}
	return false
}

// publicDNSResolver resolves through public recursors (Cloudflare, then
// Google) so the issuance pre-flight reflects what Let's Encrypt's validators
// see from the outside — not what this box's own authoritative server answers
// for itself (which always succeeds locally and hides propagation gaps).
func publicDNSResolver() *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: 4 * time.Second}
			if c, err := d.DialContext(ctx, network, "1.1.1.1:53"); err == nil {
				return c, nil
			}
			return d.DialContext(ctx, network, "8.8.8.8:53")
		},
	}
}

// preflightDNS reports, from a public resolver's perspective, whether `domain`
// resolves at all and whether it resolves to THIS server's IP.
//
// It RETRIES the lookup a few times before declaring the domain unresolvable,
// because the panel's own authoritative nameserver (ns1/ns2.<panel>, PowerDNS)
// runs on a single IP, and a public recursor (1.1.1.1 / 8.8.8.8) intermittently
// times out querying it ("query timed out"). Without the retry, one transient
// timeout made issuance abort with "DNS not ready" even though the record is
// present and the site answers on :80 — the exact "SSL won't issue" symptom on
// panel-DNS-hosted domains. A single attempt only reflects one unlucky instant;
// three spread-out attempts reflect whether the record is actually reachable.
func (s *SSLService) preflightDNS(ctx context.Context, domain string) (resolvesPublicly, pointsHere bool) {
	const attempts = 3
	for i := 0; i < attempts; i++ {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		addrs, err := publicDNSResolver().LookupHost(cctx, domain)
		cancel()
		if err == nil && len(addrs) > 0 {
			if s.serverIP != "" {
				for _, a := range addrs {
					if a == s.serverIP {
						return true, true
					}
				}
			}
			return true, false
		}
		if ctx.Err() != nil {
			break // caller cancelled / deadline hit — stop retrying
		}
		if i < attempts-1 {
			time.Sleep(2 * time.Second)
		}
	}
	return false, false
}

// issueWithResilience runs a certbot issuance with two guards that together
// prevent the Let's Encrypt rate-limit cascade we root-caused in prod (4085
// failed validations over 5 days, which then rate-limited the whole account):
//
//  1. Pre-flight — if the domain doesn't resolve from a PUBLIC resolver, skip
//     certbot entirely. Running it anyway would just fail and burn one of LE's
//     5-failed-authorizations-per-hostname-per-hour slots for nothing.
//
//  2. Bounded retry — LE validates from several network vantage points, and a
//     single-IP self-hosted nameserver occasionally has one probe time out
//     ("query timed out looking up A"). That's transient, so when the domain
//     genuinely points at us we retry ONCE after a short pause. We never retry
//     a rate-limit (that digs the hole deeper) and never retry a domain that
//     doesn't resolve here (the failure isn't transient — it's config).
//
//  3. Apex-only fallback — when we auto-added best-effort www/cname aliases
//     (autoAliases) and the order still failed on anything OTHER than a rate
//     limit, we strip those aliases (via stripAliases, which mutates the SAN
//     set the run closure reads) and try ONCE more with the apex alone. An
//     atomic certbot order fails as a unit, so a single flaky alias must not be
//     allowed to deny the apex its cert. We skip this on a rate-limit because
//     another attempt only deepens the cooldown.
func (s *SSLService) issueWithResilience(ctx context.Context, domain string, autoAliases []string, stripAliases func(), run func() error) error {
	resolvesPublicly, pointsHere := s.preflightDNS(ctx, domain)
	if !resolvesPublicly {
		return fmt.Errorf("DNS not ready for %s — it does not resolve from public resolvers yet (A record missing or not propagated). Skipped to preserve the Let's Encrypt rate limit; retry once DNS propagates", domain)
	}

	err := run()
	if err == nil {
		return nil
	}

	if pointsHere && isTransientValidationTimeout(err) && !isRateLimited(err) {
		time.Sleep(12 * time.Second)
		if err2 := run(); err2 == nil {
			return nil
		} else {
			err = err2 // fall through to the apex-only fallback with the latest raw error
		}
	}

	// A best-effort alias (www./cname.) must never block the apex cert. If one
	// was auto-added and the failure isn't a rate-limit, drop the aliases and
	// retry apex-only — the apex already preflighted as pointing here, so it
	// validates on its own even when www is intermittently unreachable from
	// Let's Encrypt's remote validators.
	if len(autoAliases) > 0 && stripAliases != nil && !isRateLimited(err) {
		stripAliases()
		if err2 := run(); err2 == nil {
			return nil
		} else {
			return friendlyCertbotError(err2)
		}
	}
	return friendlyCertbotError(err)
}

// resolveCertEmail picks the ACME registration email for a Let's
// Encrypt cert, in priority order:
//
//  1. caller's explicit override (req.Email — kept for API back-compat
//     and for the rare operator who wants to pin a specific address).
//  2. the owning vendor's registered email — looked up via the same
//     LookupVendorEmailForUsername walk the notifier uses, so a
//     bulk-issue across multiple tenants gets each cert registered
//     under its own vendor's address (the operator never has to
//     juggle a shared email field in the UI).
//  3. last-resort `admin@<domain>` so certbot always has *something*
//     and we don't fail the deploy on a missing email.
//
// Why fan out per-domain instead of a single batch email: Let's
// Encrypt ties expiry-warning notifications + account history to
// the registered email, so the right vendor seeing renewal nags
// for their own domain matters. A shared admin@panel.example.com
// would miss that.
func (s *SSLService) resolveCertEmail(ctx context.Context, domain, override string) string {
	if e := strings.TrimSpace(override); e != "" {
		return e
	}
	if d, err := s.lookupDomain(ctx, domain); err == nil && d != nil && d.User != "" {
		if email, _ := LookupVendorEmailForUsername(ctx, s.db, d.User); email != "" {
			return email
		}
	}
	return "admin@" + domain
}

func (s *SSLService) IssueLetsEncrypt(ctx context.Context, req *models.IssueLetsEncryptRequest) (*models.SSLCertificate, error) {
	// Resolve the ACME email up-front so legacy code paths (req.Email
	// passed by an old API client) still work, but new bulk callers
	// can leave it blank and we'll auto-derive per-domain.
	email := s.resolveCertEmail(ctx, req.Domain, req.Email)

	// Always cover www.<domain> (and cname.<domain>) when they point at this
	// server, so a freshly issued cert serves https://www.<domain> out of the
	// box. This was the #1 "www doesn't load" cause: the nginx vhost already
	// lists www in server_name, but a cert with ONLY the apex SAN makes the www
	// 443 handshake fail with a principal mismatch (seen live on konsultkaro.com
	// — apex worked, www got the wrong-principal error). Done centrally so every
	// issue path (fresh, reissue, reuse-check) benefits. Aliases that don't
	// resolve to this server are omitted (no whole-cert failure when www isn't
	// configured, and CF-proxied names are left to the CF SSL path).
	autoAliases := s.ensureWWWAliases(ctx, req)

	// Three certbot-invocation paths, picked by the (Reissue, cert-exists)
	// pair:
	//
	//   Reissue=true                       → IssueLetsEncryptForced —
	//                                         certonly --force-renewal,
	//                                         always mints a new cert
	//                                         even if one exists on disk
	//                                         (operator clicked "Issue /
	//                                         Reissue Certificate" or hit
	//                                         POST /ssl/:domain/reissue).
	//
	//   Reissue=false, cert exists         → skip certbot entirely; just
	//                                         refresh the Mongo metadata
	//                                         + nginx vhost. Saves a
	//                                         round-trip AND avoids
	//                                         burning a Let's Encrypt
	//                                         rate-limit slot (5 dup
	//                                         certs / week per registered
	//                                         domain). This is the
	//                                         pre-3.x.x default.
	//
	//   Reissue=false, no cert             → IssueLetsEncrypt — fresh
	//                                         issuance, the regular
	//                                         "Issue Certificate" path.
	//
	// Wildcards always go through the agent function since the Mongo
	// short-circuit is checked against the on-disk LE live/<domain>/
	// directory which doesn't exist for wildcard apex names.
	// Decide whether we actually need to invoke certbot. Reissue always
	// does; a non-wildcard domain whose on-disk cert already covers every
	// requested SAN reuses that cert (saves an LE rate-limit slot) and falls
	// through to the DB upsert + vhost upgrade below.
	runCertbot := func() error {
		if req.Reissue {
			return agent.IssueLetsEncryptForced(ctx, req.Domain, email, req.AdditionalDomains, req.Wildcard)
		}
		return agent.IssueLetsEncrypt(ctx, req.Domain, email, req.AdditionalDomains, req.Wildcard)
	}
	reuseExisting := !req.Reissue && !req.Wildcard &&
		agent.LetsEncryptCertExists(req.Domain) &&
		certCoversAll(req.Domain, append([]string{req.Domain}, req.AdditionalDomains...))
	if !reuseExisting {
		// stripAliases drops the auto-added best-effort www/cname SANs so the
		// apex-only fallback inside issueWithResilience can retry without them.
		// runCertbot reads req.AdditionalDomains at call time, so mutating it
		// here is what the re-run picks up.
		stripAliases := func() {
			req.AdditionalDomains = removeHosts(req.AdditionalDomains, autoAliases)
		}
		if err := s.issueWithResilience(ctx, req.Domain, autoAliases, stripAliases, runCertbot); err != nil {
			return nil, err // already friendlied inside
		}
	}

	// Parse certificate info
	issuedAt, expiresAt, issuer, serial := parseCertbotInfo(ctx, req.Domain)

	now := time.Now()
	domains := []string{req.Domain}
	domains = append(domains, req.AdditionalDomains...)

	cert := models.SSLCertificate{
		Domain:    req.Domain,
		Issuer:    issuer,
		Type:      "letsencrypt",
		Domains:   domains,
		IssuedAt:  issuedAt,
		ExpiresAt: expiresAt,
		AutoRenew: true,
		Wildcard:  req.Wildcard,
		KeyType:   "RSA",
		CertPath:  fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", req.Domain),
		KeyPath:   fmt.Sprintf("/etc/letsencrypt/live/%s/privkey.pem", req.Domain),
		SerialNumber: serial,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if expiresAt != nil {
		cert.DaysRemaining = int(math.Ceil(expiresAt.Sub(now).Hours() / 24))
	}

	// Upsert (not InsertOne) — the unique index on `domain` would
	// reject a reissue's second InsertOne with E11000. $setOnInsert
	// pins created_at to the FIRST issuance; subsequent reissues get
	// updated_at refreshed (it's in setFields below) but inherit the
	// original creation timestamp so the operator's "this cert has
	// been around since X" mental model stays accurate.
	col := s.db.Collection(database.ColSSLCerts)
	setFields := bson.M{
		"domain":         cert.Domain,
		"issuer":         cert.Issuer,
		"type":           cert.Type,
		"domains":        cert.Domains,
		"issued_at":      cert.IssuedAt,
		"expires_at":     cert.ExpiresAt,
		"days_remaining": cert.DaysRemaining,
		"auto_renew":     cert.AutoRenew,
		"wildcard":       cert.Wildcard,
		"key_type":       cert.KeyType,
		"serial_number":  cert.SerialNumber,
		"cert_path":      cert.CertPath,
		"key_path":       cert.KeyPath,
		"updated_at":     now,
	}
	if _, err := col.UpdateOne(ctx,
		bson.M{"domain": req.Domain},
		bson.M{"$set": setFields, "$setOnInsert": bson.M{"created_at": now}},
		options.Update().SetUpsert(true),
	); err != nil {
		return nil, err
	}
	// Re-read to get the document's _id (whether freshly inserted or
	// existing) — InsertedID isn't reliably populated on UpdateOne.
	if err := col.FindOne(ctx, bson.M{"domain": req.Domain}).Decode(&cert); err != nil {
		return nil, err
	}

	// Update domain ssl_active
	s.db.Collection(database.ColDomains).UpdateOne(ctx, bson.M{"domain": req.Domain}, bson.M{
		"$set": bson.M{"ssl_active": true, "ssl_expires": expiresAt, "updated_at": now},
	})

	// Upgrade nginx config to include HTTPS (443) block. Four shapes a
	// domain can take: (1) a deployed app — recreate the static or
	// reverse-proxy SSL vhost so its 443 block matches the app's served
	// dir / port; (2) a Deploy-Software project_service — reverse-proxy
	// SSL to the project's upstream port; (3) a regular file-based
	// domain — PHP-FPM SSL via CreateVhostWithSSL; (4) neither — leave
	// nginx alone and let the operator reload manually.
	//
	// Case (2) was missing originally: lookupAppByDomain returns nil for
	// project-backed domains, so the code fell through to (3) and wrote
	// a PHP-FPM SSL vhost rooted at /home/<user>/domains/<domain>/
	// public_html — serving the "Welcome" placeholder over HTTPS and
	// ignoring the project's upstream. After issuing SSL, the operator's
	// Deploy Software project "switched to normal website." Delete-SSL
	// then rebuilt the HTTP-only reverse-proxy and the project came
	// back — exactly the symptom reported.
	if app, err := s.lookupAppByDomain(ctx, req.Domain); err == nil && app != nil {
		isStatic := app.AppType == "static"
		var upgradeErr error
		if isStatic {
			servedDir := app.InstallPath
			if app.Framework != "" {
				if p, ok := lookupPreset(app.Framework); ok && p.StaticDir != "" {
					servedDir = filepath.Join(app.InstallPath, p.StaticDir)
				}
			}
			upgradeErr = agent.CreateStaticVhostWithSSL(ctx, req.Domain, servedDir, cert.CertPath, cert.KeyPath)
		} else if app.Port > 0 {
			upgradeErr = agent.CreateReverseProxyWithSSL(ctx, &agent.VhostConfig{
				Domain:   req.Domain,
				Port:     app.Port,
				CertPath: cert.CertPath,
				KeyPath:  cert.KeyPath,
			})
		}
		if upgradeErr != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to upgrade app vhost to SSL for %s: %v\n", req.Domain, upgradeErr)
		}
	} else if applyAttachedProxyVhost(ctx, s.db, req.Domain, true, cert.CertPath, cert.KeyPath) {
		// Durable attached domain (Domain.proxy_service_id set) — its own
		// reverse-proxy SSL vhost was just rebuilt from the stored port.
		// This is the case that used to fall through to lookupProjectService
		// and then vanish once the alias was dropped.
	} else if svc, err := s.lookupProjectServiceByDomain(ctx, req.Domain); err == nil && svc != nil && svc.Port > 0 {
		// Legacy alias match: build the proxy SSL vhost AND self-heal the
		// durable link so the next SSL touch (and migration/restore) takes
		// the fast, alias-independent path above.
		stampDomainProxy(ctx, s.db, req.Domain, svc.ID, svc.Port)
		if err := agent.CreateReverseProxyWithSSL(ctx, &agent.VhostConfig{
			Domain:   req.Domain,
			Port:     svc.Port,
			CertPath: cert.CertPath,
			KeyPath:  cert.KeyPath,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to upgrade project-service vhost to SSL for %s: %v\n", req.Domain, err)
		}
	} else if domain, err := s.lookupDomain(ctx, req.Domain); err == nil {
		vhostCfg := &agent.VhostConfig{
			Domain:     domain.Domain,
			User:       domain.User,
			PHPVersion: domain.PHPVersion,
			CertPath:   cert.CertPath,
			KeyPath:    cert.KeyPath,
		}
		if err := agent.CreateVhostWithSSL(ctx, vhostCfg); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to upgrade nginx to SSL for %s: %v\n", req.Domain, err)
		}
		// Update WordPress installations to use HTTPS
		s.updateWordPressURLs(ctx, domain.Domain, "https")
	}

	// SSL is live — tell the owning vendor. This covers both first
	// issue (manually from WHM SSL page + auto-issue during domain
	// create) AND renewals that flow through this same path. The
	// notifier looks up the owner from the Domain doc; background
	// context so a slow relay doesn't delay the HTTP response.
	if s.notifier != nil {
		issuerName := cert.Issuer
		if issuerName == "" {
			issuerName = "Let's Encrypt"
		}
		// "automated" = renewals. First issue is triggered from the UI
		// or auto-during-domain-create; neither counts as automated
		// from the vendor's perspective. We don't currently have a way
		// to distinguish a programmatic renew call from a manual one
		// at this layer, so automated stays false — the vendor will
		// still see "SSL issued for <domain>" which reads correctly
		// either way.
		go func(dom, iss string, exp *time.Time, auto bool) {
			_ = s.notifier.NotifySSLActive(
				context.Background(),
				dom,
				iss,
				exp,
				auto,
				false,
			)
		}(req.Domain, issuerName, cert.ExpiresAt, cert.AutoRenew)
	}

	// Best-effort mail-SSL trigger. When the web cert lands for
	// `<domain>`, kick off `bzpanel mail-ssl <domain>` in the
	// background so mail.<domain> gets its own LE cert + SNI wiring
	// without operator intervention. The shell-out is async because
	// mail-ssl's DNS pre-flight + certbot can take 10-30 seconds —
	// we don't want to block the HTTP response that triggered this
	// flow.
	//
	// Fresh-install timing: when a domain is freshly added, the
	// pdns A record for mail.<domain> is set immediately but
	// PUBLIC resolvers haven't seen it yet. The DNS pre-flight
	// inside cmdMailSSL will refuse, log, and exit cleanly. The
	// hourly mail-ssl-sweep cron (added by install.sh) catches
	// these on the next pass once public DNS propagates — typically
	// within an hour, controlled by the SOA TTL.
	go func(dom string) {
		// Detached context so the panel restart / API request lifecycle
		// doesn't kill an in-flight certbot run.
		bgCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := agent.RunCommand(bgCtx, "/opt/serverpanel/bin/bzpanel", "mail-ssl", dom); err != nil {
			// Not surfaced to the caller — just an informational log.
			// "DNS not ready" is the common case on fresh installs and
			// not worth a warning; the sweep cron will retry later.
			fmt.Fprintf(os.Stderr, "[ssl] mail-ssl auto-trigger for %s deferred: %v (sweep cron will retry)\n", dom, err)
		}
	}(req.Domain)

	// Outbound webhook fan-out — fires for both first-issue and renewals
	// that flow through this code path. Vendor-scoped so a vendor's
	// integration only sees their own domains' SSL events.
	EmitEvent(ctx, "ssl.issued", LookupTenantIDForDomain(ctx, s.db, req.Domain), map[string]any{
		"id":         cert.ID.Hex(),
		"domain":     cert.Domain,
		"issuer":     cert.Issuer,
		"type":       cert.Type,
		"expires_at": cert.ExpiresAt,
		"wildcard":   cert.Wildcard,
	})

	return &cert, nil
}

// IssueLetsEncryptBulk issues SSL for N domains serially. Sequential
// (not parallel) on purpose: certbot acquires a global lock on
// /var/lib/letsencrypt anyway, parallel runs would just block each
// other; and Let's Encrypt rate-limits per registered domain, so
// staggering keeps a single bad apple from poisoning the rest of the
// batch with "too many failed authorizations" cooldowns.
//
// Per-item failure does NOT abort the loop — every domain produces
// an entry in the response so the operator can see exactly which
// ones worked, retry just the failed ones, and read the friendlied
// error message inline. The handler returns 200 even on partial
// failure; the response shape (success/failed counts) is what tells
// the UI whether to show success / mixed / error toast.
//
// Each per-domain call funnels through IssueLetsEncrypt so all the
// existing side-effects — cert-record upsert, ssl_active flag,
// nginx vhost upgrade, WordPress URL rewrite, vendor notification —
// fire identically to the single-issue path.
func (s *SSLService) IssueLetsEncryptBulk(ctx context.Context, req *models.IssueLetsEncryptBulkRequest) (*models.IssueLetsEncryptBulkResponse, error) {
	resp := &models.IssueLetsEncryptBulkResponse{
		Total: len(req.Domains),
		Items: make([]models.IssueLetsEncryptBulkItem, 0, len(req.Domains)),
	}

	// De-duplicate while preserving order — operators occasionally
	// double-tick a domain in the multi-select UI and we don't want
	// to issue the same cert twice (would burn an LE rate-limit slot).
	seen := make(map[string]struct{}, len(req.Domains))
	for _, raw := range req.Domains {
		domain := strings.TrimSpace(raw)
		if domain == "" {
			continue
		}
		if _, dup := seen[domain]; dup {
			continue
		}
		seen[domain] = struct{}{}

		item := models.IssueLetsEncryptBulkItem{Domain: domain}

		// Tenant gate: when a vendor calls this from the User Panel,
		// AssertOwnsDomain blocks them from issuing SSL on a domain
		// outside their tenant. WHM (vendor_owner) skips this naturally
		// because the scope role isn't tenant-scoped.
		if scope := GetCallerScope(ctx); scope != nil {
			if err := scope.AssertOwnsDomain(ctx, s.db, domain); err != nil {
				item.Success = false
				item.Error = "domain is not in your tenant"
				resp.Items = append(resp.Items, item)
				resp.Failed++
				continue
			}
		}

		// Snapshot the on-disk cert state BEFORE the call so we can
		// classify the result as "issued" (no prior cert) vs
		// "reissued" (replaced an existing one). Cheap stat call —
		// LetsEncryptCertExists just checks for fullchain.pem.
		preExisted := agent.LetsEncryptCertExists(domain)

		single := &models.IssueLetsEncryptRequest{
			Domain:   domain,
			Email:    req.Email,
			Wildcard: req.Wildcard,
			Reissue:  req.Reissue,
		}
		cert, err := s.IssueLetsEncrypt(ctx, single)
		if err != nil {
			item.Success = false
			item.Error = err.Error()
			resp.Items = append(resp.Items, item)
			resp.Failed++
			continue
		}
		item.Success = true
		item.CertID = cert.ID.Hex()
		item.ExpiresAt = cert.ExpiresAt
		// Action classification:
		//   - preExisted=true  → "reissued" (existing cert replaced
		//     when Reissue=true; metadata-only refresh when false —
		//     either way the operator-visible result is the same
		//     cert, refreshed)
		//   - preExisted=false → "issued"   (fresh issuance)
		if preExisted {
			item.Action = "reissued"
			resp.Reissued++
		} else {
			item.Action = "issued"
			resp.Issued++
		}
		resp.Items = append(resp.Items, item)
		resp.Success++
	}

	resp.Total = len(resp.Items)
	return resp, nil
}

func (s *SSLService) UploadCustom(ctx context.Context, req *models.UploadCustomCertRequest) (*models.SSLCertificate, error) {
	// Write certificate files
	certDir := fmt.Sprintf("/etc/ssl/custom/%s", req.Domain)
	os.MkdirAll(certDir, 0755)

	certPath := filepath.Join(certDir, "cert.pem")
	keyPath := filepath.Join(certDir, "key.pem")
	if err := os.WriteFile(certPath, []byte(req.Certificate), 0644); err != nil {
		return nil, fmt.Errorf("failed to write certificate: %w", err)
	}
	if err := os.WriteFile(keyPath, []byte(req.PrivateKey), 0600); err != nil {
		return nil, fmt.Errorf("failed to write private key: %w", err)
	}

	bundlePath := ""
	if req.CABundle != "" {
		bundlePath = filepath.Join(certDir, "ca-bundle.pem")
		os.WriteFile(bundlePath, []byte(req.CABundle), 0644)
	}

	// Parse certificate to get expiry and issuer
	issuer := "Custom"
	var expiresAt *time.Time
	result, err := agent.RunCommand(ctx, "openssl", "x509", "-noout", "-enddate", "-issuer", "-in", certPath)
	if err == nil {
		lines := strings.Split(result.Output, "\n")
		for _, line := range lines {
			if strings.HasPrefix(line, "notAfter=") {
				if t, err := time.Parse("Jan  2 15:04:05 2006 MST", strings.TrimPrefix(line, "notAfter=")); err == nil {
					expiresAt = &t
				}
			}
			if strings.HasPrefix(line, "issuer=") {
				issuer = strings.TrimPrefix(line, "issuer=")
			}
		}
	}

	now := time.Now()
	cert := models.SSLCertificate{
		Domain:       req.Domain,
		Issuer:       issuer,
		Type:         "custom",
		Domains:      []string{req.Domain},
		IssuedAt:     &now,
		ExpiresAt:    expiresAt,
		AutoRenew:    false,
		KeyType:      "RSA",
		CertPath:     certPath,
		KeyPath:      keyPath,
		CABundlePath: bundlePath,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if expiresAt != nil {
		cert.DaysRemaining = int(math.Ceil(expiresAt.Sub(now).Hours() / 24))
	}

	col := s.db.Collection(database.ColSSLCerts)
	res, err := col.InsertOne(ctx, cert)
	if err != nil {
		return nil, err
	}
	cert.ID = res.InsertedID.(primitive.ObjectID)

	// Update domain ssl_active
	s.db.Collection(database.ColDomains).UpdateOne(ctx, bson.M{"domain": req.Domain}, bson.M{
		"$set": bson.M{"ssl_active": true, "ssl_expires": expiresAt, "updated_at": now},
	})

	// Upgrade nginx config to include HTTPS with custom cert paths
	if domain, err := s.lookupDomain(ctx, req.Domain); err == nil {
		vhostCfg := &agent.VhostConfig{
			Domain:     domain.Domain,
			User:       domain.User,
			PHPVersion: domain.PHPVersion,
			CertPath:   certPath,
			KeyPath:    keyPath,
		}
		if err := agent.CreateVhostWithSSL(ctx, vhostCfg); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to upgrade nginx to SSL for %s: %v\n", req.Domain, err)
		}
		s.updateWordPressURLs(ctx, domain.Domain, "https")
	}

	return &cert, nil
}

func (s *SSLService) Renew(ctx context.Context, domain string) (*models.SSLCertificate, error) {
	if err := agent.RenewCertificate(ctx, domain); err != nil {
		return nil, fmt.Errorf("renewal failed: %w", err)
	}

	_, expiresAt, _, _ := parseCertbotInfo(ctx, domain)

	now := time.Now()
	col := s.db.Collection(database.ColSSLCerts)
	setFields := bson.M{"updated_at": now}
	if expiresAt != nil {
		setFields["expires_at"] = expiresAt
		setFields["days_remaining"] = int(math.Ceil(expiresAt.Sub(now).Hours() / 24))
	}

	opts := options.FindOneAndUpdate().SetReturnDocument(options.After)
	var cert models.SSLCertificate
	err := col.FindOneAndUpdate(ctx, bson.M{"domain": domain}, bson.M{"$set": setFields}, opts).Decode(&cert)
	if err != nil {
		return nil, err
	}

	// Update domain expiry
	s.db.Collection(database.ColDomains).UpdateOne(ctx, bson.M{"domain": domain}, bson.M{
		"$set": bson.M{"ssl_expires": expiresAt, "updated_at": now},
	})

	return &cert, nil
}

// Reissue is the per-row "Reissue" button handler — forces a fresh
// Let's Encrypt certificate for an existing domain even when the
// current cert is nowhere near expiry. Wraps IssueLetsEncrypt with
// Reissue=true so the full post-issue pipeline (Mongo upsert, vhost
// upgrade, mail-SSL retrigger, vendor notification, ssl.issued
// webhook) runs identically to a first-issue.
//
// Why a separate method instead of "just call Renew"?
//   - Renew uses `certbot renew --cert-name` which fails if no cert
//     is on disk (e.g. heal-on-read scenario where Mongo says we
//     have a cert but the file was nuked by a stale rsync). Reissue
//     uses `certbot certonly --force-renewal` which works in both
//     cases.
//   - Renew's success path doesn't re-run the nginx vhost upgrade or
//     re-trigger mail-ssl. Reissue does — operators hitting "Reissue"
//     after, say, a key compromise need every downstream side-effect
//     to fire fresh.
//   - The bulk Issue / Reissue modal needs a single code path that
//     handles both fresh and existing domains uniformly. Reissue is
//     that path; Renew stays as the "near-expiry refresh" lever.
//
// Tenant gate: GetByDomain enforces AssertOwnsDomain so a vendor_admin
// can't reissue another tenant's cert via the cpanel route. WHM owners
// pass through unrestricted.
func (s *SSLService) Reissue(ctx context.Context, domain string) (*models.SSLCertificate, error) {
	// Asserting ownership via GetByDomain — the call also gives us
	// the existing cert metadata so we can preserve the wildcard +
	// additional_domains flags on reissue (the original AdditionalDomains
	// list isn't stored verbatim on the cert; cert.Domains contains
	// the primary at index 0 + the SANs).
	existing, err := s.GetByDomain(ctx, domain)
	if err != nil {
		return nil, err
	}
	additional := []string{}
	if len(existing.Domains) > 1 {
		// Drop index 0 (the primary) — it's already implicit in the
		// IssueLetsEncryptRequest.Domain field; passing it as both
		// primary AND in additional_domains makes certbot complain.
		additional = append(additional, existing.Domains[1:]...)
	}
	// Reissue is also the heal path for the SAN-set upgrade: an older cert
	// with ONLY the apex SAN gets www.<d> + cname.<d> added. That now happens
	// centrally in IssueLetsEncrypt (ensureWWWAliases), preflighted so it never
	// fails the reissue on a www-less domain — so we just pass the preserved
	// SANs through here.
	return s.IssueLetsEncrypt(ctx, &models.IssueLetsEncryptRequest{
		Domain:            domain,
		Wildcard:          existing.Wildcard,
		AdditionalDomains: additional,
		Reissue:           true,
	})
}

// ensureWWWAliases adds www.<domain> to the cert's additional domains when it
// resolves to THIS server (so the HTTP-01 challenge our nginx serves will pass),
// and omits it otherwise. This makes every freshly issued cert cover www by
// default — the fix for "www.<domain> fails with a cert error while the apex
// works" — without risking a whole-cert failure when www isn't configured, and
// without fighting the Cloudflare SSL path (a CF-proxied www resolves to CF, not
// this server, so it's skipped). No-op for wildcard certs (their *.<d> SAN
// already covers www).
//
// v3.1.296: the legacy cname.<domain> flat alias is no longer added — the
// cname.<domain> feature was removed end-to-end (no DNS record is created for it
// on any path), so a cname SAN would only ever fail HTTP-01 against a name that
// doesn't resolve and burn a Let's Encrypt failed-auth slot.
//
// Returns the aliases it actually added so the caller can treat them as
// BEST-EFFORT: a www SAN that passes this local-resolution pre-flight can still
// time out at Let's Encrypt's remote multi-perspective validators (a single-IP
// self-hosted nameserver occasionally drops one probe). Because certbot
// validates every SAN in one atomic order, that flaky alias would otherwise fail
// the WHOLE cert — including the apex that validated fine. The caller uses this
// list to retry apex-only when that happens, so a wobbly www never blocks HTTPS
// on the primary domain. (Seen live: www.gsgs.easycrm4u.com timing out dragged
// down the apex gsgs.easycrm4u.com cert.)
func (s *SSLService) ensureWWWAliases(ctx context.Context, req *models.IssueLetsEncryptRequest) []string {
	if req == nil || req.Wildcard {
		return nil
	}
	var added []string
	for _, alias := range []string{"www." + req.Domain} {
		if strings.EqualFold(strings.TrimSpace(alias), strings.TrimSpace(req.Domain)) {
			continue
		}
		present := false
		for _, d := range req.AdditionalDomains {
			if strings.EqualFold(strings.TrimSpace(d), alias) {
				present = true
				break
			}
		}
		if present {
			continue
		}
		if _, pointsHere := s.preflightDNS(ctx, alias); pointsHere {
			req.AdditionalDomains = mergeAlias(req.AdditionalDomains, alias)
			added = append(added, alias)
		}
	}
	return added
}

// mergeAlias appends `alias` to `list` unless an entry with the same
// host (case-insensitive, whitespace-trimmed) already exists. Used by
// ensureWWWAliases to add the implicit www / cname aliases without
// duplicating any operator-added entry.
func mergeAlias(list []string, alias string) []string {
	target := strings.ToLower(strings.TrimSpace(alias))
	for _, e := range list {
		if strings.ToLower(strings.TrimSpace(e)) == target {
			return list
		}
	}
	return append(list, alias)
}

// removeHosts returns a copy of list with every host in drop removed
// (case-insensitive, whitespace-trimmed). Used by the apex-only fallback to
// strip the auto-added www/cname aliases before retrying, so a flaky alias
// can't keep failing the apex cert. Operator-requested SANs are untouched —
// only the hosts ensureWWWAliases reported adding are dropped.
func removeHosts(list, drop []string) []string {
	if len(drop) == 0 {
		return list
	}
	dropSet := make(map[string]struct{}, len(drop))
	for _, d := range drop {
		dropSet[strings.ToLower(strings.TrimSpace(d))] = struct{}{}
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		if _, ok := dropSet[strings.ToLower(strings.TrimSpace(e))]; ok {
			continue
		}
		out = append(out, e)
	}
	return out
}

func (s *SSLService) Revoke(ctx context.Context, domainName string) error {
	if err := agent.RevokeCertificate(ctx, domainName); err != nil {
		return fmt.Errorf("revocation failed: %w", err)
	}

	s.db.Collection(database.ColSSLCerts).DeleteOne(ctx, bson.M{"domain": domainName})
	s.db.Collection(database.ColDomains).UpdateOne(ctx, bson.M{"domain": domainName}, bson.M{
		"$set": bson.M{"ssl_active": false, "ssl_expires": nil, "force_ssl": false, "updated_at": time.Now()},
	})

	// Downgrade nginx config back to HTTP-only, dispatching on the
	// domain's backing: app (static/reverse-proxy), project_service
	// (reverse-proxy), or plain PHP-FPM. Without the dispatch, a
	// project-backed domain would get a PHP-FPM HTTP vhost and the
	// project's upstream would go unrouted — same shape of bug as
	// Issue, just in reverse.
	s.downgradeNginxToHTTP(ctx, domainName)
	s.updateWordPressURLs(ctx, domainName, "http")

	return nil
}

func (s *SSLService) Delete(ctx context.Context, domainName string) error {
	// PRESERVE the on-disk cert material under /etc/ssl/custom and
	// /etc/letsencrypt. The panel's record of the cert goes away but the
	// files stay so (a) re-attaching the cert to the domain later needs
	// zero external calls and (b) an accidental Delete click doesn't
	// destroy a cert that's still paid for / still valid.

	s.db.Collection(database.ColSSLCerts).DeleteOne(ctx, bson.M{"domain": domainName})
	s.db.Collection(database.ColDomains).UpdateOne(ctx, bson.M{"domain": domainName}, bson.M{
		"$set": bson.M{"ssl_active": false, "ssl_expires": nil, "force_ssl": false, "updated_at": time.Now()},
	})

	// Downgrade nginx config back to HTTP-only with proper dispatch —
	// see downgradeNginxToHTTP for rationale.
	s.downgradeNginxToHTTP(ctx, domainName)
	s.updateWordPressURLs(ctx, domainName, "http")

	return nil
}

// downgradeNginxToHTTP rewrites the vhost for `domainName` as an
// HTTP-only block, picking the right template based on what's bound to
// the domain: deployed app (static dir / reverse proxy), Deploy-Software
// project_service (reverse proxy to upstream port), or plain
// PHP-FPM / file-based domain. Without this dispatch, a project-backed
// domain whose SSL is revoked/deleted ends up with a PHP-FPM HTTP-only
// vhost and the project's upstream becomes unroutable — a mirror of
// the issue-SSL bug, just in the opposite direction.
func (s *SSLService) downgradeNginxToHTTP(ctx context.Context, domainName string) {
	if app, err := s.lookupAppByDomain(ctx, domainName); err == nil && app != nil {
		if app.AppType == "static" {
			servedDir := app.InstallPath
			if app.Framework != "" {
				if p, ok := lookupPreset(app.Framework); ok && p.StaticDir != "" {
					servedDir = filepath.Join(app.InstallPath, p.StaticDir)
				}
			}
			if err := agent.CreateStaticVhost(ctx, domainName, servedDir); err != nil {
				fmt.Fprintf(os.Stderr, "warning: failed to downgrade static-app vhost for %s: %v\n", domainName, err)
			}
			return
		}
		if app.Port > 0 {
			if err := agent.CreateReverseProxy(ctx, &agent.VhostConfig{Domain: domainName, Port: app.Port}); err != nil {
				fmt.Fprintf(os.Stderr, "warning: failed to downgrade app vhost to HTTP for %s: %v\n", domainName, err)
			}
			return
		}
	}
	// Durable attached domain → rebuild its HTTP reverse proxy from the
	// stored port (no service lookup, survives a dropped alias).
	if applyAttachedProxyVhost(ctx, s.db, domainName, false, "", "") {
		return
	}
	if svc, err := s.lookupProjectServiceByDomain(ctx, domainName); err == nil && svc != nil && svc.Port > 0 {
		stampDomainProxy(ctx, s.db, domainName, svc.ID, svc.Port)
		if err := agent.CreateReverseProxy(ctx, &agent.VhostConfig{Domain: domainName, Port: svc.Port}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to downgrade project-service vhost to HTTP for %s: %v\n", domainName, err)
		}
		return
	}
	if domain, err := s.lookupDomain(ctx, domainName); err == nil {
		if err := agent.CreateVhost(ctx, &agent.VhostConfig{
			Domain:     domain.Domain,
			User:       domain.User,
			PHPVersion: domain.PHPVersion,
		}); err != nil {
			fmt.Fprintf(os.Stderr, "warning: failed to downgrade nginx to HTTP for %s: %v\n", domainName, err)
		}
	}
}

func (s *SSLService) ForceSSL(ctx context.Context, domain string, enable bool) error {
	// Refuse to force HTTPS on a domain with no live cert — the HTTP-only
	// vhost has no `listen 443` block, so the injected 301 would redirect
	// every request to a non-existent TLS listener (ERR_CONNECTION_REFUSED).
	// Mirrors runForceSSLOne (domain_bulk_refresh.go). Disabling is always allowed.
	if enable {
		if d, err := s.lookupDomain(ctx, domain); err == nil && !d.SSLActive {
			return fmt.Errorf("cannot force HTTPS: no SSL certificate is active for %s — issue a certificate first", domain)
		}
	}
	// Update nginx config
	if err := agent.ForceSSL(ctx, domain, enable); err != nil {
		return fmt.Errorf("failed to update nginx config: %w", err)
	}

	// Update SSL cert record
	col := s.db.Collection(database.ColSSLCerts)
	col.UpdateOne(ctx, bson.M{"domain": domain}, bson.M{
		"$set": bson.M{"force_ssl": enable, "updated_at": time.Now()},
	})

	// Update domain record
	_, err := s.db.Collection(database.ColDomains).UpdateOne(ctx, bson.M{"domain": domain}, bson.M{
		"$set": bson.M{"force_ssl": enable, "updated_at": time.Now()},
	})

	// Outbound webhook fan-out so vendor integrations can react to the
	// HTTPS posture flip (e.g. update CDN config, audit log row).
	EmitEvent(ctx, "ssl.forced", LookupTenantIDForDomain(ctx, s.db, domain), map[string]any{
		"domain":  domain,
		"enabled": enable,
	})
	return err
}

// certCoversAll reports whether the live LE cert for `domain`
// already lists every host in `hosts` in its SAN set (wildcard-
// aware). Used to decide whether the reuse short-circuit is safe
// or whether we must re-run certbot to expand the cert.
func certCoversAll(domain string, hosts []string) bool {
	sans := agent.LetsEncryptCertSANs(domain)
	if len(sans) == 0 {
		return false
	}
	for _, h := range hosts {
		if !sanCovers(sans, h) {
			return false
		}
	}
	return true
}

// lookupDomain fetches a domain record by name.
func (s *SSLService) lookupDomain(ctx context.Context, domainName string) (*models.Domain, error) {
	var domain models.Domain
	err := s.db.Collection(database.ColDomains).FindOne(ctx, bson.M{"domain": domainName}).Decode(&domain)
	if err != nil {
		return nil, err
	}
	return &domain, nil
}

// lookupAppByDomain returns the deployed app whose `domain` field matches the
// requested domain, if any. Used by the SSL upgrade path to pick the right
// vhost template (static, reverse proxy) instead of clobbering an app's
// custom config with the PHP-FPM template.
func (s *SSLService) lookupAppByDomain(ctx context.Context, domainName string) (*models.App, error) {
	var app models.App
	err := s.db.Collection(database.ColApps).FindOne(ctx, bson.M{"domain": domainName}).Decode(&app)
	if err != nil {
		return nil, err
	}
	return &app, nil
}

// lookupProjectServiceByDomain finds a Deploy Software project_service
// whose primary_domain OR alias_domains matches. Returned by SSL issue/
// delete flows to decide whether the domain's vhost needs a
// reverse-proxy SSL block (pointing at the project's upstream port)
// instead of the default PHP-FPM SSL template.
func (s *SSLService) lookupProjectServiceByDomain(ctx context.Context, domainName string) (*models.ProjectService, error) {
	var svc models.ProjectService
	err := s.db.Collection(database.ColProjectServices).FindOne(ctx, bson.M{
		"$or": []bson.M{
			{"primary_domain": domainName},
			{"alias_domains": domainName},
		},
	}).Decode(&svc)
	if err != nil {
		return nil, err
	}
	return &svc, nil
}

// updateWordPressURLs updates siteurl and home for all WordPress installations on a domain
// when SSL status changes (scheme should be "https" or "http").
func (s *SSLService) updateWordPressURLs(ctx context.Context, domainName, scheme string) {
	col := s.db.Collection(database.ColWordPress)
	cursor, err := col.Find(ctx, bson.M{"domain": domainName})
	if err != nil {
		return
	}
	defer cursor.Close(ctx)

	var installs []models.WordPress
	if err := cursor.All(ctx, &installs); err != nil {
		return
	}

	for _, wp := range installs {
		newSiteURL := fmt.Sprintf("%s://%s%s", scheme, wp.Domain, wp.Path)
		newAdminURL := fmt.Sprintf("%s://%s%s/wp-admin", scheme, wp.Domain, wp.Path)
		wpPath := fmt.Sprintf("/home/%s/domains/%s/public_html%s", wp.User, wp.Domain, wp.Path)

		// Update WordPress options via WP-CLI
		agent.WPCLICommand(ctx, wp.User, wpPath, fmt.Sprintf("option update siteurl '%s'", newSiteURL))
		agent.WPCLICommand(ctx, wp.User, wpPath, fmt.Sprintf("option update home '%s'", newSiteURL))

		// Update database record
		col.UpdateOne(ctx, bson.M{"_id": wp.ID}, bson.M{
			"$set": bson.M{
				"site_url":   newSiteURL,
				"admin_url":  newAdminURL,
				"updated_at": time.Now(),
			},
		})
	}
}

// parseCertbotInfo extracts certificate metadata from certbot output.
func parseCertbotInfo(ctx context.Context, domain string) (issuedAt *time.Time, expiresAt *time.Time, issuer string, serial string) {
	issuer = "Let's Encrypt"
	info, err := agent.GetCertInfo(ctx, domain)
	if err != nil {
		return
	}
	// Parse expiry date from certbot certificates output
	expiryRe := regexp.MustCompile(`Expiry Date: (\d{4}-\d{2}-\d{2})`)
	if m := expiryRe.FindStringSubmatch(info); len(m) > 1 {
		if t, err := time.Parse("2006-01-02", m[1]); err == nil {
			expiresAt = &t
			issued := t.AddDate(0, -3, 0) // LE certs are 90 days
			issuedAt = &issued
		}
	}
	serialRe := regexp.MustCompile(`Serial Number: ([0-9a-fA-F]+)`)
	if m := serialRe.FindStringSubmatch(info); len(m) > 1 {
		serial = m[1]
	}
	return
}
