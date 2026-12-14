package services

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/cloudflare"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// This file holds what a server move needs to know about IP addresses: which
// addresses belong to the old server, how a PowerDNS zone is moved off them, and
// how a left-over second A record at Cloudflare is recognised.

// ---- PowerDNS ---------------------------------------------------------------

// pdnsZoneLine matches one line of `pdnsutil list-zone`: name ttl IN TYPE value.
var pdnsZoneLine = regexp.MustCompile(`^(\S+)\s+(\d+)\s+IN\s+(\S+)\s+(.+)$`)

// pdnsRelName turns an owner name from `pdnsutil list-zone` into the relative
// name pdnsutil expects as an argument. list-zone prints full names, with or
// without the trailing dot depending on the version, and pdnsutil appends the
// zone to whatever it is given: passing "new.example.com" writes
// "new.example.com.example.com" and leaves the real record unchanged.
func pdnsRelName(name, zone string) string {
	n := strings.TrimSuffix(strings.TrimSpace(name), ".")
	z := strings.TrimSuffix(strings.TrimSpace(zone), ".")
	if n == "" || n == "@" || strings.EqualFold(n, z) {
		return "@"
	}
	if cut := len(n) - len(z) - 1; cut > 0 && strings.EqualFold(n[cut:], "."+z) {
		return n[:cut]
	}
	return n
}

// rrsetChange is the wanted state of one PowerDNS rrset; no values = remove it.
type rrsetChange struct {
	Name, Type, TTL string
	Values          []string
	Changed         int // how many values were replaced
}

// planZoneIPSwap works out which rrsets of a zone must change when the server
// moves: A values oldIP→newIP, AAAA values oldIP6→newIP6 (when known) and the
// ip4: token of SPF records. The other values and the TTL of each rrset are kept,
// because replace-rrset drops every value it is not given. It also removes the
// doubled names ("new.example.com.example.com") that older versions wrote.
func planZoneIPSwap(zoneText, zone, oldIP, newIP, oldIP6, newIP6 string) []rrsetChange {
	type key struct{ name, typ string }
	sets := map[key]*rrsetChange{}
	var order []key
	doubled := "." + strings.ToLower(zone) + "." + strings.ToLower(zone)
	spfRe := spfIPRegexp(oldIP)

	for _, line := range strings.Split(zoneText, "\n") {
		m := pdnsZoneLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		typ, value := strings.ToUpper(m[3]), strings.TrimSpace(m[4])
		if typ != "A" && typ != "AAAA" && typ != "TXT" {
			continue
		}
		k := key{pdnsRelName(m[1], zone), typ}
		set := sets[k]
		if set == nil {
			set = &rrsetChange{Name: k.name, Type: typ, TTL: m[2]}
			sets[k] = set
			order = append(order, k)
		}
		fqdn := "." + strings.ToLower(strings.TrimSuffix(m[1], "."))
		if strings.HasSuffix(fqdn, doubled) {
			set.Changed++ // keep Values empty: the whole rrset goes
			continue
		}
		next := value
		switch {
		case typ == "A" && value == oldIP:
			next = newIP
		case typ == "AAAA" && oldIP6 != "" && newIP6 != "" && strings.EqualFold(value, oldIP6):
			next = newIP6
		case typ == "TXT" && strings.Contains(value, "v=spf1"):
			next = spfRe.ReplaceAllString(value, "ip4:"+newIP+"$1")
		}
		if next != value {
			set.Changed++
		}
		if !containsString(set.Values, next) {
			set.Values = append(set.Values, next)
		}
	}

	var out []rrsetChange
	for _, k := range order {
		if sets[k].Changed > 0 {
			out = append(out, *sets[k])
		}
	}
	return out
}

// spfIPRegexp matches ip4:<ip> and ip4:<ip>/NN, but not a longer address that
// merely starts the same (1.2.3.4 must not match 1.2.3.40).
func spfIPRegexp(ip string) *regexp.Regexp {
	return regexp.MustCompile(`ip4:` + regexp.QuoteMeta(ip) + `(/\d{1,3})?\b`)
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// applyZoneIPSwap runs planZoneIPSwap against the live zone. It returns the
// number of A, AAAA and SPF values moved, and the first error PowerDNS gave.
func applyZoneIPSwap(ctx context.Context, zone, oldIP, newIP, oldIP6, newIP6 string) (a, aaaa, spf int, firstErr error) {
	zr, err := agent.RunCommand(ctx, "pdnsutil", "list-zone", zone)
	if err != nil || zr == nil {
		return 0, 0, 0, fmt.Errorf("list zone %s: %v", zone, err)
	}
	for _, c := range planZoneIPSwap(zr.Output, zone, oldIP, newIP, oldIP6, newIP6) {
		args := []string{"delete-rrset", zone, c.Name, c.Type}
		if len(c.Values) > 0 {
			args = append([]string{"replace-rrset", zone, c.Name, c.Type, c.TTL}, c.Values...)
		}
		if _, err := agent.RunCommand(ctx, "pdnsutil", args...); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s %s %s: %w", zone, c.Name, c.Type, err)
			}
			continue
		}
		if len(c.Values) == 0 {
			continue
		}
		switch c.Type {
		case "A":
			a += c.Changed
		case "AAAA":
			aaaa += c.Changed
		case "TXT":
			spf += c.Changed
		}
	}
	return a, aaaa, spf, firstErr
}

// dropDuplicateARows removes the second copy of a panel A row that says the same
// as another one (same zone, same host, same IP). The rows appear when a record
// was listed with both the old and the new IP and the old one has just been moved.
func dropDuplicateARows(ctx context.Context, db *mongo.Database, ip string) (int64, error) {
	zones := map[string]string{}
	cur, err := db.Collection(database.ColDNSZones).Find(ctx, bson.M{})
	if err != nil {
		return 0, err
	}
	var zs []models.DNSZone
	if err := cur.All(ctx, &zs); err != nil {
		return 0, err
	}
	for _, z := range zs {
		zones[z.ID.Hex()] = normalizeDomain(z.Domain)
	}
	cur, err = db.Collection(database.ColDNSRecords).Find(ctx, bson.M{"type": "A", "value": ip})
	if err != nil {
		return 0, err
	}
	var recs []models.DNSRecord
	if err := cur.All(ctx, &recs); err != nil {
		return 0, err
	}
	// The row linked to Cloudflare is the one to keep, then the oldest.
	sort.SliceStable(recs, func(i, j int) bool {
		if li, lj := recs[i].CloudflareRecordID != "", recs[j].CloudflareRecordID != ""; li != lj {
			return li
		}
		return recs[i].ID.Hex() < recs[j].ID.Hex()
	})
	seen := map[string]bool{}
	var extra bson.A
	for _, r := range recs {
		domain := zones[r.ZoneID.Hex()]
		if domain == "" {
			continue
		}
		k := r.ZoneID.Hex() + "|" + normalizeName(r.Name, domain)
		if seen[k] {
			extra = append(extra, r.ID)
		}
		seen[k] = true
	}
	if len(extra) == 0 {
		return 0, nil
	}
	res, err := db.Collection(database.ColDNSRecords).DeleteMany(ctx, bson.M{"_id": bson.M{"$in": extra}})
	if err != nil {
		return 0, err
	}
	return res.DeletedCount, nil
}

// inferOldServerIPv6 guesses the old server's IPv6 from the AAAA records of names
// whose A record is this server (before or after the move). Looking only at those
// names keeps an AAAA that points somewhere else out of it.
func inferOldServerIPv6(ctx context.Context, db *mongo.Database, oldIP, newIP string) string {
	cur, err := db.Collection(database.ColDNSRecords).Find(ctx, bson.M{"type": bson.M{"$in": bson.A{"A", "AAAA"}}})
	if err != nil {
		return ""
	}
	var recs []models.DNSRecord
	if err := cur.All(ctx, &recs); err != nil {
		return ""
	}
	ours := map[string]bool{}
	for _, r := range recs {
		if r.Type == "A" && (r.Value == oldIP || r.Value == newIP) {
			ours[r.ZoneID.Hex()+"|"+r.Name] = true
		}
	}
	count := map[string]int{}
	best := ""
	for _, r := range recs {
		if r.Type != "AAAA" || !ours[r.ZoneID.Hex()+"|"+r.Name] {
			continue
		}
		v := strings.TrimSpace(r.Value)
		count[v]++
		if best == "" || count[v] > count[best] || (count[v] == count[best] && v < best) {
			best = v
		}
	}
	return best
}

// ---- which addresses are ours -----------------------------------------------

// sourceServerIPs returns the public addresses of the server being migrated: the
// address it was reached on, its own SERVER_IP and every public address on its
// network cards. A zone's main A record is NOT evidence: it can point at another
// machine on purpose.
func sourceServerIPs(ctx context.Context, host string, port int, user, pass string) map[string]bool {
	out := ""
	if r, err := agent.SSHCommand(ctx, host, port, user, pass,
		`grep -h '^SERVER_IP=' /opt/serverpanel/.env 2>/dev/null | cut -d= -f2-; hostname -I 2>/dev/null`); err == nil && r != nil {
		out = r.Output
	}
	ips := parseServerIPs(host + " " + out)
	if net.ParseIP(strings.TrimSpace(host)) == nil {
		if addrs, err := net.DefaultResolver.LookupHost(ctx, host); err == nil {
			for ip := range parseServerIPs(strings.Join(addrs, " ")) {
				ips[ip] = true
			}
		}
	} else {
		// The address the operator typed counts even when it is a private one.
		ips[strings.TrimSpace(host)] = true
	}
	return ips
}

// parseServerIPs picks the public IPv4 addresses out of free text.
func parseServerIPs(text string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(" \t\r\n,\"'", r) }) {
		ip := net.ParseIP(f)
		if ip == nil || ip.To4() == nil || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			continue
		}
		out[ip.To4().String()] = true
	}
	return out
}

// moveServerRecord returns a source record's value as it must be on the new
// server: an A value or SPF ip4: token that is one of the old server's addresses
// becomes destIP. Every other address is somebody else's and stays as it is.
func moveServerRecord(recType, value string, srcIPs map[string]bool, destIP string) string {
	if destIP == "" {
		return value
	}
	switch {
	case recType == "A" && srcIPs[value]:
		return destIP
	case recType == "TXT" && strings.Contains(value, "v=spf1"):
		for ip := range srcIPs {
			value = spfIPRegexp(ip).ReplaceAllString(value, "ip4:"+destIP+"$1")
		}
	}
	return value
}

// PanelServerIPs returns the current address of this panel and the set of
// addresses it was served from before (the current one is never in the set).
func PanelServerIPs(ctx context.Context, db *mongo.Database) (current string, former map[string]bool) {
	former = map[string]bool{}
	var srv models.Server
	if err := db.Collection(database.ColServers).FindOne(ctx, bson.M{}).Decode(&srv); err != nil {
		return "", former
	}
	current = strings.TrimSpace(srv.CurrentIP)
	for _, ip := range append([]string{srv.PreviousIP}, ipHistoryIPs(srv.IPHistory)...) {
		if ip = strings.TrimSpace(ip); ip != "" && ip != current {
			former[ip] = true
		}
	}
	return current, former
}

// RememberFormerServerIPs adds addresses this panel used to have to the history.
// Each server starts with an empty history, so without this a move would forget
// every address before the last one.
func RememberFormerServerIPs(ctx context.Context, db *mongo.Database, ips []string, reason string) (int, error) {
	current, former := PanelServerIPs(ctx, db)
	if current == "" {
		return 0, nil
	}
	var entries bson.A
	for _, ip := range ips {
		p := net.ParseIP(strings.TrimSpace(ip))
		if p == nil || p.To4() == nil || p.String() == current || former[p.String()] {
			continue
		}
		former[p.String()] = true
		entries = append(entries, models.IPHistoryEntry{IP: p.String(), SetAt: time.Now(), Reason: reason})
	}
	if len(entries) == 0 {
		return 0, nil
	}
	_, err := db.Collection(database.ColServers).UpdateOne(ctx, bson.M{}, bson.M{
		"$push": bson.M{"ip_history": bson.M{"$each": entries, "$position": 0}},
	})
	return len(entries), err
}

// carryServerIPHistory copies the source panel's former addresses into this
// panel's history.
func (s *TransferService) carryServerIPHistory(ctx context.Context, jobID, host string, port int, user, pass string) {
	docs, err := agent.RemoteMongoExport(ctx, host, port, user, pass, "serverpanel", database.ColServers, "{}")
	if err != nil || len(docs) == 0 {
		return // an older or foreign panel keeps no history
	}
	n, err := RememberFormerServerIPs(ctx, s.db, serverDocIPs(docs[0]), "transferred history")
	if err != nil {
		s.addLog(ctx, jobID, "warn", "Could not save the old server's former IPs: "+err.Error(), "dns")
	} else if n > 0 {
		s.addLog(ctx, jobID, "info", fmt.Sprintf("Remembered %d former server IP(s) from the source", n), "dns")
	}
}

// serverDocIPs lists every address in an exported servers document.
func serverDocIPs(doc map[string]any) []string {
	var out []string
	add := func(v any) {
		if ip, ok := v.(string); ok && strings.TrimSpace(ip) != "" {
			out = append(out, strings.TrimSpace(ip))
		}
	}
	if hist, ok := doc["ip_history"].([]any); ok {
		for _, h := range hist {
			if e, ok := h.(map[string]any); ok {
				add(e["ip"])
			}
		}
	}
	add(doc["previous_ip"])
	add(doc["current_ip"])
	return out
}

// ---- Cloudflare ---------------------------------------------------------------

// StaleIPRecord is a Cloudflare A record that points at an old server.
type StaleIPRecord struct {
	Zone, ZoneID, RecordID, Name, IP string
	Proxied                          bool
	// Duplicate is true when the same name also has this server's IP. Cloudflare
	// then hands out both, so part of the visits fail; removing the old one is safe.
	// When false the old IP is the name's only address, so it is reported only.
	Duplicate bool
	// Mail marks the mail.<domain> host of a domain whose mail this panel runs. Its
	// only address can be corrected: the mailboxes are certainly on this server.
	Mail bool
	ttl  int
}

// StaleServerIPRecords lists the Cloudflare A records that point at one of oldIPs
// in every Cloudflare zone of this panel. Records the panel itself has with that
// address are left out, and so are mail hosts of domains whose mail is elsewhere. Zones that could not be read are returned
// as errors, so "nothing found" is never a guess.
func (s *CloudflareService) StaleServerIPRecords(ctx context.Context, oldIPs map[string]bool, currentIP string) ([]StaleIPRecord, []error, error) {
	if currentIP == "" || len(oldIPs) == 0 {
		return nil, nil, nil
	}
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return nil, nil, err
	}
	cur, err := s.db.Collection(database.ColDNSZones).Find(ctx, bson.M{
		"provider":           "cloudflare",
		"cf_zone_id":         bson.M{"$nin": bson.A{nil, ""}},
		"cloudflare_enabled": bson.M{"$ne": false},
	})
	if err != nil {
		return nil, nil, err
	}
	var zones []models.DNSZone
	if err := cur.All(ctx, &zones); err != nil {
		return nil, nil, err
	}
	var out []StaleIPRecord
	var zoneErrs []error
	for _, z := range zones {
		recs, err := provider.ListRecords(ctx, z.CloudflareZoneID)
		if err != nil {
			zoneErrs = append(zoneErrs, fmt.Errorf("%s: %w", z.Domain, err))
			continue
		}
		local, err := s.localRecords(ctx, z.Domain)
		if err != nil {
			zoneErrs = append(zoneErrs, fmt.Errorf("%s: %w", z.Domain, err))
			continue
		}
		domain := normalizeDomain(z.Domain)
		wanted, mailHere := map[string]bool{}, false
		for _, r := range local {
			mailHere = mailHere || strings.EqualFold(r.Type, "MX")
			if strings.EqualFold(r.Type, "A") {
				wanted[normalizeName(r.Name, domain)+"|"+strings.TrimSpace(r.Value)] = true
			}
		}
		onCurrent := map[string]bool{}
		for _, r := range recs {
			if strings.EqualFold(r.Type, "A") && strings.TrimSpace(r.Content) == currentIP {
				onCurrent[normalizeName(r.Name, domain)] = true
			}
		}
		for _, r := range recs {
			ip, name := strings.TrimSpace(r.Content), normalizeName(r.Name, domain)
			if !strings.EqualFold(r.Type, "A") || !oldIPs[ip] || ip == currentIP ||
				wanted[name+"|"+ip] {
				continue
			}
			mail := isMailRecord(r.Type, r.Name, r.Content, "")
			if mail && !mailHere {
				continue
			}
			out = append(out, StaleIPRecord{Zone: domain, ZoneID: z.CloudflareZoneID, RecordID: r.ID,
				Name: name, IP: ip, Proxied: r.Proxied, Duplicate: onCurrent[name], Mail: mail, ttl: r.TTL})
			if mail {
				onCurrent[name] = true // the first is corrected, so any other is a duplicate
			}
		}
	}
	return out, zoneErrs, nil
}

// Fixable reports whether the record can be corrected without asking.
func (r StaleIPRecord) Fixable() bool { return r.Duplicate || r.Mail }

// FixStaleIPRecords deletes the duplicates of a list, points mail hosts at
// currentIP, and returns the records it changed. It stops at the first error.
func (s *CloudflareService) FixStaleIPRecords(ctx context.Context, list []StaleIPRecord, currentIP string) ([]StaleIPRecord, error) {
	provider, _, err := s.providerFor(ctx)
	if err != nil {
		return nil, err
	}
	var removed []StaleIPRecord
	for _, r := range list {
		if !r.Fixable() {
			continue
		}
		var err error
		if r.Duplicate {
			err = provider.DeleteRecord(ctx, r.ZoneID, r.RecordID)
		} else {
			proxied := r.Proxied
			_, err = provider.UpdateRecord(ctx, r.ZoneID, r.RecordID,
				cloudflare.RecordParams{Type: "A", Name: r.Name, Content: currentIP, TTL: r.ttl, Proxied: &proxied})
		}
		if err != nil {
			return removed, fmt.Errorf("%s (%s): %w", r.Name, r.IP, err)
		}
		removed = append(removed, r)
	}
	return removed, nil
}

// FixFormerServerRecords corrects, at Cloudflare, what still points at a server
// this panel used to run on: second A records and mail hosts.
func (s *CloudflareService) FixFormerServerRecords(ctx context.Context) (int, error) {
	current, former := PanelServerIPs(ctx, s.db)
	list, zoneErrs, err := s.StaleServerIPRecords(ctx, former, current)
	if err == ErrCloudflareDisabled || err == ErrCloudflareNoToken {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	removed, err := s.FixStaleIPRecords(ctx, list, current)
	if err == nil && len(zoneErrs) > 0 {
		err = fmt.Errorf("%d zone(s) could not be checked, first: %w", len(zoneErrs), zoneErrs[0])
	}
	return len(removed), err
}
