package services

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// A domain's mail flag decides whether new mailboxes are allowed on it and
// whether its mail DNS is published. Two things go wrong around it, both seen
// after a server transfer:
//
//   - the flag is lost, or was never there because the domain is older than the
//     flag, so new mailboxes are refused on a domain whose mail works;
//   - subdomains created while the panel set mail up for every domain still carry
//     MX/SPF/DMARC records nobody asked for, and the transfer copied them.

// addressDomain returns the lower-case domain of a mailbox or forwarder address.
func addressDomain(v any) string {
	addr, _ := v.(string)
	return normalizeDomain(addr[strings.LastIndex(addr, "@")+1:])
}

// domainsWithMailAddresses returns every domain a mailbox or forwarder uses.
func domainsWithMailAddresses(ctx context.Context, db *mongo.Database) (map[string]bool, error) {
	used := map[string]bool{}
	for col, field := range map[string]string{database.ColMailboxes: "email", database.ColForwarders: "source"} {
		vals, err := db.Collection(col).Distinct(ctx, field, bson.M{})
		if err != nil {
			return nil, err
		}
		for _, v := range vals {
			if d := addressDomain(v); d != "" {
				used[d] = true
			}
		}
	}
	return used, nil
}

// mailOffSubdomains returns the hosted subdomains of zone that have no mail: mail
// is off on the domain AND no mailbox or forwarder uses it. Both are required
// because domains created before the mail flag existed carry no flag, yet may have
// live mailboxes. The zone's own apex is never included, nor is a name the panel
// does not host as a domain.
func mailOffSubdomains(ctx context.Context, db *mongo.Database, zone string) (map[string]bool, error) {
	off := map[string]bool{}
	cur, err := db.Collection(database.ColDomains).Find(ctx,
		bson.M{"domain": bson.M{"$regex": "\\." + regexp.QuoteMeta(zone) + "$", "$options": "i"}, "mail": bson.M{"$ne": true}},
		options.Find().SetProjection(bson.M{"domain": 1}))
	if err != nil {
		return nil, err
	}
	var rows []models.Domain
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return off, nil
	}
	used, err := domainsWithMailAddresses(ctx, db)
	if err != nil {
		return nil, err
	}
	for _, d := range rows {
		if name := normalizeDomain(d.Domain); !used[name] {
			off[name] = true
		}
	}
	return off, nil
}

// webOnlyDomains is the same decision made from a SOURCE server's exported
// domains, mailboxes and forwarders, for use before anything is imported.
func webOnlyDomains(domains, mailboxes, forwarders []map[string]any) map[string]bool {
	off := map[string]bool{}
	for _, d := range domains {
		name, _ := d["domain"].(string)
		if on, _ := d["mail"].(bool); !on && name != "" {
			off[normalizeDomain(name)] = true
		}
	}
	for _, m := range mailboxes {
		delete(off, addressDomain(m["email"]))
	}
	for _, f := range forwarders {
		delete(off, addressDomain(f["source"]))
	}
	return off
}

// panelMailShape recognises the mail records the panel itself writes, so that a
// record an operator added by hand is never mistaken for one of them.
type panelMailShape struct {
	zone     string
	mailHost string          // the shared mail host, no trailing dot
	ips      map[string]bool // this panel's own addresses, for the old ip4: SPF
}

// mxHost returns the bare host of an MX value, with or without its priority.
func mxHost(value string) string {
	f := strings.Fields(value)
	if len(f) == 0 {
		return ""
	}
	return normalizeDomain(f[len(f)-1])
}

func (p panelMailShape) isPanelMX(host, value string) bool {
	v := mxHost(value)
	return v != "" && (v == normalizeDomain(p.mailHost) || v == "mail."+host || v == "mail."+p.zone)
}

// match returns the hostname a record serves mail for, and whether the record is
// exactly what the panel generates: MX to the panel's mail host, the stock SPF,
// the stock DMARC. DKIM keys and mail.<host> addresses never match.
func (p panelMailShape) match(r models.DNSRecord) (string, bool) {
	host, ok := mailRecordHost(r, p.zone)
	if !ok {
		return "", false
	}
	txt := strings.Trim(strings.TrimSpace(r.Value), "\"")
	switch {
	case strings.EqualFold(r.Type, "MX"):
		return host, p.isPanelMX(host, r.Value)
	case !strings.EqualFold(r.Type, "TXT"):
		return host, false
	case txt == "v=DMARC1; p=none; rua=mailto:admin@"+host:
		return host, normalizeName(r.Name, p.zone) == "_dmarc."+host
	case txt == "v=spf1 a:"+strings.TrimSuffix(p.mailHost, ".")+" ~all":
		return host, true
	}
	m := bootstrapSPFRe.FindStringSubmatch(txt)
	return host, m != nil && p.ips[m[1]]
}

// customMXHosts returns the hosts whose MX points somewhere other than this panel.
// Their mail is run elsewhere, so none of their records are touched.
func (p panelMailShape) customMXHosts(recs []models.DNSRecord) map[string]bool {
	custom := map[string]bool{}
	for _, r := range recs {
		if strings.EqualFold(r.Type, "MX") {
			if host := normalizeName(r.Name, p.zone); !p.isPanelMX(host, r.Value) {
				custom[host] = true
			}
		}
	}
	return custom
}

// unusedMailRecords picks, out of one zone's records, the panel-generated mail
// records of the given web-only hosts. The zone apex is never included.
func (p panelMailShape) unusedMailRecords(recs []models.DNSRecord, webOnly map[string]bool) []models.DNSRecord {
	custom := p.customMXHosts(recs)
	var out []models.DNSRecord
	for _, r := range recs {
		if host, ok := p.match(r); ok && host != p.zone && webOnly[host] && !custom[host] {
			out = append(out, r)
		}
	}
	return out
}

// HealDomainMailFlags turns the mail flag on for every domain that clearly has
// mail here: it has a mailbox or forwarder, or it is the apex of a zone whose MX
// points at this panel. It never turns a flag off, and never turns one on because
// of a subdomain's MX alone, since those were once written for every subdomain.
// Returns the domains it changed. Safe to run at any time.
func (s *DNSService) HealDomainMailFlags(ctx context.Context) ([]string, error) {
	has, err := domainsWithMailAddresses(ctx, s.db)
	if err != nil {
		return nil, err
	}
	var zones []models.DNSZone
	cur, err := s.db.Collection(database.ColDNSZones).Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	if err := cur.All(ctx, &zones); err != nil {
		return nil, err
	}
	byID := map[primitive.ObjectID]string{}
	for _, z := range zones {
		byID[z.ID] = normalizeDomain(z.Domain)
	}
	var mx []models.DNSRecord
	cur, err = s.db.Collection(database.ColDNSRecords).Find(ctx, bson.M{"type": "MX"})
	if err != nil {
		return nil, err
	}
	if err := cur.All(ctx, &mx); err != nil {
		return nil, err
	}
	for _, r := range mx {
		zone := byID[r.ZoneID]
		p := panelMailShape{zone: zone, mailHost: s.MailHost()}
		if zone != "" && normalizeName(r.Name, zone) == zone && p.isPanelMX(zone, r.Value) {
			has[zone] = true
		}
	}

	var rows []models.Domain
	cur, err = s.db.Collection(database.ColDomains).Find(ctx, bson.M{"mail": bson.M{"$ne": true}},
		options.Find().SetProjection(bson.M{"domain": 1}))
	if err != nil {
		return nil, err
	}
	if err := cur.All(ctx, &rows); err != nil {
		return nil, err
	}
	var healed []string
	for _, d := range rows {
		if !has[normalizeDomain(d.Domain)] {
			continue
		}
		if _, err := s.db.Collection(database.ColDomains).UpdateByID(ctx, d.ID,
			bson.M{"$set": bson.M{"mail": true, "updated_at": time.Now()}}); err != nil {
			return healed, err
		}
		healed = append(healed, d.Domain)
	}
	sort.Strings(healed)
	if len(healed) > 0 {
		log.Info().Strs("domains", healed).Msg("mail flag restored on domains that have mail")
	}
	return healed, nil
}

// UnusedMailRecord is a panel-generated mail record of a subdomain with no mail.
type UnusedMailRecord struct {
	Zone   string           `json:"zone"`
	Record models.DNSRecord `json:"record"`
}

// UnusedSubdomainMail lists the panel-generated MX, SPF and DMARC records of
// hosted subdomains that have no mail. Read-only.
func (s *DNSService) UnusedSubdomainMail(ctx context.Context) ([]UnusedMailRecord, error) {
	var zones []models.DNSZone
	cur, err := s.db.Collection(database.ColDNSZones).Find(ctx, bson.M{}, options.Find().SetSort(bson.M{"domain": 1}))
	if err != nil {
		return nil, err
	}
	if err := cur.All(ctx, &zones); err != nil {
		return nil, err
	}
	ips := s.panelHistoricalIPs(ctx)
	if ip := s.panelServerIP(); ip != "" {
		ips[ip] = true
	}
	var out []UnusedMailRecord
	for _, z := range zones {
		zone := normalizeDomain(z.Domain)
		off, err := mailOffSubdomains(ctx, s.db, zone)
		if err != nil {
			return nil, err
		}
		if len(off) == 0 {
			continue
		}
		var recs []models.DNSRecord
		cur, err := s.db.Collection(database.ColDNSRecords).Find(ctx, bson.M{"zone_id": z.ID})
		if err != nil {
			return nil, err
		}
		if err := cur.All(ctx, &recs); err != nil {
			return nil, err
		}
		p := panelMailShape{zone: zone, mailHost: s.MailHost(), ips: ips}
		for _, r := range p.unusedMailRecords(recs, off) {
			out = append(out, UnusedMailRecord{Zone: zone, Record: r})
		}
	}
	return out, nil
}

// RemoveUnusedMailRecords deletes the given records from the panel and PowerDNS.
// A record PowerDNS refuses to drop is put back, so the two never disagree.
// Cloudflare is not touched. Returns how many were removed.
func (s *DNSService) RemoveUnusedMailRecords(ctx context.Context, list []UnusedMailRecord) (int, error) {
	return s.removeUnusedMailRecords(ctx, list, s.reconcileRRSet)
}

func (s *DNSService) removeUnusedMailRecords(ctx context.Context, list []UnusedMailRecord,
	project func(ctx context.Context, zoneID primitive.ObjectID, domain, name, rtype string) error) (int, error) {
	col := s.db.Collection(database.ColDNSRecords)
	removed, failed := 0, 0
	var firstErr error
	for _, u := range list {
		res, err := col.DeleteOne(ctx, bson.M{"_id": u.Record.ID})
		if err == nil && res.DeletedCount == 0 {
			continue
		}
		if err == nil {
			if err = project(ctx, u.Record.ZoneID, u.Zone, u.Record.Name, u.Record.Type); err != nil {
				if _, e := col.InsertOne(ctx, u.Record); e != nil {
					err = fmt.Errorf("%w (and the panel record could not be restored: %v)", err, e)
				}
			}
		}
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("%s %s in %s: %w", u.Record.Type, u.Record.Name, u.Zone, err)
			}
			continue
		}
		removed++
	}
	if failed > 0 {
		return removed, fmt.Errorf("%d record(s) could not be removed, first: %w", failed, firstErr)
	}
	return removed, nil
}

// sourceWebOnlyDomains asks the SOURCE panel which of its domains have no mail.
// Any read error returns an empty set: the transfer then copies every mail record
// exactly as it is, which is always the safe choice.
func (s *TransferService) sourceWebOnlyDomains(ctx context.Context, jobID, host string, port int, user, pass string) map[string]bool {
	var docs [3][]map[string]any
	for i, col := range []string{database.ColDomains, database.ColMailboxes, database.ColForwarders} {
		rows, err := agent.RemoteMongoExport(ctx, host, port, user, pass, "serverpanel", col, "{}")
		if err != nil {
			s.addLog(ctx, jobID, "info", "Could not read which source domains use mail, so every mail record is copied as it is: "+err.Error(), "dns")
			return map[string]bool{}
		}
		docs[i] = rows
	}
	off := webOnlyDomains(docs[0], docs[1], docs[2])
	// Mail already set up on THIS server for the same name counts too.
	used, err := domainsWithMailAddresses(ctx, s.db)
	if err != nil {
		return map[string]bool{}
	}
	for d := range used {
		delete(off, d)
	}
	return off
}

// zoneLineMX reads just the MX records out of a zone listing
// ("name ttl [IN] MX priority host").
func zoneLineMX(zoneData string) []models.DNSRecord {
	var out []models.DNSRecord
	for _, line := range strings.Split(zoneData, "\n") {
		f := strings.Fields(line)
		i := 2
		if len(f) > 3 && strings.EqualFold(f[i], "IN") {
			i++
		}
		if len(f) > i+1 && !strings.HasPrefix(f[0], ";") && strings.EqualFold(f[i], "MX") {
			out = append(out, models.DNSRecord{Type: "MX", Name: f[0], Value: strings.Join(f[i+1:], " ")})
		}
	}
	return out
}
