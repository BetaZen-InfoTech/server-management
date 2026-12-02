package services

import (
	"context"
	"fmt"
	"net"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/constants"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/validator"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type DNSService struct {
	db *mongo.Database
	// cloudflareSync, when wired, is called (fire-and-forget) with a domain
	// after any of its DNS records changes, so a Cloudflare-connected domain's
	// records auto-sync to Cloudflare when edited in the panel. The callback
	// itself gates on connected+enabled and starts a background sync job.
	cloudflareSync func(domain string)
	// nameserverResolver returns the panel's configured nameservers (PowerDNS
	// form) used as the default NS set when a zone-create request omits them.
	// nil falls back to the built-in dns1/dns2 pair.
	nameserverResolver func() []string
	// mailHostnameResolver returns the panel's configured SHARED mail hostname
	// (clean FQDN, no trailing dot). Every domain's MX advertises this single
	// host — there is NO per-domain `mail.<domain>` A record any more. nil
	// falls back to the built-in default (see defaultMailHost).
	mailHostnameResolver func() string
	// serverIPResolver returns THIS panel server's own public IP. Used only to
	// publish the shared mail host's A record — that host must always point at
	// the panel box itself, never at a per-domain custom server_ip. nil disables
	// the auto-publish (the operator runs `bzpanel mail-host`, which passes the
	// real IP directly).
	serverIPResolver func() string
}

// defaultMailHost is the built-in shared mail hostname used when no resolver is
// wired. Mirrors config_service.defaultMailHostname; kept in sync so the DNS
// layer has a safe fallback even if the ConfigService hook is never attached.
const defaultMailHost = "mailmx.betazeninfotech.com"

func NewDNSService(db *mongo.Database) *DNSService {
	return &DNSService{db: db}
}

// SetCloudflareSyncHook wires the fire-and-forget auto-sync callback. See
// cloudflareSync. Wired in main.go.
func (s *DNSService) SetCloudflareSyncHook(fn func(domain string)) { s.cloudflareSync = fn }

// SetNameserverResolver wires the panel's configured-nameserver resolver, used
// to default a zone-create request that omits nameservers. Wired in main.go.
func (s *DNSService) SetNameserverResolver(fn func() []string) { s.nameserverResolver = fn }

// SetMailHostnameResolver wires the panel's configured shared-mail-hostname
// resolver. Every MX record the mail setup writes points at this single host.
// Wired in main.go from ConfigService.GetMailHostname.
func (s *DNSService) SetMailHostnameResolver(fn func() string) { s.mailHostnameResolver = fn }

// SetServerIPResolver wires the panel's own-IP resolver, used ONLY to publish
// the shared mail host's A record at the correct address. Wired in main.go from
// cfg.ServerIP.
func (s *DNSService) SetServerIPResolver(fn func() string) { s.serverIPResolver = fn }

// panelServerIP returns THIS server's public IP for shared-mail-host publishing,
// or "" when no resolver is wired (auto-publish then stays off).
func (s *DNSService) panelServerIP() string {
	if s.serverIPResolver != nil {
		return strings.TrimSpace(s.serverIPResolver())
	}
	return ""
}

// mailHostFQDN returns the shared mail hostname in PowerDNS content form — an
// FQDN WITH a trailing dot, e.g. "mailmx.betazeninfotech.com." — for use as an
// MX target. Falls back to defaultMailHost when no resolver is wired or it
// returns blank.
func (s *DNSService) mailHostFQDN() string {
	h := defaultMailHost
	if s.mailHostnameResolver != nil {
		if v := strings.TrimSpace(s.mailHostnameResolver()); v != "" {
			h = v
		}
	}
	h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
	if h == "" {
		h = defaultMailHost
	}
	return h + "."
}

// MailHost returns the shared Betazen mail hostname in clean form (no trailing
// dot), e.g. "mailmx.betazeninfotech.com". Exposed for operator tooling
// (bzpanel) that reports where mail is delegated.
func (s *DNSService) MailHost() string {
	return strings.TrimSuffix(s.mailHostFQDN(), ".")
}

// canonicalSPF returns the IP-change-proof SPF record every panel-managed domain
// should advertise. It authorizes the shared mail host BY NAME (a:<mailhost>)
// instead of hard-coding the server's current IPv4. Because every domain sends
// through the one shared mail host, a:<mailhost> covers the real sender — and a
// future server-IP change then updates ONE record (the mail host's own A) rather
// than silently stranding every domain's SPF on a dead `ip4:` literal. That dead
// literal was the migration failure mode: after the box moved IP, outbound mail
// from every domain started failing SPF (receivers saw the old, now-foreign IP)
// because nothing rewrote the per-domain `ip4:` token — least of all on
// Cloudflare-managed zones, where the IP sweep deliberately skips mail records.
func (s *DNSService) canonicalSPF() string {
	return fmt.Sprintf("v=spf1 a:%s ~all", s.MailHost())
}

// EnsureMailHost publishes the shared mail hostname's A record in its own zone
// (when that zone is managed here) so every domain's shared MX resolves. Safe to
// run any time — idempotent. Exposed for the `bzpanel mail-host` operator command
// and any startup/heal that wants the default published before the first domain
// is created after enabling the shared-MX model.
func (s *DNSService) EnsureMailHost(ctx context.Context, serverIP string) string {
	s.ensureMailHostRecord(ctx, serverIP)
	return strings.TrimSuffix(s.mailHostFQDN(), ".")
}

// ensureMailHostRecord makes the shared mail hostname resolvable by publishing
// its A record (-> serverIP) inside its OWN parent zone, but only when that zone
// is managed on this server's PowerDNS. When the mail host lives in a zone
// hosted elsewhere (the operator's registrar), this is a deliberate no-op — the
// operator publishes the A record there. Idempotent: it checks for an existing
// A record before adding, so it can be called on every mail setup without
// duplicating the rrset.
func (s *DNSService) ensureMailHostRecord(ctx context.Context, serverIP string) {
	serverIP = strings.TrimSpace(serverIP)
	// Never publish the shared mail host at a bogus address — a loopback,
	// unspecified, or non-IP value would black-hole inbound mail for EVERY
	// domain. Better to leave the record unset (delivery obviously broken and
	// noticed) than to point the whole fleet at 127.0.0.1.
	if ip := net.ParseIP(serverIP); ip == nil || ip.IsLoopback() || ip.IsUnspecified() {
		return
	}
	host := strings.TrimSuffix(s.mailHostFQDN(), ".") // clean fqdn
	col := s.db.Collection(database.ColDNSZones)
	parent := parentZoneOf(host, func(candidate string) bool {
		n, err := col.CountDocuments(ctx, bson.M{"domain": candidate})
		return err == nil && n > 0
	})
	if parent == "" || parent == host {
		return // mail host's zone isn't managed here (or host IS a bare zone apex)
	}
	label := strings.TrimSuffix(host, "."+parent)
	if label == "" || label == host {
		return
	}
	// Idempotency: skip if an A record for this exact name already exists.
	check := fmt.Sprintf(
		`pdnsutil list-zone %s 2>/dev/null | grep -iqE '^%s[[:space:]]+[0-9]+[[:space:]]+IN[[:space:]]+A[[:space:]]'`,
		regexp.QuoteMeta(parent), regexp.QuoteMeta(host))
	if r, err := agent.RunCommand(ctx, "bash", "-c", check); err == nil && r != nil && r.ExitCode == 0 {
		return
	}
	aTTL := fmt.Sprint(bootstrapTTLFor("A"))
	agent.RunCommand(ctx, "pdnsutil", "add-record", parent, label, "A", aTTL, serverIP)
	agent.RunCommand(ctx, "pdns_control", "reload")

	// Reflect into MongoDB dns_records so the UI's DNS editor shows it, guarding
	// against a duplicate row if this ran before.
	var pz models.DNSZone
	if err := col.FindOne(ctx, bson.M{"domain": parent}).Decode(&pz); err == nil {
		recCol := s.db.Collection(database.ColDNSRecords)
		if n, _ := recCol.CountDocuments(ctx, bson.M{"zone_id": pz.ID, "type": "A", "name": label}); n == 0 {
			now := time.Now()
			recCol.InsertOne(ctx, models.DNSRecord{ZoneID: pz.ID, Type: "A", Name: label, Value: serverIP, TTL: bootstrapTTLFor("A"), CreatedAt: now, UpdatedAt: now})
		}
	}
}

// fireCloudflareSync triggers the auto-sync hook (if wired) in the background,
// so it never blocks or fails the DNS mutation that produced the change.
func (s *DNSService) fireCloudflareSync(domain string) {
	if s.cloudflareSync != nil {
		go s.cloudflareSync(domain)
	}
}

// --- PowerDNS nameserver delegation check (mail/DNS spec point 8) ---

// PowerDNSNameserverStatus is the delegation check for a PowerDNS-managed domain:
// the nameservers the panel is configured to serve WITH vs the nameservers the
// domain is ACTUALLY delegated to right now (a live NS lookup). It drives the
// "point your domain at these nameservers" notice for domains whose registrar
// still points elsewhere.
type PowerDNSNameserverStatus struct {
	Domain              string   `json:"domain"`
	Provider            string   `json:"provider"`
	ExpectedNameservers []string `json:"expected_nameservers"`
	CurrentNameservers  []string `json:"current_nameservers"`
	Delegated           bool     `json:"delegated"`
	State               string   `json:"state"` // ok | nameserver_update_required | lookup_failed | not_powerdns | subdomain
	Message             string   `json:"message,omitempty"`
	// ParentZone is set when Domain is a subdomain — it has no NS delegation of
	// its own, so the check follows the parent zone (which the registrar must
	// point at the panel's nameservers). Empty for a primary domain.
	ParentZone string `json:"parent_zone,omitempty"`
}

// expectedNameserversClean returns the panel's configured nameservers as clean
// FQDNs (lowercased, no trailing dot, sorted) for delegation comparison.
func (s *DNSService) expectedNameserversClean() []string {
	var ns []string
	if s.nameserverResolver != nil {
		ns = s.nameserverResolver()
	}
	if len(ns) == 0 {
		ns = []string{"dns1.betazeninfotech.com", "dns2.betazeninfotech.com"}
	}
	return lowerTrimAll(ns)
}

// zoneProviderIsPowerDNS reports whether a zone doc is PowerDNS-managed (provider
// empty or "powerdns"; anything else — e.g. "cloudflare" — is not).
func zoneProviderIsPowerDNS(provider string) bool {
	p := strings.ToLower(strings.TrimSpace(provider))
	return p == "" || p == "powerdns"
}

// effectiveZoneIsPowerDNS reports whether a zone is EFFECTIVELY served by the
// panel's PowerDNS, mirroring domain_service.zoneProvider: an explicit
// cloudflare_enabled=false wins (the operator switched THIS domain to PowerDNS)
// even if the raw provider string still reads "cloudflare". Used by the
// nameserver-delegation checks so a switched-off domain is audited against the
// panel's nameservers instead of being dismissed as "not_powerdns".
func effectiveZoneIsPowerDNS(z models.DNSZone) bool {
	if z.CloudflareEnabled != nil && !*z.CloudflareEnabled {
		return true
	}
	return zoneProviderIsPowerDNS(z.Provider)
}

// CheckPowerDNSNameservers does a LIVE delegation check for a PowerDNS-managed
// domain: it resolves the domain's current NS records and compares them to the
// panel's configured nameservers. Cloudflare-managed domains return state
// "not_powerdns" (their delegation is checked by the Cloudflare path instead).
func (s *DNSService) CheckPowerDNSNameservers(ctx context.Context, domain string) (*PowerDNSNameserverStatus, error) {
	domain = strings.ToLower(strings.TrimSpace(strings.TrimSuffix(domain, ".")))
	res := &PowerDNSNameserverStatus{
		Domain:              domain,
		Provider:            "powerdns",
		ExpectedNameservers: s.expectedNameserversClean(),
	}

	// A subdomain has no NS delegation of its own — its records live in the
	// parent zone, so delegation is the PARENT's registrar setting. Follow the
	// parent for both the provider gate and the live NS lookup.
	lookupTarget := domain
	if parent := findParentDomain(ctx, s.db, domain); parent != "" {
		res.ParentZone = parent
		lookupTarget = parent
	}

	// Provider gate — read the (parent or own) zone doc; a Cloudflare zone isn't
	// ours to judge here.
	var zone models.DNSZone
	if err := s.db.Collection(database.ColDNSZones).FindOne(ctx, bson.M{"domain": lookupTarget}).Decode(&zone); err == nil {
		if !effectiveZoneIsPowerDNS(zone) {
			res.Provider = strings.ToLower(strings.TrimSpace(zone.Provider))
			res.State = "not_powerdns"
			res.Message = "domain is managed via " + res.Provider + " — use the Cloudflare delegation check"
			return res, nil
		}
	}

	lookupCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var resolver net.Resolver
	nss, lookErr := resolver.LookupNS(lookupCtx, lookupTarget)
	current := make([]string, 0, len(nss))
	for _, ns := range nss {
		current = append(current, strings.ToLower(strings.TrimSuffix(ns.Host, ".")))
	}
	sort.Strings(current)
	res.CurrentNameservers = current

	// The registrar action always concerns the delegable name (the parent zone
	// for a subdomain, else the domain itself).
	subNote := ""
	if res.ParentZone != "" {
		subNote = "subdomain of " + res.ParentZone + " — delegation follows the parent zone. "
	}
	res.Delegated = len(res.ExpectedNameservers) > 0 && subsetOf(res.ExpectedNameservers, current)
	switch {
	case res.Delegated:
		res.State = "ok"
		res.Message = subNote + lookupTarget + " is delegated to the panel's nameservers"
	case lookErr != nil:
		res.State = "lookup_failed"
		res.Message = subNote + "could not resolve current nameservers for " + lookupTarget + " — point the registrar at: " + strings.Join(res.ExpectedNameservers, ", ")
	default:
		res.State = "nameserver_update_required"
		res.Message = subNote + "update the registrar for " + lookupTarget + " to the panel's nameservers: " + strings.Join(res.ExpectedNameservers, ", ")
	}
	return res, nil
}

// AuditPowerDNSNameservers checks NS delegation across every PowerDNS-managed
// zone and returns ONLY the domains that need attention (not delegated to the
// panel's configured nameservers). Bounded concurrency keeps a fleet-wide live
// lookup responsive. Used by the WHM "nameserver delegation" notice.
func (s *DNSService) AuditPowerDNSNameservers(ctx context.Context) ([]PowerDNSNameserverStatus, error) {
	cur, err := s.db.Collection(database.ColDNSZones).Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	var zones []models.DNSZone
	if err := cur.All(ctx, &zones); err != nil {
		return nil, err
	}

	type job struct{ domain string }
	jobs := make(chan job)
	var mu sync.Mutex
	var out []PowerDNSNameserverStatus
	var wg sync.WaitGroup
	workers := 8
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range jobs {
				st, err := s.CheckPowerDNSNameservers(ctx, j.domain)
				if err != nil || st == nil {
					continue
				}
				if st.State == "nameserver_update_required" || st.State == "lookup_failed" {
					mu.Lock()
					out = append(out, *st)
					mu.Unlock()
				}
			}
		}()
	}
	for _, z := range zones {
		if !effectiveZoneIsPowerDNS(z) {
			continue
		}
		jobs <- job{domain: z.Domain}
	}
	close(jobs)
	wg.Wait()
	sort.Slice(out, func(i, k int) bool { return out[i].Domain < out[k].Domain })
	return out, nil
}

func (s *DNSService) ListZones(ctx context.Context) ([]models.DNSZone, error) {
	// Get all zones from PowerDNS
	pdnsZones, err := agent.ListAllZones(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list PowerDNS zones: %w", err)
	}

	// Get MongoDB zone metadata for enrichment
	col := s.db.Collection(database.ColDNSZones)
	cursor, err := col.Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	defer cursor.Close(ctx)
	var dbZones []models.DNSZone
	cursor.All(ctx, &dbZones)

	dbMap := make(map[string]models.DNSZone)
	for _, z := range dbZones {
		dbMap[z.Domain] = z
	}

	// Multi-tenant: vendors only see zones for domains they own.
	scope := GetCallerScope(ctx)
	var allowedDomains map[string]bool
	if scope != nil && constants.IsTenantScoped(scope.Role) {
		domains, _ := scope.TenantDomains(ctx, s.db)
		allowedDomains = make(map[string]bool, len(domains))
		for _, d := range domains {
			allowedDomains[d] = true
		}
	}

	// Build zone list: PowerDNS zones enriched with MongoDB metadata
	var zones []models.DNSZone
	for _, domain := range pdnsZones {
		if allowedDomains != nil && !allowedDomains[domain] {
			continue
		}
		if z, ok := dbMap[domain]; ok {
			zones = append(zones, z)
		} else {
			// Zone exists in PowerDNS but not in MongoDB — show it anyway
			zones = append(zones, models.DNSZone{
				Domain: domain,
				Status: "active",
			})
		}
	}
	if zones == nil {
		zones = []models.DNSZone{}
	}
	return zones, nil
}

// assertCallerOwnsDomain is the single gate every per-zone DNS method
// passes through before touching PowerDNS or Mongo. Platform operators
// (vendor_owner) are unrestricted; tenant-scoped callers are rejected
// when the target domain isn't in their tenant's domain list. Without
// this, a vendor_admin could GET /dns/zones/<other-tenant>.com/records
// and read or (worse) modify another customer's zone.
func (s *DNSService) assertCallerOwnsDomain(ctx context.Context, domain string) error {
	scope := GetCallerScope(ctx)
	if scope == nil {
		return nil
	}
	return scope.AssertOwnsDomain(ctx, s.db, domain)
}

// AssertCallerOwnsDomain is the exported tenant-ownership gate, so handlers that
// act on a domain by NAME (e.g. the Cloudflare proxy-mode setters) can enforce
// the same scoping the DNS record endpoints already use — the owner passes for
// every domain; a tenant-scoped caller only for their own.
func (s *DNSService) AssertCallerOwnsDomain(ctx context.Context, domain string) error {
	return s.assertCallerOwnsDomain(ctx, domain)
}

func (s *DNSService) GetZone(ctx context.Context, domain string) (*models.DNSZone, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return nil, err
	}
	col := s.db.Collection(database.ColDNSZones)
	var zone models.DNSZone
	if err := col.FindOne(ctx, bson.M{"domain": domain}).Decode(&zone); err != nil {
		return nil, err
	}
	zone.Status = "active"
	return &zone, nil
}

// GetOrCreateZone returns the zone from MongoDB, creating it ONLY when
// PowerDNS already has the zone (the heal-on-read case for a panel
// whose Mongo dns_zones row was wiped but pdns still serves the zone).
//
// Pre-3.0.31 this method silently inserted a Mongo row for ANY domain
// passed in — and AddRecord called it with whatever findParentDomain
// returned. When pre-3.0.24 buggy code passed a subdomain like
// `users.konsultkaro.com` (parent it had picked from `domains`),
// GetOrCreateZone happily created a stale dns_zones row that PowerDNS
// never had. Those orphan rows then hijacked future
// findParentDomain lookups (post-3.0.24 dns_zones lookup +
// most-specific-wins) and corrupted the user's konsultkaro.com /
// dev.api.users.konsultkaro.com flow.
//
// 3.0.31 hardens the path: if PowerDNS doesn't have a SOA record for
// `domain`, refuse to mint a Mongo row. Callers either passed a
// non-existent zone (a real bug they need to surface) or passed a
// subdomain that should not own its own zone (the historical leak
// path). Either way, returning an error is safer than persisting
// fiction.
func (s *DNSService) GetOrCreateZone(ctx context.Context, domain string) (*models.DNSZone, error) {
	zone, err := s.GetZone(ctx, domain)
	if err == nil {
		return zone, nil
	}
	// Verify pdns actually owns the zone before we persist a Mongo row.
	// `pdnsutil list-zone <domain>` exits 0 with the SOA line at the top
	// when the zone exists; "Zone 'X' not found!" otherwise.
	listed, listErr := agent.RunCommand(ctx, "pdnsutil", "list-zone", domain)
	pdnsHasZone := listErr == nil && listed != nil && !strings.Contains(listed.Output, "Zone '")
	if !pdnsHasZone {
		return nil, fmt.Errorf("DNS zone %q does not exist (refusing to create a stale Mongo row — call CreateZone first if this is a new primary domain)", domain)
	}
	// pdns has the zone, Mongo row is missing — this IS a heal-on-read
	// case (panel rebuilt against an existing pdns), insert the row so
	// future lookups are O(1) instead of paying the pdnsutil round-trip.
	now := time.Now()
	z := models.DNSZone{
		Domain:    domain,
		Status:    "active",
		Serial:    1,
		CreatedAt: now,
		UpdatedAt: now,
	}
	col := s.db.Collection(database.ColDNSZones)
	result, err := col.InsertOne(ctx, z)
	if err != nil {
		return nil, err
	}
	z.ID = result.InsertedID.(primitive.ObjectID)
	return &z, nil
}

func (s *DNSService) CreateZone(ctx context.Context, req *models.CreateZoneRequest) (*models.DNSZone, error) {
	// Security (audit §8b): req.Domain is interpolated into shell commands
	// (opendkim signing.table / trusted.hosts, postfix virtual_mailbox_domains,
	// pdnsutil). Reject any non-shell-safe zone name at the service boundary.
	req.Domain = strings.ToLower(strings.TrimSpace(req.Domain))
	if !validator.IsSafeDNSName(req.Domain) {
		return nil, fmt.Errorf("invalid domain name %q: only letters, digits, '.', '-' and '_' are allowed", req.Domain)
	}
	// Default to the panel's configured nameservers when the caller didn't send
	// any, so a zone created straight from the DNS page advertises the same NS
	// as a zone created via Add Domain.
	if len(req.Nameservers) == 0 {
		if s.nameserverResolver != nil {
			req.Nameservers = s.nameserverResolver()
		}
		if len(req.Nameservers) == 0 {
			req.Nameservers = []string{"dns1.betazeninfotech.com.", "dns2.betazeninfotech.com."}
		}
	}
	if err := agent.CreateDNSZone(ctx, req.Domain, req.ServerIP, req.AdminEmail, req.Nameservers); err != nil {
		return nil, fmt.Errorf("failed to create DNS zone: %w", err)
	}

	now := time.Now()
	zone := models.DNSZone{
		Domain:      req.Domain,
		ServerIP:    req.ServerIP,
		AdminEmail:  req.AdminEmail,
		Nameservers: req.Nameservers,
		Serial:      1,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	col := s.db.Collection(database.ColDNSZones)
	result, err := col.InsertOne(ctx, zone)
	if err != nil {
		return nil, fmt.Errorf("failed to save zone record: %w", err)
	}
	zone.ID = result.InsertedID.(primitive.ObjectID)

	// Save default records (A, www CNAME, NS) to MongoDB. Bootstrap
	// TTLs are deliberately low (A=30s, CNAME/NS=60s) so an operator
	// re-pointing a fresh domain in its first hours doesn't get
	// trapped by resolver caches — the historic 3600s here used to
	// turn every "I just bought this domain and want to retarget it"
	// into a wait-it-out exercise. Operators lift TTLs after the
	// domain settles via WHM → DNS → Bulk TTL update.
	recCol := s.db.Collection(database.ColDNSRecords)
	// Default records are the apex A plus the single `www` CNAME alias
	// (v3.1.252). The legacy `cname.<apex>` flat alias is no longer
	// created on new zones — operators who need it for a specific
	// third-party verification can add it by hand.
	defaultRecords := []interface{}{
		models.DNSRecord{ZoneID: zone.ID, Type: "A", Name: "@", Value: req.ServerIP, TTL: bootstrapTTLFor("A"), CreatedAt: now, UpdatedAt: now},
		models.DNSRecord{ZoneID: zone.ID, Type: "CNAME", Name: "www", Value: req.Domain + ".", TTL: bootstrapTTLFor("CNAME"), CreatedAt: now, UpdatedAt: now},
	}
	for _, ns := range req.Nameservers {
		defaultRecords = append(defaultRecords, models.DNSRecord{ZoneID: zone.ID, Type: "NS", Name: "@", Value: ns, TTL: bootstrapTTLFor("NS"), CreatedAt: now, UpdatedAt: now})
	}
	recCol.InsertMany(ctx, defaultRecords)

	// Insert template records if provided
	if len(req.Records) > 0 {
		for _, rec := range req.Records {
			rec.ZoneID = zone.ID
			rec.CreatedAt = now
			rec.UpdatedAt = now
			recCol.InsertOne(ctx, rec)
		}
	}

	// Auto-setup mail server and mail DNS records — unless the caller opted out
	// (DomainService.Create sets SkipMail for a primary domain added mail-off via
	// the external API, so no MX/SPF/DMARC/DKIM is published for a web-only zone).
	if !req.SkipMail {
		s.setupMailServer(ctx, req.Domain, req.ServerIP, &zone)
	}

	return &zone, nil
}

func (s *DNSService) DeleteZone(ctx context.Context, domain string) error {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return err
	}
	if err := agent.DeleteDNSZone(ctx, domain); err != nil {
		return fmt.Errorf("failed to delete DNS zone: %w", err)
	}

	// Clean up MongoDB records if zone exists there
	zone, err := s.GetZone(ctx, domain)
	if err == nil {
		s.db.Collection(database.ColDNSRecords).DeleteMany(ctx, bson.M{"zone_id": zone.ID})
		s.db.Collection(database.ColDNSZones).DeleteOne(ctx, bson.M{"_id": zone.ID})
	}
	return nil
}

// normalizeRecordName collapses every input shape an operator might
// type — bare label `ns1`, FQDN `ns1.example.com`, FQDN-with-trailing-
// dot `ns1.example.com.`, the apex `example.com`, the apex-with-dot
// `example.com.`, the bare `@` — into the canonical zone-relative
// form pdnsutil expects (`ns1` or `@`). Without this, AddRecord
// happily inserted three Mongo rows for the same logical record AND
// pdnsutil's add-record produced the double-suffix corruption (e.g.
// `ns1.example.com.example.com`) when handed the FQDN shape because
// pdnsutil treats every NAME argument as relative-to-zone.
//
// Idempotent: passing an already-normalized name is a no-op.
//
// NormalizeRecordName is the exported wrapper so callers outside this file
// (the guest DNS handlers, which must block apex "@" A/AAAA records) can
// canonicalise a name to the exact "@"-or-relative-label shape AddRecord uses.
func NormalizeRecordName(name, domain string) string { return normalizeRecordName(name, domain) }

func normalizeRecordName(name, domain string) string {
	n := strings.TrimSpace(name)
	d := strings.TrimSpace(strings.TrimSuffix(domain, "."))
	if n == "" {
		return ""
	}
	// Strip trailing dot — operators sometimes copy from BIND zone
	// files or pdnsutil output where every FQDN ends with one.
	n = strings.TrimSuffix(n, ".")
	// Apex shorthand stays as-is.
	if n == "@" {
		return "@"
	}
	// Bare zone → apex.
	if strings.EqualFold(n, d) {
		return "@"
	}
	// FQDN within the zone → strip the suffix to make it relative.
	suffix := "." + d
	if strings.HasSuffix(strings.ToLower(n), strings.ToLower(suffix)) {
		return n[:len(n)-len(suffix)]
	}
	// Already relative (e.g. `ns1`, `_dmarc`, `mail._domainkey`) or
	// belongs to a different zone (rare, operator probably means it
	// to be inserted as-is — the pdnsutil call will then double-
	// suffix it; that's the same behavior the panel had pre-fix).
	return n
}

// normalizeValueForMatch reduces a record value to a canonical form
// that matches whether it was produced by `pdnsutil list-zone` (which
// emits TXT with surrounding quotes and MX as `<priority> <target>`)
// OR by the panel's Add/Update path (which stores TXT raw and stashes
// MX priority on a separate Priority column with Value=target only).
// Used as a key for cross-referencing parsed PowerDNS records against
// their Mongo backings so the WHM UI gets stable record IDs even on
// types that diverge between the two stores.
func normalizeValueForMatch(rtype, value string) string {
	v := strings.TrimSpace(value)
	switch strings.ToUpper(rtype) {
	case "TXT":
		// PowerDNS emits "quoted"; Mongo native-add stores raw. Strip
		// matching outer quotes so both shapes hash to the same key.
		if len(v) >= 2 && strings.HasPrefix(v, "\"") && strings.HasSuffix(v, "\"") {
			return v[1 : len(v)-1]
		}
	case "MX":
		// PowerDNS: `<priority> <target>`. Mongo: `<target>` with
		// priority on the row's Priority column. Strip leading
		// numeric token if present.
		fields := strings.Fields(v)
		if len(fields) >= 2 {
			if _, err := strconv.Atoi(fields[0]); err == nil {
				return strings.Join(fields[1:], " ")
			}
		}
	case "SRV":
		// PowerDNS: `<priority> <weight> <port> <target>`. Mongo:
		// `<target>` with the three numerics on dedicated columns.
		fields := strings.Fields(v)
		if len(fields) >= 4 {
			allNumeric := true
			for i := 0; i < 3; i++ {
				if _, err := strconv.Atoi(fields[i]); err != nil {
					allNumeric = false
					break
				}
			}
			if allNumeric {
				return strings.Join(fields[3:], " ")
			}
		}
	case "CAA":
		// PowerDNS: `<flag> <tag> "<value>"`. Mongo: just `<value>`
		// with flag+tag on dedicated columns. Strip leading flag+tag
		// when present, then unquote.
		fields := strings.Fields(v)
		if len(fields) >= 3 {
			if _, err := strconv.Atoi(fields[0]); err == nil {
				v = strings.Join(fields[2:], " ")
			}
		}
		if len(v) >= 2 && strings.HasPrefix(v, "\"") && strings.HasSuffix(v, "\"") {
			return v[1 : len(v)-1]
		}
		return v
	}
	return v
}

// mergeDBRecordFields overlays the stable, Mongo-owned fields of a matched
// dns_records row (dbRec) onto a record built from the live PowerDNS view (rec).
// ProxyMode MUST be included: it is persisted only in Mongo (PowerDNS has no
// proxy concept), so leaving it out made a per-record Cloudflare proxy override
// vanish from the list and the DNS Zones dropdown revert to "Default" on every
// refresh even though SetRecordProxyMode had saved it.
func mergeDBRecordFields(rec *models.DNSRecord, dbRec models.DNSRecord) {
	rec.ID = dbRec.ID
	rec.ZoneID = dbRec.ZoneID
	rec.Priority = dbRec.Priority
	rec.Weight = dbRec.Weight
	rec.Port = dbRec.Port
	rec.CAAFlag = dbRec.CAAFlag
	rec.CAATag = dbRec.CAATag
	rec.ProxyMode = dbRec.ProxyMode
	rec.CreatedAt = dbRec.CreatedAt
	rec.UpdatedAt = dbRec.UpdatedAt
}

func (s *DNSService) ListRecords(ctx context.Context, domain string) ([]models.DNSRecord, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return nil, err
	}
	parsed, err := agent.ListZoneRecords(ctx, domain)
	if err != nil {
		return nil, fmt.Errorf("failed to list zone records: %w", err)
	}

	zone, _ := s.GetZone(ctx, domain)

	var dbRecords []models.DNSRecord
	if zone != nil {
		col := s.db.Collection(database.ColDNSRecords)
		cursor, _ := col.Find(ctx, bson.M{"zone_id": zone.ID})
		if cursor != nil {
			cursor.All(ctx, &dbRecords)
			cursor.Close(ctx)
		}
	}

	// Lookup map keyed on type+name+normalized-value. The normalization
	// step is what fixes the WHM "edit returns 'record not found'" bug:
	// previously TXT records (PowerDNS=quoted, Mongo=raw) and MX records
	// (PowerDNS=`pri target`, Mongo=`target`) never matched, so the
	// rendered row's ID stayed at the zero ObjectID and the next PUT
	// went to /records/000…000 which Mongo can't decode.
	dbMap := make(map[string]models.DNSRecord)
	for _, r := range dbRecords {
		key := r.Type + "|" + r.Name + "|" + normalizeValueForMatch(r.Type, r.Value)
		dbMap[key] = r
	}

	var records []models.DNSRecord
	var orphans []models.DNSRecord
	now := time.Now()
	for _, p := range parsed {
		ttl, _ := strconv.Atoi(p.TTL)
		rec := models.DNSRecord{
			Type:  p.Type,
			Name:  p.Name,
			Value: p.Value,
			TTL:   ttl,
		}
		key := p.Type + "|" + p.Name + "|" + normalizeValueForMatch(p.Type, p.Value)
		if dbRec, ok := dbMap[key]; ok {
			mergeDBRecordFields(&rec, dbRec)
			records = append(records, rec)
			continue
		}
		// Orphan in PowerDNS — no Mongo backing. Heal on read by
		// inserting a Mongo row for it AFTER the loop (we batch the
		// writes so a slow Mongo doesn't fan out N round-trips). The
		// Value stored is the raw PowerDNS form for A/AAAA/CNAME/NS;
		// for the type-quirky kinds we strip the on-the-wire shape so
		// the row is consistent with what AddRecord would have written.
		if zone != nil {
			rec.ID = primitive.NewObjectID()
			rec.ZoneID = zone.ID
			rec.CreatedAt = now
			rec.UpdatedAt = now
			rec.Value = stripPDNSValueToMongoShape(p.Type, p.Value, &rec)
			orphans = append(orphans, rec)
		}
		records = append(records, rec)
	}

	// One bulk insert for any healed orphans. Failure here is logged
	// but doesn't break the response — the list still returns with
	// real IDs (from the in-memory rec.ID assignment) so the operator
	// can edit/delete them; subsequent reads will retry the heal.
	if len(orphans) > 0 {
		col := s.db.Collection(database.ColDNSRecords)
		docs := make([]interface{}, 0, len(orphans))
		for i := range orphans {
			docs = append(docs, orphans[i])
		}
		if _, err := col.InsertMany(ctx, docs); err != nil {
			fmt.Fprintf(os.Stderr, "[dns] heal-on-read InsertMany failed for %s: %v\n", domain, err)
		}
	}

	if records == nil {
		records = []models.DNSRecord{}
	}
	return records, nil
}

// stripPDNSValueToMongoShape converts a value emitted by
// `pdnsutil list-zone` (TXT="…", MX="<pri> target", SRV="<pri> <w> <p> target",
// CAA="<flag> <tag> \"value\"") into the form AddRecord stores in Mongo.
// Side-effects on `rec`: extracts priority/weight/port/CAAFlag/CAATag
// onto the dedicated columns. Idempotent: passing an already-stripped
// value (e.g. one written natively via AddRecord) is a no-op.
func stripPDNSValueToMongoShape(rtype, value string, rec *models.DNSRecord) string {
	v := strings.TrimSpace(value)
	switch strings.ToUpper(rtype) {
	case "TXT":
		if len(v) >= 2 && strings.HasPrefix(v, "\"") && strings.HasSuffix(v, "\"") {
			return v[1 : len(v)-1]
		}
	case "MX":
		fields := strings.Fields(v)
		if len(fields) >= 2 {
			if pri, err := strconv.Atoi(fields[0]); err == nil {
				rec.Priority = &pri
				return strings.Join(fields[1:], " ")
			}
		}
	case "SRV":
		fields := strings.Fields(v)
		if len(fields) >= 4 {
			pri, e1 := strconv.Atoi(fields[0])
			weight, e2 := strconv.Atoi(fields[1])
			port, e3 := strconv.Atoi(fields[2])
			if e1 == nil && e2 == nil && e3 == nil {
				rec.Priority = &pri
				rec.Weight = &weight
				rec.Port = &port
				return strings.Join(fields[3:], " ")
			}
		}
	case "CAA":
		fields := strings.Fields(v)
		if len(fields) >= 3 {
			if flag, err := strconv.Atoi(fields[0]); err == nil {
				rec.CAAFlag = &flag
				rec.CAATag = fields[1]
				rest := strings.Join(fields[2:], " ")
				if len(rest) >= 2 && strings.HasPrefix(rest, "\"") && strings.HasSuffix(rest, "\"") {
					return rest[1 : len(rest)-1]
				}
				return rest
			}
		}
	}
	return v
}

// defaultTTLFor returns the cPanel-style default TTL for a record type
// when the caller didn't supply one. A records (and their AAAA siblings)
// default to 60 seconds because IPs are the most likely thing to change
// quickly during a migration and a long cache there hurts cutover.
// Everything else stays at 3600 (1 hour) — the historic default — so
// MX/NS/SOA/TXT records aren't churning resolver caches.
func defaultTTLFor(rtype string) int {
	switch rtype {
	case "A", "AAAA":
		return 60
	}
	return 3600
}

// bootstrapTTLFor returns the TTL used for the records the panel
// AUTO-CREATES when a fresh domain enters the system — via "Add Domain"
// in WHM, /api/v1/whm/domains POST, or the side-effects of vendor
// signup. Policy:
//
//	A / AAAA  → 30 seconds
//	everything else (CNAME, NS, MX, TXT, SPF, DKIM, DMARC, …) → 60 seconds
//
// Why deliberately short: a brand-new domain has no real-world
// resolver cache yet, so we have no propagation cost to amortise.
// Operators routinely re-point DNS in the first hours of setup
// (different IP, different mail server, MX flip to a relay, etc.) —
// long bootstrap TTLs trap the wrong value in third-party caches
// and the operator can't fix it without waiting out the TTL.
//
// Once the domain settles, the operator runs WHM → DNS → Bulk TTL
// update to lift TTLs to 3600 (1 hour) or higher for stability.
//
// IMPORTANT: this is distinct from defaultTTLFor() above, which is
// the picker default in the inline-add form (operator manually adds
// a new record after the domain is established). That stays at the
// historic 60/3600 split — the operator picking values mid-life
// of a domain has different cache costs than a fresh-domain
// bootstrap.
func bootstrapTTLFor(rtype string) int {
	switch rtype {
	case "A", "AAAA":
		return 30
	}
	return 60
}

// formatRecordValueForPDNS converts a DNSRecord row's Mongo
// representation into the on-the-wire string `pdnsutil` expects.
// Each record type has its own quirks: TXT must be wrapped in
// double quotes (pdnsutil rejects bare data starting with a letter),
// MX is `<priority> <target>` as a SINGLE argument, SRV is
// `<priority> <weight> <port> <target>`, CAA is `<flag> <tag>
// "<value>"`. The original setupMailServer / Add path hand-formats
// these, but stores the value RAW in Mongo (without the quotes /
// without the priority). Reconcile reads Mongo and reproduces the
// pdnsutil-shaped string here so the rrset writes back identically
// to a fresh add.
func formatRecordValueForPDNS(rec *models.DNSRecord) string {
	v := strings.TrimSpace(rec.Value)
	switch strings.ToUpper(rec.Type) {
	case "TXT":
		// Already quoted? Trust the caller — operators sometimes paste
		// pre-quoted DKIM strings. Otherwise wrap, escaping any
		// embedded quotes (rare but possible in DKIM concatenated
		// strings) so pdnsutil's parser sees a single quoted token.
		if strings.HasPrefix(v, "\"") && strings.HasSuffix(v, "\"") {
			return v
		}
		return "\"" + strings.ReplaceAll(v, "\"", "\\\"") + "\""
	case "MX":
		pri := 10
		if rec.Priority != nil {
			pri = *rec.Priority
		}
		return fmt.Sprintf("%d %s", pri, v)
	case "SRV":
		pri, weight, port := 0, 0, 0
		if rec.Priority != nil {
			pri = *rec.Priority
		}
		if rec.Weight != nil {
			weight = *rec.Weight
		}
		if rec.Port != nil {
			port = *rec.Port
		}
		return fmt.Sprintf("%d %d %d %s", pri, weight, port, v)
	case "CAA":
		// pdnsutil wants `<flags> <tag> "<value>"`. The panel UI stores
		// flags+tag+value all in the Value field (caa_tag/caa_flag are
		// never sent), so when CAATag is empty the row's value is ALREADY
		// the full CAA content — pass it through untouched. Only assemble
		// from the dedicated columns when CAATag was populated (records
		// healed-on-read from pdns, or a future UI that splits the fields).
		if strings.TrimSpace(rec.CAATag) == "" {
			return v
		}
		val := v
		if !strings.HasPrefix(val, "\"") {
			val = "\"" + strings.ReplaceAll(val, "\"", "\\\"") + "\""
		}
		flag := 0
		if rec.CAAFlag != nil {
			flag = *rec.CAAFlag
		}
		return fmt.Sprintf("%d %s %s", flag, rec.CAATag, val)
	default:
		return v
	}
}

// reconcileRRSet rewrites a single PowerDNS rrset to exactly the set
// of values currently in Mongo for (zone, name, type). Pulls every
// sibling row, picks the minimum TTL across them (DNS protocol stores
// TTL once per rrset — the smallest TTL wins so resolvers re-fetch on
// the tightest cadence anyone configured), formats each value into
// pdnsutil's expected on-the-wire shape (quotes for TXT, priority
// prefix for MX/SRV, flag+tag for CAA), and calls
// agent.ReplaceDNSRecordSet (or DeleteDNSRecord when zero siblings).
//
// Called by Add/Update/Delete after every Mongo write. Mongo is the
// source of truth; PowerDNS is the projection. Idempotent — safe to
// run twice or against an already-aligned zone.
func (s *DNSService) reconcileRRSet(ctx context.Context, zoneID primitive.ObjectID, domain, name, rtype string) error {
	col := s.db.Collection(database.ColDNSRecords)

	// Canonicalize the lookup name. Even if every entry point already
	// normalizes incoming user input, an OLD Mongo row left over from
	// pre-3.0.11 code can still arrive here as `ns1.zone.com.` etc.,
	// and pdnsutil treats the NAME argument as relative-to-zone — so
	// passing the FQDN shape would make pdnsutil look up
	// `ns1.zone.com.zone.com` (doubled), miss, and leave the real
	// rrset behind. Normalize once at the choke point so every caller
	// (Add, Update, Delete, by-name-fallback) gets it for free.
	name = normalizeRecordName(name, domain)

	// Pull every Mongo row whose name canonicalizes to the same
	// relative form — covers the legacy mix where Mongo carries
	// `ns1`, `ns1.zone.com`, `ns1.zone.com.` rows side-by-side.
	zoneSuffix := "." + strings.TrimSuffix(domain, ".")
	candidates := []string{name}
	if name == "@" {
		candidates = append(candidates, domain, domain+".")
	} else {
		candidates = append(candidates, name+zoneSuffix, name+zoneSuffix+".")
	}
	cur, err := col.Find(ctx, bson.M{
		"zone_id": zoneID,
		"type":    rtype,
		"name":    bson.M{"$in": candidates},
	})
	if err != nil {
		return fmt.Errorf("read siblings: %w", err)
	}
	defer cur.Close(ctx)

	var siblings []models.DNSRecord
	if err := cur.All(ctx, &siblings); err != nil {
		return fmt.Errorf("decode siblings: %w", err)
	}

	if len(siblings) == 0 {
		return agent.DeleteDNSRecord(ctx, domain, name, rtype)
	}

	values := make([]string, 0, len(siblings))
	// DNS protocol stores TTL once per rrset (RFC 2181 §5.2 — multiple
	// values at the same name+type MUST share one TTL). We pick the
	// most-recently-updated row's TTL as the rrset TTL and propagate
	// it back to every sibling Mongo row so the listing matches what
	// pdns serves. Last-write-wins matches operator intent: when you
	// change one row's TTL, you mean to change the whole rrset (you
	// can't have a per-value TTL anyway). Falls back to min if every
	// row has the same UpdatedAt (no recent edit to disambiguate),
	// then to the type default (60s for A/AAAA, 3600s otherwise).
	rrsetTTL := siblings[0].TTL
	latest := siblings[0].UpdatedAt
	for i := range siblings {
		sib := &siblings[i]
		values = append(values, formatRecordValueForPDNS(sib))
		if sib.UpdatedAt.After(latest) && sib.TTL > 0 {
			rrsetTTL = sib.TTL
			latest = sib.UpdatedAt
		}
	}
	if rrsetTTL <= 0 {
		rrsetTTL = defaultTTLFor(rtype)
	}

	// Propagate the chosen TTL to every sibling so Mongo doesn't carry
	// a stale per-row TTL the operator can't reconcile mentally.
	// Skip the write when every row already matches — keeps the
	// updated_at timestamp stable on no-op reconciles.
	mismatched := make([]primitive.ObjectID, 0)
	for i := range siblings {
		if siblings[i].TTL != rrsetTTL {
			mismatched = append(mismatched, siblings[i].ID)
		}
	}
	if len(mismatched) > 0 {
		_, _ = col.UpdateMany(ctx,
			bson.M{"_id": bson.M{"$in": mismatched}},
			bson.M{"$set": bson.M{"ttl": rrsetTTL, "updated_at": time.Now()}})
	}

	return agent.ReplaceDNSRecordSet(ctx, domain, name, rtype, fmt.Sprint(rrsetTTL), values)
}

func (s *DNSService) AddRecord(ctx context.Context, domain string, req *models.CreateRecordRequest) (*models.DNSRecord, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return nil, err
	}
	zone, err := s.GetOrCreateZone(ctx, domain)
	if err != nil {
		return nil, fmt.Errorf("zone not found: %w", err)
	}

	// Canonicalize to zone-relative — without this, an operator who
	// types `ns1.example.com.` in the form would land a Mongo row
	// with that exact string, while another typing `ns1` would land
	// a SECOND row, and pdnsutil add-record on the FQDN form would
	// double-suffix to ns1.example.com.example.com.
	req.Name = normalizeRecordName(req.Name, domain)
	if req.Name == "" {
		return nil, fmt.Errorf("name is required")
	}

	ttl := req.TTL
	if ttl == 0 {
		ttl = defaultTTLFor(req.Type)
	}

	col := s.db.Collection(database.ColDNSRecords)

	// Block exact duplicates — same zone + name + type + value. PowerDNS's
	// rrset doesn't tolerate two identical values anyway, and Mongo accepting
	// them was the entry point for the (name,type) drift the user reported:
	// click-add three times → three Mongo rows, one PowerDNS rrset value,
	// then delete falls over because the visible rows out-number the actual
	// rrset.
	dup := col.FindOne(ctx, bson.M{
		"zone_id": zone.ID,
		"name":    req.Name,
		"type":    req.Type,
		"value":   req.Value,
	})
	if dup.Err() == nil {
		return nil, fmt.Errorf("a %s record for %q with value %q already exists", req.Type, req.Name, req.Value)
	}

	now := time.Now()
	record := models.DNSRecord{
		ZoneID:    zone.ID,
		Type:      req.Type,
		Name:      req.Name,
		Value:     req.Value,
		TTL:       ttl,
		Priority:  req.Priority,
		Weight:    req.Weight,
		Port:      req.Port,
		CAAFlag:   req.CAAFlag,
		CAATag:    req.CAATag,
		CreatedAt: now,
		UpdatedAt: now,
	}

	// Insert into Mongo first so the reconcile pass below sees the new
	// row alongside any siblings. If pdns then rejects the rrset (e.g.
	// invalid value for the type) we roll the insert back so Mongo and
	// PowerDNS stay aligned.
	result, err := col.InsertOne(ctx, record)
	if err != nil {
		return nil, err
	}
	record.ID = result.InsertedID.(primitive.ObjectID)

	if err := s.reconcileRRSet(ctx, zone.ID, domain, req.Name, req.Type); err != nil {
		_, _ = col.DeleteOne(ctx, bson.M{"_id": record.ID})
		return nil, fmt.Errorf("failed to add DNS record: %w", err)
	}

	s.db.Collection(database.ColDNSZones).UpdateOne(ctx, bson.M{"_id": zone.ID}, bson.M{
		"$inc": bson.M{"serial": 1},
		"$set": bson.M{"updated_at": now},
	})

	s.fireCloudflareSync(domain)
	return &record, nil
}

// BulkAddRecords inserts N records into the zone serially. Per-item
// failure does NOT abort the batch — every entry produces an item in
// the response so the UI can render success / error inline against the
// pending row that produced it. Mirrors the SSL bulk-issue shape so
// frontends can use the same pattern.
//
// Why serial: PowerDNS's pdnsutil add-record uses an internal lock per
// zone; parallel adds would just block each other. Sequential keeps
// the per-record error surface clean and avoids race windows on the
// zone serial increment.
func (s *DNSService) BulkAddRecords(ctx context.Context, domain string, req *models.BulkRecordsRequest) (*models.BulkRecordsResponse, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return nil, err
	}
	resp := &models.BulkRecordsResponse{
		Total: len(req.Records),
		Items: make([]models.BulkRecordResultItem, 0, len(req.Records)),
	}
	for i := range req.Records {
		r := req.Records[i]
		item := models.BulkRecordResultItem{Index: i}
		rec, err := s.AddRecord(ctx, domain, &r)
		if err != nil {
			item.Success = false
			item.Error = err.Error()
			resp.Items = append(resp.Items, item)
			resp.Failed++
			continue
		}
		item.Success = true
		item.Record = rec
		resp.Items = append(resp.Items, item)
		resp.Success++
	}
	return resp, nil
}

func (s *DNSService) UpdateRecord(ctx context.Context, domain string, id string, updates map[string]interface{}) (*models.DNSRecord, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return nil, err
	}
	oid, err := primitive.ObjectIDFromHex(id)
	if err != nil {
		return nil, fmt.Errorf("invalid record ID")
	}

	col := s.db.Collection(database.ColDNSRecords)
	var existing models.DNSRecord
	if err := col.FindOne(ctx, bson.M{"_id": oid}).Decode(&existing); err != nil {
		return nil, fmt.Errorf("record not found")
	}

	newName := existing.Name
	newType := existing.Type
	newValue := existing.Value
	now := time.Now()

	setFields := bson.M{"updated_at": now}
	if v, ok := updates["name"].(string); ok {
		// Same FQDN/relative/trailing-dot collapse as AddRecord so an
		// edit that retypes the name in a different shape stays at
		// the canonical relative form.
		v = normalizeRecordName(v, domain)
		newName = v
		setFields["name"] = v
	}
	if v, ok := updates["type"].(string); ok {
		newType = v
		setFields["type"] = v
	}
	if v, ok := updates["value"].(string); ok {
		newValue = v
		setFields["value"] = v
	}
	// TTL changes flow through Mongo only; reconcileRRSet picks the
	// new min across siblings on the next replace-rrset call. We don't
	// need a local for the new value here.
	if v, ok := updates["ttl"].(float64); ok {
		setFields["ttl"] = int(v)
	}
	// Aux fields (MX/SRV priority/weight/port, CAA flag/tag) must be
	// mapped through too — otherwise reconcileRRSet re-emits the OLD
	// values from the unchanged row and an edit (e.g. MX priority) is
	// silently lost while the handler reports success. Numbers from the
	// JSON BodyParser arrive as float64; an explicit null clears the field.
	if v, ok := updates["priority"]; ok {
		if f, ok := v.(float64); ok {
			p := int(f)
			setFields["priority"] = &p
		} else if v == nil {
			setFields["priority"] = nil
		}
	}
	if v, ok := updates["weight"]; ok {
		if f, ok := v.(float64); ok {
			w := int(f)
			setFields["weight"] = &w
		} else if v == nil {
			setFields["weight"] = nil
		}
	}
	if v, ok := updates["port"]; ok {
		if f, ok := v.(float64); ok {
			p := int(f)
			setFields["port"] = &p
		} else if v == nil {
			setFields["port"] = nil
		}
	}
	if v, ok := updates["caa_flag"]; ok {
		if f, ok := v.(float64); ok {
			cf := int(f)
			setFields["caa_flag"] = &cf
		} else if v == nil {
			setFields["caa_flag"] = nil
		}
	}
	if v, ok := updates["caa_tag"].(string); ok {
		setFields["caa_tag"] = v
	}

	// Catch the "edit collapses to an existing duplicate" case: if the
	// post-edit (name, type, value) tuple already lives on a different
	// row, the edit would create a true duplicate the next reconcile
	// would silently merge. Reject up-front so the operator gets a
	// clear error instead of a vanishing row.
	if newName != existing.Name || newType != existing.Type || newValue != existing.Value {
		dup := col.FindOne(ctx, bson.M{
			"_id":     bson.M{"$ne": oid},
			"zone_id": existing.ZoneID,
			"name":    newName,
			"type":    newType,
			"value":   newValue,
		})
		if dup.Err() == nil {
			return nil, fmt.Errorf("a %s record for %q with value %q already exists", newType, newName, newValue)
		}
	}

	opts := options.FindOneAndUpdate().SetReturnDocument(options.After)
	var record models.DNSRecord
	if err := col.FindOneAndUpdate(ctx, bson.M{"_id": oid}, bson.M{"$set": setFields}, opts).Decode(&record); err != nil {
		return nil, err
	}

	// Reconcile the OLD rrset first (the edit may have removed the row
	// from it — e.g. name change), then the NEW rrset (which now owns
	// the updated value). When name+type didn't change, the second call
	// is a no-op-equivalent that just re-issues the same replace-rrset.
	if existing.Name != newName || existing.Type != newType {
		if err := s.reconcileRRSet(ctx, existing.ZoneID, domain, existing.Name, existing.Type); err != nil {
			return nil, fmt.Errorf("reconcile old rrset: %w", err)
		}
	}
	if err := s.reconcileRRSet(ctx, existing.ZoneID, domain, newName, newType); err != nil {
		return nil, fmt.Errorf("reconcile rrset: %w", err)
	}

	s.db.Collection(database.ColDNSZones).UpdateOne(ctx, bson.M{"_id": existing.ZoneID}, bson.M{
		"$inc": bson.M{"serial": 1},
		"$set": bson.M{"updated_at": now},
	})

	s.fireCloudflareSync(domain)
	return &record, nil
}

func (s *DNSService) DeleteRecord(ctx context.Context, domain string, id string) error {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return err
	}
	oid, err := primitive.ObjectIDFromHex(id)
	if err != nil {
		return fmt.Errorf("invalid record ID")
	}

	col := s.db.Collection(database.ColDNSRecords)
	var record models.DNSRecord
	if err := col.FindOne(ctx, bson.M{"_id": oid}).Decode(&record); err != nil {
		return fmt.Errorf("record not found")
	}

	// Wipe Mongo rows for the same logical record across every name
	// shape (`ns1`, `ns1.zone.com`, `ns1.zone.com.`). On a v3.0.11+ box
	// this is just the targeted row; on a zone whose Mongo state was
	// corrupted by pre-canonicalization writes, this prevents a deleted
	// record from re-appearing on the next list call (heal-on-read
	// would re-insert if the legacy row's pdns value was still served).
	canonName := normalizeRecordName(record.Name, domain)
	zoneSuffix := "." + strings.TrimSuffix(domain, ".")
	nameVariants := []string{canonName}
	if canonName == "@" {
		nameVariants = append(nameVariants, domain, domain+".")
	} else {
		nameVariants = append(nameVariants, canonName+zoneSuffix, canonName+zoneSuffix+".")
	}
	if _, err := col.DeleteMany(ctx, bson.M{
		"zone_id": record.ZoneID,
		"type":    record.Type,
		"value":   record.Value,
		"name":    bson.M{"$in": nameVariants},
	}); err != nil {
		return fmt.Errorf("failed to delete DNS record: %w", err)
	}

	// Reconcile pdns from whatever still survives in Mongo for the
	// canonical (name, type). If this was the last row, reconcileRRSet
	// falls through to DeleteDNSRecord which is now idempotent on
	// already-gone rrsets.
	if err := s.reconcileRRSet(ctx, record.ZoneID, domain, canonName, record.Type); err != nil {
		return fmt.Errorf("failed to delete DNS record: %w", err)
	}

	zone, _ := s.GetZone(ctx, domain)
	if zone != nil {
		s.db.Collection(database.ColDNSZones).UpdateOne(ctx, bson.M{"_id": zone.ID}, bson.M{
			"$inc": bson.M{"serial": 1},
			"$set": bson.M{"updated_at": time.Now()},
		})
	}

	s.fireCloudflareSync(domain)
	return nil
}

// DeleteRecordsBulk deletes several DNS records (by Mongo id) from one zone in a
// single call — the WHM "delete selected" action. Each record is removed via
// DeleteRecord (Mongo wipe + pdns rrset reconcile), so the zone stays consistent
// and the Cloudflare sync fires (debounced) once the batch settles. Failures are
// collected, not fatal, so one bad / already-gone id doesn't block the rest.
// Returns how many were deleted and which ids failed.
func (s *DNSService) DeleteRecordsBulk(ctx context.Context, domain string, ids []string) (int, []string, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return 0, nil, err
	}
	deleted := 0
	var failed []string
	for _, id := range ids {
		if strings.TrimSpace(id) == "" {
			continue
		}
		if err := s.DeleteRecord(ctx, domain, id); err != nil {
			failed = append(failed, id)
			continue
		}
		deleted++
	}
	return deleted, failed, nil
}

// DeleteRecordByNameType deletes a DNS record by name and type. Used
// as a fallback when the caller doesn't have a Mongo ObjectID — e.g.
// a stale browser tab that listed the zone BEFORE the heal-on-read
// pass backfilled Mongo. Best effort: if a Mongo row exists for
// (zone, name, type, value?), delete it; reconcile the rrset from
// surviving siblings (or remove from PowerDNS when none remain).
//
// `value` is optional. When supplied, only the row(s) matching that
// exact value are removed from Mongo (the legitimate multi-value
// rrset case the user actually has). When empty, all Mongo rows for
// (name, type) are removed and the entire rrset is dropped from
// PowerDNS — matches the WHM Delete-by-row UX which asks "delete
// this <type> record for <name>?" without showing the value.
func (s *DNSService) DeleteRecordByNameType(ctx context.Context, domain, name, rtype string, value string) error {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return err
	}
	zone, _ := s.GetZone(ctx, domain)
	col := s.db.Collection(database.ColDNSRecords)

	name = normalizeRecordName(name, domain)
	if zone != nil {
		filter := bson.M{"zone_id": zone.ID, "name": name, "type": rtype}
		if value != "" {
			// Match either Mongo's raw shape OR PowerDNS's on-the-wire
			// shape — a stale UI typing the visible (quoted/prefixed)
			// value still resolves to the right row.
			normalized := normalizeValueForMatch(rtype, value)
			filter["$or"] = []bson.M{
				{"value": value},
				{"value": normalized},
			}
		}
		_, _ = col.DeleteMany(ctx, filter)
	}

	s.fireCloudflareSync(domain)
	if zone != nil {
		return s.reconcileRRSet(ctx, zone.ID, domain, name, rtype)
	}
	return agent.DeleteDNSRecord(ctx, domain, name, rtype)
}

// UpdateRecordByNameType is the fallback path for stale UIs that send
// PUT with an all-zeros ObjectID (records that pre-dated the heal-on-
// read backfill — they had no Mongo row, listed with rec.ID=zero, and
// the next save lands here). Resolves the row by current name+type
// and applies the updates the same way UpdateRecord does, so the
// reconcile + dup guards still run.
func (s *DNSService) UpdateRecordByNameType(ctx context.Context, domain, name, rtype string, updates map[string]interface{}) (*models.DNSRecord, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return nil, err
	}
	zone, err := s.GetZone(ctx, domain)
	if err != nil || zone == nil {
		return nil, fmt.Errorf("zone not found")
	}
	name = normalizeRecordName(name, domain)
	col := s.db.Collection(database.ColDNSRecords)

	// Pick the row to edit. When the caller didn't supply an existing-
	// value hint, we can't disambiguate inside a multi-value rrset, so
	// reject — the operator should refresh the page and try again.
	filter := bson.M{"zone_id": zone.ID, "name": name, "type": rtype}
	if existing, ok := updates["existing_value"].(string); ok && existing != "" {
		filter["$or"] = []bson.M{
			{"value": existing},
			{"value": normalizeValueForMatch(rtype, existing)},
		}
	}
	count, _ := col.CountDocuments(ctx, filter)
	if count > 1 && filter["$or"] == nil {
		return nil, fmt.Errorf("multiple records share %q %s — refresh the page and try again", name, rtype)
	}
	if count == 0 {
		return nil, fmt.Errorf("record not found")
	}

	var row models.DNSRecord
	if err := col.FindOne(ctx, filter).Decode(&row); err != nil {
		return nil, fmt.Errorf("record not found")
	}
	return s.UpdateRecord(ctx, domain, row.ID.Hex(), updates)
}

// ZoneReconcileReport summarises a heal pass for the WHM operator so
// they see exactly what shifted: how many rrsets were rewritten, how
// many duplicate Mongo rows were merged into existing siblings, and
// any per-rrset failures (PowerDNS down, invalid value, etc.).
type ZoneReconcileReport struct {
	Domain               string             `json:"domain"`
	RRSetsWritten        int                `json:"rrsets_written"`
	DuplicateRowsRemoved int                `json:"duplicate_rows_removed"`
	SPFNormalized        int                `json:"spf_normalized"`
	Errors               []ZoneReconcileErr `json:"errors,omitempty"`
}

type ZoneReconcileErr struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Error string `json:"error"`
}

// ReconcileZone heals existing drift between Mongo and PowerDNS for one
// zone. Walks every (name, type) group of records in Mongo, collapses
// exact duplicates (same name+type+value rows — the failure mode
// AddRecord used to allow), then runs reconcileRRSet on each group so
// PowerDNS matches Mongo exactly. Used both from a new admin route
// (so an operator can fix the user's existing zones in one click) and
// internally during recovery flows.
//
// Idempotent: re-running on an already-aligned zone reports zero
// changes. Doesn't touch the SOA / nameserver records the panel
// manages itself — those are owned by CreateDNSZone.
func (s *DNSService) ReconcileZone(ctx context.Context, domain string) (*ZoneReconcileReport, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return nil, err
	}
	zone, err := s.GetZone(ctx, domain)
	if err != nil || zone == nil {
		return nil, fmt.Errorf("zone not found")
	}

	col := s.db.Collection(database.ColDNSRecords)
	cur, err := col.Find(ctx, bson.M{"zone_id": zone.ID})
	if err != nil {
		return nil, fmt.Errorf("read records: %w", err)
	}
	defer cur.Close(ctx)
	var rows []models.DNSRecord
	if err := cur.All(ctx, &rows); err != nil {
		return nil, fmt.Errorf("decode records: %w", err)
	}

	report := &ZoneReconcileReport{Domain: domain}

	// SPF normalization pass — rewrite this zone's bootstrap SPF that still
	// hard-codes one of THIS panel's own historical IPs (ip4:<old-box-IP>) into
	// the IP-change-proof canonical `v=spf1 a:<mailhost> ~all`. We mutate the
	// Mongo row (and the in-memory copy) HERE, before the rrset-replay pass below
	// pushes every rrset to PowerDNS — so the normalized value propagates without
	// a second write; the explicit Cloudflare sync at the end carries it to CF
	// zones. Hard-gated by the panel's own ip_history so a custom SPF, or one
	// authorising a genuine third-party sender, is never touched. This is what
	// upgrades an EXISTING domain from the old `ip4:<IP>` form when the operator
	// clicks Resync (new domain-adds already emit the canonical a: form).
	panelIPs := s.panelHistoricalIPs(ctx)
	mailHost := s.MailHost()
	if len(panelIPs) > 0 {
		for i := range rows {
			if strings.ToUpper(rows[i].Type) != "TXT" || !strings.Contains(rows[i].Value, "v=spf1") {
				continue
			}
			if newVal, ok := normalizeBootstrapSPF(rows[i].Value, mailHost, panelIPs); ok {
				_, _ = col.UpdateByID(ctx, rows[i].ID, bson.M{"$set": bson.M{"value": newVal, "updated_at": time.Now()}})
				rows[i].Value = newVal
				report.SPFNormalized++
			}
		}
	}

	// First pass: rewrite every Mongo row's name to the canonical
	// zone-relative form. Operators who typed `ns1.zone.com.` or
	// `ns1.zone.com` in the form left rows with non-canonical names;
	// future Add-by-relative would treat them as a different rrset
	// and let the operator add a duplicate. Normalize before we
	// dedup so the dedup pass collapses logical duplicates.
	for i := range rows {
		canon := normalizeRecordName(rows[i].Name, domain)
		if canon != rows[i].Name {
			_, _ = col.UpdateByID(ctx, rows[i].ID, bson.M{"$set": bson.M{"name": canon}})
			rows[i].Name = canon
		}
	}

	// Second pass: collapse exact duplicates (same name+type+value).
	// PowerDNS can't represent more than one identical value in an
	// rrset anyway, so the extra Mongo rows are pure UI noise — keep
	// the oldest (first inserted), drop the rest.
	type key struct{ name, rtype, value string }
	seen := map[key]primitive.ObjectID{}
	var dupIDs []primitive.ObjectID
	for _, r := range rows {
		k := key{r.Name, r.Type, r.Value}
		if _, exists := seen[k]; exists {
			dupIDs = append(dupIDs, r.ID)
			continue
		}
		seen[k] = r.ID
	}
	if len(dupIDs) > 0 {
		res, err := col.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": dupIDs}})
		if err != nil {
			return nil, fmt.Errorf("collapse duplicates: %w", err)
		}
		report.DuplicateRowsRemoved = int(res.DeletedCount)
	}

	// Third pass: clear any double-suffix junk PowerDNS may carry from
	// past add-record calls that received an FQDN as NAME (pdnsutil
	// treats NAME as relative-to-zone, so add-record on `ns1.zone.com`
	// produced `ns1.zone.com.zone.com`). Walk pdns's actual zone, find
	// any rrset whose name contains the zone label twice, and drop it.
	// Same cleanup the transfer pipeline does post-import — bringing
	// it into the routine reconcile means an operator can heal at
	// will without waiting for a transfer.
	parsed, _ := agent.ListZoneRecords(ctx, domain)
	doubledSuffix := "." + domain + "." + domain
	for _, p := range parsed {
		// `name` is already zone-relative from ListZoneRecords. The
		// FQDN reconstruction lets us spot double-suffix at any depth.
		fqdn := p.Name
		if fqdn == "@" {
			fqdn = domain
		} else {
			fqdn = fqdn + "." + domain
		}
		if strings.Contains(fqdn, doubledSuffix) {
			_ = agent.DeleteDNSRecord(ctx, domain, p.Name, p.Type)
		}
	}

	// Second pass: replay every rrset. Build the unique set of (name,
	// type) tuples from the surviving rows; reconcileRRSet handles the
	// per-tuple read/min-TTL/replace-rrset dance.
	type nt struct{ name, rtype string }
	tuples := map[nt]struct{}{}
	for _, r := range rows {
		tuples[nt{r.Name, r.Type}] = struct{}{}
	}
	for t := range tuples {
		if err := s.reconcileRRSet(ctx, zone.ID, domain, t.name, t.rtype); err != nil {
			report.Errors = append(report.Errors, ZoneReconcileErr{
				Name: t.name, Type: t.rtype, Error: err.Error(),
			})
			continue
		}
		report.RRSetsWritten++
	}

	s.db.Collection(database.ColDNSZones).UpdateOne(ctx, bson.M{"_id": zone.ID}, bson.M{
		"$inc": bson.M{"serial": 1},
		"$set": bson.M{"updated_at": time.Now()},
	})

	// Push to Cloudflare when the zone is CF-managed — so a Resync that normalized
	// SPF (or healed any rrset) actually reaches the authoritative CF records, not
	// just Mongo/PowerDNS. Fire-and-forget + debounced; no-op when CF is off or the
	// hook isn't wired.
	if report.SPFNormalized > 0 || report.RRSetsWritten > 0 {
		s.fireCloudflareSync(domain)
	}

	return report, nil
}

func (s *DNSService) ExportZone(ctx context.Context, domain string) (string, error) {
	if err := s.assertCallerOwnsDomain(ctx, domain); err != nil {
		return "", err
	}
	output, err := agent.ExportDNSZone(ctx, domain)
	if err != nil {
		return "", fmt.Errorf("failed to export zone: %w", err)
	}
	return output, nil
}

// SetupSubdomainMail wires mail for a SUBDOMAIN that lives inside an
// existing parent DNS zone. Unlike setupMailServer (which runs on
// fresh zone creation) we don't own a separate zone here — records
// are added into the parent, and DKIM is registered under the
// subdomain's FQDN so OpenDKIM signs outbound mail properly.
//
// Without this, creating sub.example.com and then admin@sub.example.com
// produced three silent failures that together broke subdomain email:
//   1. No MX record at `sub` in example.com's zone → external senders
//      fell back to the A record for sub.example.com. Often worked,
//      but hostname mismatch tripped SPF.
//   2. sub.example.com never entered the OpenDKIM signing.table →
//      outbound mail from this subdomain went unsigned → Gmail's
//      DMARC alignment failed → spam folder or reject.
//   3. sub.example.com was only added to virtual_mailbox_domains
//      lazily, on the first CreateMailbox call. Any inbound delivery
//      that raced a CreateMailbox bounced "Recipient address rejected:
//      Domain not found".
//
// subPart is the label under the parent (e.g. "mail" or "shop.blog").
// parentDomain is the owning zone root (e.g. "example.com").
func (s *DNSService) SetupSubdomainMail(ctx context.Context, subPart, parentDomain, serverIP string) error {
	if subPart == "" || parentDomain == "" {
		return fmt.Errorf("subPart and parentDomain are required")
	}
	fqdn := subPart + "." + parentDomain
	escFqdn := regexp.QuoteMeta(fqdn)
	escParent := regexp.QuoteMeta(parentDomain)

	// 1. DKIM. We REUSE the parent zone's key rather than minting a new
	//    selector per subdomain. Two reasons:
	//      * the parent's DKIM TXT is already published and trusted; a
	//        fresh per-subdomain TXT adds nothing and means two DNS
	//        changes whenever we rotate.
	//      * Gmail's DMARC alignment prefers the key be in the parent
	//        zone for subdomain senders — a key-per-subdomain works but
	//        produces a more complex alignment story.
	//    If the parent has no key yet (edge case — someone called
	//    SetupSubdomainMail directly against a bare zone), fall back to
	//    generating one for the subdomain so we never leave mail
	//    unsigned.
	parentKeyDir := fmt.Sprintf("/etc/opendkim/keys/%s", parentDomain)
	parentHasKey := false
	if r, err := agent.RunCommand(ctx, "test", "-f", parentKeyDir+"/mail.private"); err == nil && r != nil {
		parentHasKey = true
	}

	if parentHasKey {
		// Reuse parent's selector for signing.
		agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
			`grep -qE '^\*@%s[[:space:]]' /etc/opendkim/signing.table 2>/dev/null || echo '*@%s mail._domainkey.%s' >> /etc/opendkim/signing.table`,
			escFqdn, fqdn, parentDomain))
	} else {
		// Fallback: mint a dedicated key for the subdomain.
		keyDir := fmt.Sprintf("/etc/opendkim/keys/%s", fqdn)
		agent.RunCommand(ctx, "mkdir", "-p", keyDir)
		agent.RunCommand(ctx, "opendkim-genkey", "-s", "mail", "-d", fqdn, "-D", keyDir)
		agent.RunCommand(ctx, "chown", "-R", "opendkim:opendkim", keyDir)
		agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
			`grep -qE '^\*@%s[[:space:]]' /etc/opendkim/signing.table 2>/dev/null || echo '*@%s mail._domainkey.%s' >> /etc/opendkim/signing.table`,
			escFqdn, fqdn, fqdn))
		agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
			`grep -qE '^mail\._domainkey\.%s[[:space:]]' /etc/opendkim/key.table 2>/dev/null || echo 'mail._domainkey.%s %s:mail:%s/mail.private' >> /etc/opendkim/key.table`,
			escFqdn, fqdn, fqdn, keyDir))
	}
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		"grep -qxF '%s' /etc/opendkim/trusted.hosts 2>/dev/null || echo '%s' >> /etc/opendkim/trusted.hosts",
		fqdn, fqdn))
	agent.RunCommand(ctx, "systemctl", "restart", "opendkim")

	// 2. Postfix — accept mail for this subdomain NOW instead of lazily
	//    at CreateMailbox time. Closes the race where Postfix rejects
	//    inbound delivery in the window between domain create and
	//    mailbox create. Format is `<domain> OK` for hash: compatibility.
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		`grep -qE '^%s[[:space:]]' /etc/postfix/virtual_mailbox_domains 2>/dev/null || echo '%s OK' >> /etc/postfix/virtual_mailbox_domains`,
		escFqdn, fqdn))
	agent.RunCommand(ctx, "postmap", "/etc/postfix/virtual_mailbox_domains")
	agent.RunCommand(ctx, "systemctl", "reload", "postfix")

	// 3. DNS records in the parent zone. MX/SPF/DMARC always; DKIM TXT
	//    for the subdomain is only added when we minted a standalone
	//    key (parent-key reuse means DNS lookups for
	//    mail._domainkey.<sub>.<parent> follow the CNAME semantics —
	//    OpenDKIM itself is using the PARENT selector, so the subdomain
	//    TXT isn't required).
	//
	//    No separate mail A record — subdomain mail is delivered to the
	//    panel's single SHARED mail host (mailHostFQDN), which carries the
	//    only mail A record in its own zone.
	// Bootstrap TTL (60s for non-A) — operator runs Bulk TTL update
	// later to lift these once the subdomain has settled.
	otherTTL := fmt.Sprint(bootstrapTTLFor("MX"))
	// Shared mail host — same single MX target every domain advertises. No
	// per-subdomain (or per-parent) mail A record. Idempotently make sure that
	// host resolves, pointing at the PANEL server (not this domain's serverIP).
	mailHost := s.mailHostFQDN()
	s.ensureMailHostRecord(ctx, s.panelServerIP())
	agent.RunCommand(ctx, "pdnsutil", "add-record", parentDomain, subPart, "MX", otherTTL,
		fmt.Sprintf("10 %s", mailHost))
	agent.RunCommand(ctx, "pdnsutil", "add-record", parentDomain, subPart, "TXT", otherTTL,
		fmt.Sprintf("\"%s\"", s.canonicalSPF()))
	agent.RunCommand(ctx, "pdnsutil", "add-record", parentDomain, "_dmarc."+subPart, "TXT", otherTTL,
		fmt.Sprintf("\"v=DMARC1; p=none; rua=mailto:admin@%s\"", fqdn))

	var dkimValue string
	if !parentHasKey {
		keyDir := fmt.Sprintf("/etc/opendkim/keys/%s", fqdn)
		if r, _ := agent.RunCommand(ctx, "cat", fmt.Sprintf("%s/mail.txt", keyDir)); r != nil {
			if v := parseDKIMPublicKey(r.Output); v != "" {
				dkimValue = v
				agent.RunCommand(ctx, "pdnsutil", "add-record", parentDomain,
					"mail._domainkey."+subPart, "TXT", otherTTL,
					fmt.Sprintf("\"%s\"", v))
			}
		}
	}
	agent.RunCommand(ctx, "pdns_control", "reload")
	_ = escParent // kept for future IP-rewrite paths

	// 4. Persist to MongoDB under the parent zone's dns_records so the
	//    UI's DNS editor reflects them.
	var parentZone models.DNSZone
	if err := s.db.Collection(database.ColDNSZones).FindOne(ctx, bson.M{"domain": parentDomain}).Decode(&parentZone); err == nil {
		now := time.Now()
		recCol := s.db.Collection(database.ColDNSRecords)
		mxPri := 10
		toInsert := []interface{}{
			models.DNSRecord{ZoneID: parentZone.ID, Type: "MX", Name: subPart, Value: mailHost, TTL: bootstrapTTLFor("MX"), Priority: &mxPri, CreatedAt: now, UpdatedAt: now},
			models.DNSRecord{ZoneID: parentZone.ID, Type: "TXT", Name: subPart, Value: s.canonicalSPF(), TTL: bootstrapTTLFor("TXT"), CreatedAt: now, UpdatedAt: now},
			models.DNSRecord{ZoneID: parentZone.ID, Type: "TXT", Name: "_dmarc." + subPart, Value: fmt.Sprintf("v=DMARC1; p=none; rua=mailto:admin@%s", fqdn), TTL: bootstrapTTLFor("TXT"), CreatedAt: now, UpdatedAt: now},
		}
		if dkimValue != "" {
			toInsert = append(toInsert, models.DNSRecord{ZoneID: parentZone.ID, Type: "TXT", Name: "mail._domainkey." + subPart, Value: dkimValue, TTL: bootstrapTTLFor("TXT"), CreatedAt: now, UpdatedAt: now})
		}
		recCol.InsertMany(ctx, toInsert)
		s.db.Collection(database.ColDNSZones).UpdateOne(ctx, bson.M{"_id": parentZone.ID}, bson.M{
			"$inc": bson.M{"serial": len(toInsert)},
			"$set": bson.M{"updated_at": now},
		})
	}
	return nil
}

// setupMailServer configures DKIM, Postfix virtual domain, and adds
// mail-related DNS records (MX, SPF, DKIM, DMARC) when a new zone is created.
//
// Every idempotent-append here anchors its grep on the full record
// format. The previous `grep -q 'example.com'` patterns treated the
// domain as a substring, so adding "foo.example.com" after "example.com"
// would see the older entry and silently skip the new one — leaving
// outbound mail unsigned and inbound bouncing "Domain not found".
func (s *DNSService) setupMailServer(ctx context.Context, domain, serverIP string, zone *models.DNSZone) {
	escDom := regexp.QuoteMeta(domain)

	// 1. Generate DKIM key
	keyDir := fmt.Sprintf("/etc/opendkim/keys/%s", domain)
	agent.RunCommand(ctx, "mkdir", "-p", keyDir)
	agent.RunCommand(ctx, "opendkim-genkey", "-s", "mail", "-d", domain, "-D", keyDir)
	agent.RunCommand(ctx, "chown", "-R", "opendkim:opendkim", keyDir)

	// OpenDKIM tables — anchored to avoid the substring-match bug.
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		`grep -qE '^\*@%s[[:space:]]' /etc/opendkim/signing.table 2>/dev/null || echo '*@%s mail._domainkey.%s' >> /etc/opendkim/signing.table`,
		escDom, domain, domain))
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		`grep -qE '^mail\._domainkey\.%s[[:space:]]' /etc/opendkim/key.table 2>/dev/null || echo 'mail._domainkey.%s %s:mail:%s/mail.private' >> /etc/opendkim/key.table`,
		escDom, domain, domain, keyDir))
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		"grep -qxF '%s' /etc/opendkim/trusted.hosts 2>/dev/null || echo '%s' >> /etc/opendkim/trusted.hosts",
		domain, domain))

	// Restart OpenDKIM
	agent.RunCommand(ctx, "systemctl", "restart", "opendkim")

	// 2. Add domain to Postfix virtual_mailbox_domains. main.cf references
	// this as `hash:`, so each line must be `<domain> OK` — a bare domain
	// name triggers the "expected format: key whitespace value" warning
	// on every postmap call and eventually produces an empty .db that
	// rejects inbound mail.
	agent.RunCommand(ctx, "bash", "-c", fmt.Sprintf(
		`grep -qE '^%s[[:space:]]' /etc/postfix/virtual_mailbox_domains 2>/dev/null || echo '%s OK' >> /etc/postfix/virtual_mailbox_domains`,
		escDom, domain))
	agent.RunCommand(ctx, "postmap", "/etc/postfix/virtual_mailbox_domains")
	agent.RunCommand(ctx, "systemctl", "reload", "postfix")

	// 3. Read DKIM public key for DNS record
	dkimResult, _ := agent.RunCommand(ctx, "cat", fmt.Sprintf("%s/mail.txt", keyDir))
	dkimValue := ""
	if dkimResult != nil {
		dkimValue = parseDKIMPublicKey(dkimResult.Output)
	}

	// 4. Add mail DNS records to PowerDNS using bootstrap TTLs (60s). The MX
	// points at the panel's single SHARED mail host (mailHostFQDN) — there is
	// NO per-domain `mail.<domain>` A record any more; every domain's inbound
	// mail is delivered to the one shared host, which carries the only mail A
	// record (published by ensureMailHostRecord in its own zone). SPF/DKIM/DMARC
	// stay per-domain — they authorize/authenticate this domain's own mail.
	otherTTL := fmt.Sprint(bootstrapTTLFor("MX"))
	mailHost := s.mailHostFQDN()
	agent.RunCommand(ctx, "pdnsutil", "add-record", domain, "@", "MX", otherTTL, fmt.Sprintf("10 %s", mailHost))
	agent.RunCommand(ctx, "pdnsutil", "add-record", domain, "@", "TXT", otherTTL, fmt.Sprintf("\"v=spf1 ip4:%s ~all\"", serverIP))
	if dkimValue != "" {
		agent.RunCommand(ctx, "pdnsutil", "add-record", domain, "mail._domainkey", "TXT", otherTTL, fmt.Sprintf("\"%s\"", dkimValue))
	}
	agent.RunCommand(ctx, "pdnsutil", "add-record", domain, "_dmarc", "TXT", otherTTL, fmt.Sprintf("\"v=DMARC1; p=none; rua=mailto:admin@%s\"", domain))
	agent.RunCommand(ctx, "pdns_control", "reload")

	// Make sure the shared mail host itself resolves — its A record lives in its
	// own zone when that zone is managed here. It must point at the PANEL server
	// (panelServerIP), never at this domain's possibly-custom serverIP. Idempotent
	// + best-effort; skipped when the panel IP isn't resolvable.
	s.ensureMailHostRecord(ctx, s.panelServerIP())

	// 5. Save mail DNS records to MongoDB
	now := time.Now()
	recCol := s.db.Collection(database.ColDNSRecords)
	mxPri := 10
	mailRecords := []interface{}{
		models.DNSRecord{ZoneID: zone.ID, Type: "MX", Name: "@", Value: mailHost, TTL: bootstrapTTLFor("MX"), Priority: &mxPri, CreatedAt: now, UpdatedAt: now},
		models.DNSRecord{ZoneID: zone.ID, Type: "TXT", Name: "@", Value: s.canonicalSPF(), TTL: bootstrapTTLFor("TXT"), CreatedAt: now, UpdatedAt: now},
		models.DNSRecord{ZoneID: zone.ID, Type: "TXT", Name: "_dmarc", Value: fmt.Sprintf("v=DMARC1; p=none; rua=mailto:admin@%s", domain), TTL: bootstrapTTLFor("TXT"), CreatedAt: now, UpdatedAt: now},
	}
	if dkimValue != "" {
		mailRecords = append(mailRecords, models.DNSRecord{ZoneID: zone.ID, Type: "TXT", Name: "mail._domainkey", Value: dkimValue, TTL: bootstrapTTLFor("TXT"), CreatedAt: now, UpdatedAt: now})
	}
	recCol.InsertMany(ctx, mailRecords)

	// Update zone serial
	s.db.Collection(database.ColDNSZones).UpdateOne(ctx, bson.M{"_id": zone.ID}, bson.M{
		"$inc": bson.M{"serial": len(mailRecords)},
		"$set": bson.M{"updated_at": now},
	})
}

// EnsurePrimaryMail (re-)runs the full mail setup for an existing PRIMARY domain
// — the same MX/SPF/DKIM/DMARC + Postfix/OpenDKIM wiring CreateZone does. Used by
// the post-create "Enable Mail" action (and as a heal). Idempotent. Errors if the
// domain has no PowerDNS zone.
func (s *DNSService) EnsurePrimaryMail(ctx context.Context, domain, serverIP string) error {
	domain = strings.ToLower(strings.TrimSpace(domain))
	var zone models.DNSZone
	if err := s.db.Collection(database.ColDNSZones).FindOne(ctx, bson.M{"domain": domain}).Decode(&zone); err != nil {
		return fmt.Errorf("no DNS zone for %q — create the domain first", domain)
	}
	s.setupMailServer(ctx, domain, serverIP, &zone)
	return nil
}

// zoneExists reports whether the panel's PowerDNS holds an authoritative zone
// for an exact domain name.
func (s *DNSService) zoneExists(ctx context.Context, domain string) bool {
	n, _ := s.db.Collection(database.ColDNSZones).CountDocuments(ctx, bson.M{"domain": strings.ToLower(strings.TrimSpace(domain))})
	return n > 0
}

// readDKIMValue returns the published DKIM TXT value (`v=DKIM1; k=rsa; p=…`) for
// a domain by reading the OpenDKIM public key off disk. A subdomain reuses its
// parent's selector, so we fall back to the parent's key file. Empty when no key
// has been generated yet (mail not enabled / no mailbox created).
func (s *DNSService) readDKIMValue(ctx context.Context, domain, parent string) string {
	read := func(d string) string {
		r, err := agent.RunCommand(ctx, "cat", fmt.Sprintf("/etc/opendkim/keys/%s/mail.txt", d))
		if err != nil || r == nil {
			return ""
		}
		return parseDKIMPublicKey(r.Output)
	}
	if v := read(domain); v != "" {
		return v
	}
	if parent != "" {
		return read(parent)
	}
	return ""
}

// MailDNSSetup builds the "publish these DNS records wherever this domain's DNS
// is managed, and connect your mail app like this" bundle. It is READ-ONLY — it
// never mutates DNS or OpenDKIM — so it answers the operator's question ("my
// mailboxes are on the panel but the domain's DNS/website lives elsewhere; what
// DNS do I tell them to set up?") without side effects. The MX points every
// domain at the one shared mail host; SPF/DKIM/DMARC authenticate this domain's
// own mail. When the panel is NOT authoritative for the domain (DNS managed at
// Cloudflare / the registrar / another host), these are exactly the records to
// add there — the values are identical to what the panel would publish itself.
func (s *DNSService) MailDNSSetup(ctx context.Context, domain string) (*models.MailDNSSetup, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	if !validator.IsSafeDNSName(domain) {
		return nil, fmt.Errorf("invalid domain name %q", domain)
	}
	// Tenant scope: a vendor can only read their own domains. No-op for the
	// owner / super-admin / a non-scoped caller.
	if scope := GetCallerScope(ctx); scope != nil {
		if err := scope.AssertOwnsDomain(ctx, s.db, domain); err != nil {
			return nil, fmt.Errorf("domain %q not found", domain)
		}
	}

	mailHost := s.MailHost()
	parent := findParentDomain(ctx, s.db, domain)

	// Mail flag + a sensible example username from the domain row.
	var dom models.Domain
	mailEnabled := false
	if err := s.db.Collection(database.ColDomains).FindOne(ctx, bson.M{"domain": domain}).Decode(&dom); err == nil {
		mailEnabled = dom.Mail
	}

	dkimValue := s.readDKIMValue(ctx, domain, parent)
	mxPri := 10
	ttl := 3600

	records := []models.MailDNSRecord{
		{
			Purpose: "MX", Type: "MX", Host: "@", Name: domain,
			Value: mailHost, Priority: &mxPri, TTL: ttl, Required: true,
			Note: "Delivers inbound mail for this domain to the panel's shared mail host. If you already have other MX records, REMOVE them (or this host must be the lowest-priority one) so mail isn't delivered elsewhere.",
		},
		{
			Purpose: "SPF", Type: "TXT", Host: "@", Name: domain,
			Value: s.canonicalSPF(), TTL: ttl, Required: true,
			Note: "Authorises the shared mail host to send for this domain. Publish only ONE SPF (v=spf1) record — if one already exists, merge `a:" + mailHost + "` into it instead of adding a second.",
		},
		{
			Purpose: "DKIM", Type: "TXT", Host: "mail._domainkey", Name: "mail._domainkey." + domain,
			Value: dkimValue, TTL: ttl, Required: true,
		},
		{
			Purpose: "DMARC", Type: "TXT", Host: "_dmarc", Name: "_dmarc." + domain,
			Value: fmt.Sprintf("v=DMARC1; p=none; rua=mailto:admin@%s", domain), TTL: ttl, Required: false,
			Note: "Recommended. Starts in report-only mode (p=none); tighten to quarantine/reject once you've confirmed SPF + DKIM pass.",
		},
	}
	if dkimValue == "" {
		records[2].Note = "The DKIM key is generated the moment you enable mail on this domain (or create the first mailbox). Enable mail, then reopen this page to copy the full value."
	} else {
		records[2].Note = "Signs outbound mail so Gmail/Outlook accept it. Paste the whole value including v=DKIM1; some DNS editors split long TXT values into quoted chunks automatically."
	}

	// Informational: the shared mail host's own A record. The operator does NOT
	// publish this unless they also host the mail host's zone — Betazen already
	// publishes it. Shown so the whole picture is clear.
	if ip := s.panelServerIP(); ip != "" {
		records = append(records, models.MailDNSRecord{
			Purpose: "Mail host", Type: "A", Host: mailHost, Name: mailHost,
			Value: ip, TTL: ttl, Required: false,
			Note: "Informational only — the shared mail host already resolves (Betazen publishes this). You do NOT add it at your domain's DNS.",
		})
	}

	// Best-effort live delegation check: are the domain's real nameservers the
	// panel's? If not, the operator must publish the above at wherever they ARE.
	delegated := false
	if st, err := s.CheckPowerDNSNameservers(ctx, domain); err == nil && st != nil {
		delegated = st.Delegated
	}

	dnsHere := s.zoneExists(ctx, domain2zoneKey(domain, parent))

	summary := "Add the MX, SPF and DKIM records at whatever service manages DNS for " + domain +
		" (DMARC is recommended). Mailboxes are hosted on the panel regardless of where DNS lives; these records make inbound delivery and outbound authentication work."
	if dnsHere && delegated {
		summary = "This domain's DNS is managed on the panel and delegated here, so these records are already published for you — nothing to do. Shown for reference."
	} else if dnsHere && !delegated {
		summary = "The panel has a DNS zone for " + domain + " but the domain's live nameservers point ELSEWHERE, so the panel's copy isn't used. Publish these records at your current DNS provider."
	}

	return &models.MailDNSSetup{
		Domain:         domain,
		MailHost:       mailHost,
		DNSManagedHere: dnsHere,
		Delegated:      delegated,
		MailEnabled:    mailEnabled,
		Records:        records,
		ClientSettings: models.MailClientSettings{
			IncomingHost: mailHost, IMAPPort: 993, IMAPSecurity: "SSL/TLS",
			POP3Port: 995, POP3Security: "SSL/TLS",
			OutgoingHost: mailHost, SMTPPort: 587, SMTPSecurity: "STARTTLS",
			Username: "you@" + domain, AuthRequired: true,
		},
		Summary: summary,
	}, nil
}

// domain2zoneKey returns the zone name whose existence tells us the panel is
// authoritative for a mail name: the domain itself for a primary, or the parent
// zone for a panel-managed subdomain (subdomains have no zone of their own).
func domain2zoneKey(domain, parent string) string {
	if parent != "" {
		return parent
	}
	return domain
}

// bulkTTLAllowedTypes is the whitelist the bulk-TTL sweep accepts. SOA
// is intentionally absent — its TTL governs negative-caching behaviour
// (RFC 2308 §5) and is the zone's own "minimum" field; mass-rewriting
// it could hide propagation regressions on a dozen domains at once.
// NSEC/NSEC3/RRSIG aren't operator-edited (DNSSEC handles them) so
// they're omitted too.
var bulkTTLAllowedTypes = map[string]bool{
	"A": true, "AAAA": true, "AFSDB": true, "CAA": true, "CNAME": true,
	"DNAME": true, "DS": true, "HINFO": true, "HTTPS": true, "LOC": true,
	"MX": true, "NAPTR": true, "NS": true, "PTR": true, "RP": true,
	"SRV": true, "TXT": true,
}

// BulkUpdateTTL sweeps every zone the caller can see, re-stamps every
// record whose type is in the requested set with the new TTL, and
// reconciles each affected rrset back to PowerDNS. Used by the
// "Bulk TTL update" modal — vendor_owner runs it across the whole
// fleet; a tenant-scoped vendor runs it across their own domains only.
//
// Scoping comes for free: ListZones already filters by
// CallerScope.TenantDomains() for non-owner callers, and ListRecords
// gates each per-zone fetch through assertCallerOwnsDomain. So a
// vendor_admin who calls this endpoint can never touch another
// tenant's zones, even if they crafted a request that would have.
//
// Failure model: per-zone, not all-or-nothing. A reconciliation
// failure on one zone (e.g. PowerDNS unavailable for that name)
// records the error against just that zone and lets the rest of the
// sweep proceed. The operator gets a per-zone success/failure list
// in the response so they can retry only the failed ones.
//
// Idempotency: hitting the endpoint twice with the same TTL is a
// no-op on the second call (Mongo UpdateMany matches nothing, the
// rrset reconcile sees no TTL drift, the replace-rrset is still
// emitted but with identical values). Safe to retry.
func (s *DNSService) BulkUpdateTTL(ctx context.Context, types []string, newTTL int) (*models.BulkTTLResponse, error) {
	if len(types) == 0 {
		return nil, fmt.Errorf("at least one record type is required")
	}
	if newTTL < 30 || newTTL > 604800 {
		return nil, fmt.Errorf("ttl must be between 30 seconds and 604800 (1 week)")
	}
	// Normalize and validate types up-front so we fail fast on a typo
	// instead of silently matching nothing per zone.
	typeSet := make(map[string]bool, len(types))
	for _, t := range types {
		t = strings.ToUpper(strings.TrimSpace(t))
		if t == "" {
			continue
		}
		if t == "SOA" {
			return nil, fmt.Errorf("SOA records are zone-managed and cannot be bulk-edited; pick A/AAAA/CNAME/MX/TXT/NS/etc. instead")
		}
		if !bulkTTLAllowedTypes[t] {
			return nil, fmt.Errorf("record type %q is not supported for bulk TTL update", t)
		}
		typeSet[t] = true
	}
	if len(typeSet) == 0 {
		return nil, fmt.Errorf("at least one record type is required")
	}

	zones, err := s.ListZones(ctx)
	if err != nil {
		return nil, fmt.Errorf("list zones: %w", err)
	}

	resp := &models.BulkTTLResponse{
		DomainsConsidered: len(zones),
		Items:             make([]models.BulkTTLZoneResult, 0, len(zones)),
	}

	now := time.Now()
	for _, zone := range zones {
		item := models.BulkTTLZoneResult{Domain: zone.Domain}

		records, err := s.ListRecords(ctx, zone.Domain)
		if err != nil {
			item.Error = err.Error()
			resp.Items = append(resp.Items, item)
			continue
		}

		// Group matching records by (name, type) — that's the rrset
		// granularity PowerDNS replaces atomically. We collect Mongo
		// IDs of matching rows so a single UpdateMany flips them all.
		type rrsetKey struct{ name, rtype string }
		rrsets := make(map[rrsetKey]bool)
		matchingIDs := make([]primitive.ObjectID, 0)
		for _, r := range records {
			if !typeSet[r.Type] {
				continue
			}
			rrsets[rrsetKey{name: r.Name, rtype: r.Type}] = true
			if !r.ID.IsZero() {
				matchingIDs = append(matchingIDs, r.ID)
			}
		}

		if len(matchingIDs) == 0 {
			// Zone had nothing matching — record a clean zero-row
			// result so the UI can show "0 records in example.com"
			// instead of dropping the zone from the report entirely.
			resp.Items = append(resp.Items, item)
			continue
		}

		// One UpdateMany flips every matching row's TTL. The
		// reconcile loop below propagates that to PowerDNS.
		col := s.db.Collection(database.ColDNSRecords)
		upd, err := col.UpdateMany(ctx,
			bson.M{"_id": bson.M{"$in": matchingIDs}},
			bson.M{"$set": bson.M{"ttl": newTTL, "updated_at": now}})
		if err != nil {
			item.Error = fmt.Sprintf("mongo update: %v", err)
			resp.Items = append(resp.Items, item)
			continue
		}
		item.UpdatedCount = int(upd.ModifiedCount)
		item.RRSetsAffected = len(rrsets)

		// reconcileRRSet needs the zone's Mongo ID. GetZone honours
		// the same scope check, but we already passed via ListZones
		// + ListRecords above so a NotFound here means a heal-on-read
		// race (zone exists in PowerDNS but Mongo dns_zones row is
		// missing). Skip the reconcile for that zone — the next manual
		// edit on the records page will heal it via GetOrCreateZone.
		zoneRow, zerr := s.GetZone(ctx, zone.Domain)
		if zerr != nil || zoneRow == nil {
			item.Error = "zone metadata missing — TTL written to Mongo, PowerDNS reconcile skipped (next manual edit will heal)"
			resp.Items = append(resp.Items, item)
			resp.TotalRecordsUpdated += item.UpdatedCount
			resp.DomainsAffected++
			continue
		}

		// Push every changed rrset to PowerDNS. Per-rrset failures
		// are captured into item.Error; we keep going so a single
		// stuck name doesn't abort the whole zone's sweep.
		var firstReconcileErr string
		for k := range rrsets {
			if rerr := s.reconcileRRSet(ctx, zoneRow.ID, zone.Domain, k.name, k.rtype); rerr != nil {
				if firstReconcileErr == "" {
					firstReconcileErr = fmt.Sprintf("reconcile %s/%s: %v", k.name, k.rtype, rerr)
				}
			}
		}
		if firstReconcileErr != "" {
			item.Error = firstReconcileErr
		}

		resp.TotalRecordsUpdated += item.UpdatedCount
		resp.DomainsAffected++
		resp.Items = append(resp.Items, item)
	}

	return resp, nil
}
