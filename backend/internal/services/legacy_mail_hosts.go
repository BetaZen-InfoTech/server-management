package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/cloudflare"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// Until v3.1.237 every domain got its own mail host: an A record mail.<domain>
// and an MX pointing at it. Since then every MX points at one shared host
// (Server Settings → Mail Hostname, default mailmx.betazeninfotech.com) and mail
// clients are told to use that name. The old mail.<domain> records stayed behind:
// a server move then leaves them on the old IP, and their certificates stop
// renewing. RetireLegacyMailHosts removes them everywhere they are kept: at
// Cloudflare, in PowerDNS and in the panel's own records.
//
// Only what is certainly the panel's own is touched: a mail.<x> name inside a
// zone of this panel, whose every address is an address this server has (or had),
// or that is an alias of the shared host. An MX that still names such a host is
// pointed at the shared host, and an SPF that names it, or the bootstrap SPF with
// an old server IP, is rewritten to the shared host as well.

// MailHostChange is one record the retirement changes.
type MailHostChange struct {
	Zone   string `json:"zone"`
	Where  string `json:"where"`  // cloudflare, powerdns or panel
	Action string `json:"action"` // delete or update
	Type   string `json:"type"`
	Name   string `json:"name"`
	From   string `json:"from"`
	To     string `json:"to,omitempty"`

	rec    zoneRec
	zoneID string
}

// LegacyMailReport is what RetireLegacyMailHosts found and did.
type LegacyMailReport struct {
	SharedHost   string                  `json:"shared_host"`
	Hosts        []string                `json:"hosts"` // the mail.<x> names retired
	Changes      []MailHostChange        `json:"changes"`
	Certs        []agent.RetiredMailCert `json:"certs"`
	CertBackup   string                  `json:"cert_backup,omitempty"`
	RecordBackup string                  `json:"record_backup,omitempty"`
	Errors       []string                `json:"errors,omitempty"`
}

// zoneRec is a record as one of the three stores holds it. Name is a lower-case
// FQDN without the trailing dot; Content is the value as stored.
type zoneRec struct {
	ID       string
	Type     string
	Name     string
	Content  string
	TTL      int
	Priority *int
	Proxied  bool
}

// zoneRecords is the content of one zone in one store.
type zoneRecords struct {
	Zone   string
	Where  string
	ZoneID string // Cloudflare zone id, or the panel's dns_zones id
	Recs   []zoneRec
}

func inZone(name, zone string) bool { return name == zone || strings.HasSuffix(name, "."+zone) }

// recordTarget is the host name a CNAME or MX value points at.
func recordTarget(typ, content string) string {
	v := strings.Trim(strings.TrimSpace(content), "\"")
	if f := strings.Fields(v); strings.EqualFold(typ, "MX") && len(f) == 2 {
		v = f[1]
	}
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(v), "."))
}

// legacyMailHosts returns the mail.<x> names of one zone that belong to the old
// per-domain model. A name with an address that is not this server's is not ours,
// whatever it is called, and stays.
func legacyMailHosts(z zoneRecords, shared string, ours, keep map[string]bool) map[string]bool {
	ourAddr, foreign := map[string]bool{}, map[string]bool{}
	for _, r := range z.Recs {
		n := r.Name
		if !strings.HasPrefix(n, "mail.") || !inZone(n, z.Zone) || n == shared || keep[n] {
			continue
		}
		switch strings.ToUpper(r.Type) {
		case "A":
			if ours[strings.TrimSpace(r.Content)] {
				ourAddr[n] = true
			} else {
				foreign[n] = true
			}
		case "CNAME":
			if t := recordTarget("CNAME", r.Content); t == shared || (strings.HasPrefix(t, "mail.") && inZone(t, z.Zone)) {
				ourAddr[n] = true
			} else {
				foreign[n] = true
			}
		}
	}
	out := map[string]bool{}
	for n := range ourAddr {
		if !foreign[n] {
			out[n] = true
		}
	}
	return out
}

// rewriteMailSPF returns the SPF value with the retired hosts replaced by the
// shared host, or the bootstrap SPF of an old server IP in its canonical form.
func rewriteMailSPF(value, shared string, ours, hosts map[string]bool) (string, bool) {
	raw := strings.TrimSpace(value)
	quoted := strings.HasPrefix(raw, "\"") && strings.HasSuffix(raw, "\"") && len(raw) > 1
	v := strings.Trim(raw, "\"")
	if strings.Contains(v, "\" \"") || !strings.HasPrefix(strings.ToLower(v), "v=spf1") {
		return "", false
	}
	next, ok := normalizeBootstrapSPF(v, shared, ours)
	if !ok {
		seen := map[string]bool{}
		var toks []string
		for _, t := range strings.Fields(v) {
			if lt := strings.ToLower(t); strings.HasPrefix(lt, "a:") && hosts[strings.TrimSuffix(lt[2:], ".")] {
				t = "a:" + shared
			}
			if !seen[strings.ToLower(t)] {
				seen[strings.ToLower(t)] = true
				toks = append(toks, t)
			}
		}
		next = strings.Join(toks, " ")
		if next == v {
			return "", false
		}
	}
	if quoted {
		next = "\"" + next + "\""
	}
	return next, true
}

// planMailHostRetire works out the changes for one zone, given every retired
// host of every zone (a subdomain zone can point its MX at the parent's host).
func planMailHostRetire(z zoneRecords, shared string, ours, hosts map[string]bool) []MailHostChange {
	hasShared, txt := map[string]bool{}, map[string]bool{}
	txtKey := func(name, v string) string {
		return name + "|" + strings.ToLower(strings.Trim(strings.TrimSpace(v), "\""))
	}
	for _, r := range z.Recs {
		if strings.EqualFold(r.Type, "MX") && recordTarget("MX", r.Content) == shared {
			hasShared[r.Name] = true
		}
		if strings.EqualFold(r.Type, "TXT") {
			txt[txtKey(r.Name, r.Content)] = true
		}
	}
	var out []MailHostChange
	add := func(r zoneRec, action, to string) {
		out = append(out, MailHostChange{Zone: z.Zone, Where: z.Where, Action: action, Type: strings.ToUpper(r.Type),
			Name: r.Name, From: r.Content, To: to, rec: r, zoneID: z.ZoneID})
	}
	for _, r := range z.Recs {
		switch t := strings.ToUpper(r.Type); {
		case (t == "A" || t == "AAAA" || t == "CNAME") && hosts[r.Name]:
			add(r, "delete", "")
		case t == "MX" && hosts[recordTarget("MX", r.Content)]:
			if hasShared[r.Name] {
				add(r, "delete", "")
			} else {
				hasShared[r.Name] = true
				add(r, "update", shared)
			}
		case t == "TXT":
			if next, ok := rewriteMailSPF(r.Content, shared, ours, hosts); ok {
				// Two SPF records make SPF fail: when the right one is already
				// there, the old one goes.
				if k := txtKey(r.Name, next); txt[k] {
					add(r, "delete", "")
				} else {
					txt[k] = true
					add(r, "update", next)
				}
			}
		}
	}
	return out
}

// mxValueFor writes the shared host as the store expects an MX value.
func mxValueFor(where, old, shared string) string {
	switch where {
	case "powerdns":
		if f := strings.Fields(strings.TrimSpace(old)); len(f) == 2 {
			return f[0] + " " + shared + "."
		}
		return "10 " + shared + "."
	case "panel":
		return shared + "."
	}
	return shared
}

// RetireLegacyMailHosts finds, and with apply removes, the per-domain mail hosts.
// cf may be nil. sharedHost is the panel's mail hostname.
func RetireLegacyMailHosts(ctx context.Context, db *mongo.Database, cf *CloudflareService, sharedHost string, apply bool) (*LegacyMailReport, error) {
	shared := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(sharedHost), "."))
	if shared == "" {
		return nil, fmt.Errorf("the shared mail hostname is not set")
	}
	current, former := PanelServerIPs(ctx, db)
	if current == "" {
		return nil, fmt.Errorf("this panel's own IP is not recorded yet; start the panel once first")
	}
	ours := map[string]bool{current: true}
	for ip := range former {
		ours[ip] = true
	}
	keep := map[string]bool{shared: true}
	if cur, err := db.Collection(database.ColDomains).Find(ctx, bson.M{}); err == nil {
		var ds []struct {
			Domain string `bson:"domain"`
		}
		if cur.All(ctx, &ds) == nil {
			for _, d := range ds {
				keep[normalizeDomain(d.Domain)] = true
			}
		}
	}
	rep := &LegacyMailReport{SharedHost: shared}
	zones := loadMailHostZones(ctx, db, cf, rep)

	hosts := map[string]bool{}
	for _, z := range zones {
		for h := range legacyMailHosts(z, shared, ours, keep) {
			hosts[h] = true
		}
	}
	for h := range hosts {
		rep.Hosts = append(rep.Hosts, h)
	}
	sort.Strings(rep.Hosts)
	for _, z := range zones {
		rep.Changes = append(rep.Changes, planMailHostRetire(z, shared, ours, hosts)...)
	}

	// DNS first: it is what mail and Let's Encrypt look at, and it is quick.
	if apply && len(rep.Changes) > 0 {
		// A copy of every record before it changes, so any of them can be put back.
		blob, err := json.MarshalIndent(rep.Changes, "", "  ")
		if err == nil {
			if err = os.MkdirAll(mailHostBackupDir, 0o700); err == nil {
				p := filepath.Join(mailHostBackupDir, fmt.Sprintf("mail-host-records-%d.json", time.Now().Unix()))
				if err = os.WriteFile(p, blob, 0o600); err == nil {
					rep.RecordBackup = p
				}
			}
		}
		if err != nil {
			return rep, fmt.Errorf("could not save a copy of the records first, so none was changed: %w", err)
		}
		applyMailHostChanges(ctx, db, cf, rep)
	}

	certs, backup, err := agent.RetireMailHostCerts(ctx, keep, apply)
	rep.Certs, rep.CertBackup = certs, backup
	if err != nil {
		rep.Errors = append(rep.Errors, err.Error())
	}
	return rep, nil
}

// mailHostBackupDir holds the copies RetireLegacyMailHosts saves first.
var mailHostBackupDir = "/var/backups/bzpanel"

// loadMailHostZones reads every zone from the three stores.
func loadMailHostZones(ctx context.Context, db *mongo.Database, cf *CloudflareService, rep *LegacyMailReport) []zoneRecords {
	var out []zoneRecords
	var zs []models.DNSZone
	if cur, err := db.Collection(database.ColDNSZones).Find(ctx, bson.M{}); err == nil {
		_ = cur.All(ctx, &zs)
	} else {
		rep.Errors = append(rep.Errors, "panel zones: "+err.Error())
	}

	// The panel's own records.
	for _, z := range zs {
		domain := normalizeDomain(z.Domain)
		cur, err := db.Collection(database.ColDNSRecords).Find(ctx, bson.M{"zone_id": z.ID})
		if err != nil {
			continue
		}
		var recs []models.DNSRecord
		if cur.All(ctx, &recs) != nil {
			continue
		}
		zr := zoneRecords{Zone: domain, Where: "panel", ZoneID: z.ID.Hex()}
		for _, r := range recs {
			zr.Recs = append(zr.Recs, zoneRec{ID: r.ID.Hex(), Type: r.Type, Name: normalizeName(r.Name, domain),
				Content: r.Value, TTL: r.TTL, Priority: r.Priority})
		}
		out = append(out, zr)
	}

	// Cloudflare.
	if cf != nil {
		if provider, _, err := cf.providerFor(ctx); err == nil {
			for _, z := range zs {
				if z.Provider != "cloudflare" || z.CloudflareZoneID == "" || (z.CloudflareEnabled != nil && !*z.CloudflareEnabled) {
					continue
				}
				recs, err := provider.ListRecords(ctx, z.CloudflareZoneID)
				if err != nil {
					rep.Errors = append(rep.Errors, fmt.Sprintf("cloudflare %s: %v", z.Domain, err))
					continue
				}
				zr := zoneRecords{Zone: normalizeDomain(z.Domain), Where: "cloudflare", ZoneID: z.CloudflareZoneID}
				for _, r := range recs {
					zr.Recs = append(zr.Recs, zoneRec{ID: r.ID, Type: r.Type, Name: normalizeDomain(r.Name),
						Content: r.Content, TTL: r.TTL, Priority: r.Priority, Proxied: r.Proxied})
				}
				out = append(out, zr)
			}
		} else if err != ErrCloudflareDisabled && err != ErrCloudflareNoToken {
			rep.Errors = append(rep.Errors, "cloudflare: "+err.Error())
		}
	}

	// PowerDNS.
	if r, err := agent.RunCommand(ctx, "pdnsutil", "list-all-zones"); err == nil && r != nil {
		for _, zone := range strings.Fields(r.Output) {
			zone = normalizeDomain(zone)
			if !strings.Contains(zone, ".") {
				continue
			}
			lr, err := agent.RunCommand(ctx, "pdnsutil", "list-zone", zone)
			if err != nil || lr == nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("powerdns %s: %v", zone, err))
				continue
			}
			zr := zoneRecords{Zone: zone, Where: "powerdns"}
			for _, line := range strings.Split(lr.Output, "\n") {
				m := pdnsZoneLine.FindStringSubmatch(strings.TrimSpace(line))
				if m == nil {
					continue
				}
				ttl := 0
				fmt.Sscan(m[2], &ttl)
				zr.Recs = append(zr.Recs, zoneRec{Type: strings.ToUpper(m[3]), Name: normalizeDomain(m[1]),
					Content: strings.TrimSpace(m[4]), TTL: ttl})
			}
			out = append(out, zr)
		}
	}
	return out
}

// applyMailHostChanges writes the planned changes; the errors go in the report.
func applyMailHostChanges(ctx context.Context, db *mongo.Database, cf *CloudflareService, rep *LegacyMailReport) {
	fail := func(c MailHostChange, err error) {
		rep.Errors = append(rep.Errors, fmt.Sprintf("%s %s %s %s: %v", c.Where, c.Action, c.Type, c.Name, err))
	}
	var provider DNSProvider
	if cf != nil {
		provider, _, _ = cf.providerFor(ctx)
	}
	type rrset struct{ zone, name, typ string }
	pdns := map[rrset][]MailHostChange{}
	var pdnsOrder []rrset

	for _, c := range rep.Changes {
		switch c.Where {
		case "cloudflare":
			if provider == nil {
				fail(c, ErrCloudflareDisabled)
				continue
			}
			zoneID := c.zoneID
			var err error
			if c.Action == "delete" {
				err = provider.DeleteRecord(ctx, zoneID, c.rec.ID)
			} else {
				p := cloudflare.RecordParams{Type: c.Type, Name: c.Name, TTL: c.rec.TTL, Priority: c.rec.Priority, Content: c.To}
				if c.Type == "MX" {
					p.Content = mxValueFor("cloudflare", c.From, c.To)
				}
				_, err = provider.UpdateRecord(ctx, zoneID, c.rec.ID, p)
			}
			if err != nil {
				fail(c, err)
			}
		case "panel":
			id, err := primitive.ObjectIDFromHex(c.rec.ID)
			if err != nil {
				continue
			}
			col := db.Collection(database.ColDNSRecords)
			if c.Action == "delete" {
				_, err = col.DeleteOne(ctx, bson.M{"_id": id})
			} else {
				to := c.To
				if c.Type == "MX" {
					to = mxValueFor("panel", c.From, c.To)
				}
				_, err = col.UpdateOne(ctx, bson.M{"_id": id}, bson.M{"$set": bson.M{"value": to}})
			}
			if err != nil {
				fail(c, err)
			}
		case "powerdns":
			k := rrset{c.Zone, c.Name, c.Type}
			if _, seen := pdns[k]; !seen {
				pdnsOrder = append(pdnsOrder, k)
			}
			pdns[k] = append(pdns[k], c)
		}
	}

	// PowerDNS works per rrset: rebuild each changed one from the zone listing.
	if len(pdnsOrder) == 0 {
		return
	}
	listing := map[string][]zoneRec{}
	for _, k := range pdnsOrder {
		if _, ok := listing[k.zone]; ok {
			continue
		}
		lr, err := agent.RunCommand(ctx, "pdnsutil", "list-zone", k.zone)
		if err != nil || lr == nil {
			continue
		}
		for _, line := range strings.Split(lr.Output, "\n") {
			if m := pdnsZoneLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
				ttl := 0
				fmt.Sscan(m[2], &ttl)
				listing[k.zone] = append(listing[k.zone], zoneRec{Type: strings.ToUpper(m[3]), Name: normalizeDomain(m[1]),
					Content: strings.TrimSpace(m[4]), TTL: ttl})
			}
		}
	}
	for _, k := range pdnsOrder {
		changed := map[string]MailHostChange{}
		for _, c := range pdns[k] {
			changed[c.From] = c
		}
		var values []string
		ttl := 0
		for _, r := range listing[k.zone] {
			if r.Name != k.name || r.Type != k.typ {
				continue
			}
			ttl = r.TTL
			v := r.Content
			if c, ok := changed[v]; ok {
				if c.Action == "delete" {
					continue
				}
				v = c.To
				if c.Type == "MX" {
					v = mxValueFor("powerdns", c.From, c.To)
				}
			}
			if !containsString(values, v) {
				values = append(values, v)
			}
		}
		if ttl == 0 {
			ttl = 300
		}
		if err := agent.ReplaceDNSRecordSet(ctx, k.zone, pdnsRelName(k.name, k.zone), k.typ, fmt.Sprint(ttl), values); err != nil {
			fail(pdns[k][0], err)
		}
	}
}
