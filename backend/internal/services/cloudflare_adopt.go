package services

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/cloudflare"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// A domain can have its nameservers at Cloudflare, in the panel's own Cloudflare
// account, while the panel still treats it as a zone of its own PowerDNS: the
// domain was added with "PowerDNS" chosen, or re-added after a server move. Every
// record the panel then writes (a new subdomain, a changed IP) stays on this
// server and never reaches the internet, and the daily old-IP clean-up skips the
// zone. LinkCloudflareZone finds such a zone and links it.
//
// Linking must not change what the internet sees. Once a zone is linked, every
// sync pushes the panel's records over Cloudflare's, so the panel first takes
// over Cloudflare's records wherever the two differ.

// AdoptChange is one record set the panel takes over from Cloudflare.
type AdoptChange struct {
	Type       string   `json:"type"`
	Name       string   `json:"name"`                 // zone-relative: "@", "menu"
	Action     string   `json:"action"`               // replace | add | remove
	Panel      []string `json:"panel,omitempty"`      // what the panel had
	Cloudflare []string `json:"cloudflare,omitempty"` // what it has afterwards

	removeIDs []primitive.ObjectID
	insert    []models.DNSRecord
}

// CloudflareLinkReport is the outcome for one zone.
type CloudflareLinkReport struct {
	Domain  string        `json:"domain"`
	OnCF    bool          `json:"on_cloudflare"` // live at Cloudflare, in the panel's account
	Linked  bool          `json:"linked"`        // linked by this run
	Reason  string        `json:"reason,omitempty"`
	Changes []AdoptChange `json:"changes,omitempty"`
	Backup  string        `json:"backup,omitempty"`
	Errors  []string      `json:"errors,omitempty"`
}

// adoptTypes are the record types the panel takes over. NS and SOA belong to
// Cloudflare; the rarer types are left as they are on both sides.
var adoptTypes = map[string]bool{"A": true, "AAAA": true, "CNAME": true, "MX": true, "TXT": true}

// cfAdoptBackupDir holds the copy of a zone's panel records saved before a change.
var cfAdoptBackupDir = "/var/backups/bzpanel"

// lookupLiveNS returns the nameservers a domain is delegated to right now.
var lookupLiveNS = func(ctx context.Context, domain string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var r net.Resolver
	nss, err := r.LookupNS(ctx, domain)
	out := make([]string, 0, len(nss))
	for _, ns := range nss {
		out = append(out, strings.ToLower(strings.TrimSuffix(ns.Host, ".")))
	}
	sort.Strings(out)
	return out, err
}

// adoptReconcile writes one panel record set to PowerDNS.
var adoptReconcile = func(ctx context.Context, dns *DNSService, zoneID primitive.ObjectID, domain, name, rtype string) error {
	return dns.reconcileRRSet(ctx, zoneID, domain, name, rtype)
}

// cfValueToPanel converts a Cloudflare record to the value shape the panel stores.
func cfValueToPanel(r cloudflare.DNSRecord) string {
	v := strings.TrimSpace(r.Content)
	switch strings.ToUpper(r.Type) {
	case "TXT":
		return stripTXTQuoting(v)
	case "CNAME", "MX":
		return strings.TrimSuffix(v, ".") + "."
	}
	return v
}

// planCloudflareAdopt lists the changes that make the panel's records equal to
// Cloudflare's for every record set Cloudflare has. A record set only the panel
// has is kept (the next sync adds it at Cloudflare), unless Cloudflare's records
// at that name make it impossible there (a CNAME beside an A).
//
// An A value on a former IP of this server is not taken over when the name also
// has the current IP: that is a leftover of a server move and the daily clean-up
// removes it at Cloudflare. A DKIM key the panel has is kept too: it is the key
// this server signs with.
func planCloudflareAdopt(domain string, zoneID primitive.ObjectID, local []models.DNSRecord, cf []cloudflare.DNSRecord, currentIP string, formerIPs map[string]bool) []AdoptChange {
	type key struct{ typ, name string }
	rel := func(fqdn string) string {
		if fqdn == domain {
			return "@"
		}
		return strings.TrimSuffix(fqdn, "."+domain)
	}

	localBy := map[key][]models.DNSRecord{}
	for _, r := range local {
		k := key{strings.ToUpper(r.Type), normalizeName(r.Name, domain)}
		localBy[k] = append(localBy[k], r)
	}
	cfBy := map[key][]cloudflare.DNSRecord{}
	for _, r := range cf {
		t := strings.ToUpper(r.Type)
		if !adoptTypes[t] {
			continue
		}
		k := key{t, normalizeName(r.Name, domain)}
		// "menu.example.com.example.com": a name typed in full where a short one
		// was expected. The panel cannot hold such a name: it would read it as
		// "menu" and add the value there.
		if n := rel(k.name); n == domain || strings.HasSuffix(n, "."+domain) {
			continue
		}
		// A DKIM key the panel has is the key this server signs with. Cloudflare's
		// copy is the one to correct, which the next sync does.
		if t == "TXT" && strings.Contains(k.name, "._domainkey.") && len(localBy[k]) > 0 {
			continue
		}
		cfBy[k] = append(cfBy[k], r)
	}
	for k, recs := range cfBy {
		if k.typ != "A" || currentIP == "" {
			continue
		}
		hasCurrent := false
		for _, r := range recs {
			hasCurrent = hasCurrent || strings.TrimSpace(r.Content) == currentIP
		}
		if !hasCurrent {
			continue
		}
		kept := recs[:0]
		for _, r := range recs {
			if !formerIPs[strings.TrimSpace(r.Content)] {
				kept = append(kept, r)
			}
		}
		cfBy[k] = kept
	}

	values := func(recs []models.DNSRecord) (set map[string]bool, shown []string, ids []primitive.ObjectID) {
		set = map[string]bool{}
		for _, r := range recs {
			set[normalizeValue(r.Type, r.Value, r.Priority)] = true
			shown = append(shown, normalizeValue(r.Type, r.Value, r.Priority))
			ids = append(ids, r.ID)
		}
		sort.Strings(shown)
		return
	}

	var out []AdoptChange
	now := time.Now()
	for k, recs := range cfBy {
		have, shown, ids := values(localBy[k])
		want := map[string]bool{}
		var wantShown []string
		var insert []models.DNSRecord
		for _, r := range recs {
			v := normalizeValue(r.Type, r.Content, r.Priority)
			if want[v] {
				continue
			}
			want[v] = true
			wantShown = append(wantShown, v)
			ttl := r.TTL
			if ttl <= 1 { // 1 = "automatic" at Cloudflare
				ttl = defaultTTLFor(k.typ)
			}
			proxied := r.Proxied
			row := models.DNSRecord{
				ID: primitive.NewObjectID(), ZoneID: zoneID, Type: k.typ, Name: rel(k.name),
				Value: cfValueToPanel(r), TTL: ttl, CreatedAt: now, UpdatedAt: now,
				CloudflareRecordID: r.ID, Proxied: &proxied,
			}
			if k.typ == "MX" {
				row.Priority = r.Priority
			}
			insert = append(insert, row)
		}
		same := len(have) == len(want)
		for v := range want {
			same = same && have[v]
		}
		if same {
			continue
		}
		sort.Strings(wantShown)
		action := "replace"
		if len(ids) == 0 {
			action = "add"
		}
		out = append(out, AdoptChange{Type: k.typ, Name: rel(k.name), Action: action, Panel: shown, Cloudflare: wantShown, removeIDs: ids, insert: insert})
	}

	// A CNAME cannot share a name with an A/AAAA at Cloudflare: the panel's side
	// of such a pair could never be sent there, and the sync would stop on it.
	clash := map[string][]string{"CNAME": {"A", "AAAA"}, "A": {"CNAME"}, "AAAA": {"CNAME"}}
	for k, recs := range localBy {
		if len(cfBy[k]) > 0 {
			continue
		}
		for _, other := range clash[k.typ] {
			if len(cfBy[key{other, k.name}]) > 0 {
				_, shown, ids := values(recs)
				out = append(out, AdoptChange{Type: k.typ, Name: rel(k.name), Action: "remove", Panel: shown, removeIDs: ids})
				break
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Type < out[j].Type
	})
	return out
}

// LinkCloudflareZone links one of the panel's zones to its Cloudflare zone when
// the domain is really served from there: its live nameservers are Cloudflare's
// and they are the pair of the zone in the panel's own account. A zone in
// another Cloudflare account, a zone on the panel's nameservers and a domain
// with Cloudflare turned off are left alone.
//
// Without apply nothing is written and the report says what would happen. With
// adoptLinked a zone that is already linked is compared too, and with apply its
// differing records are taken over from Cloudflare.
func LinkCloudflareZone(ctx context.Context, dns *DNSService, cf *CloudflareService, domain string, apply, adoptLinked bool) (*CloudflareLinkReport, error) {
	domain = normalizeDomain(domain)
	rep := &CloudflareLinkReport{Domain: domain}
	db := cf.db

	var zone models.DNSZone
	if err := db.Collection(database.ColDNSZones).FindOne(ctx, bson.M{"domain": domain}).Decode(&zone); err != nil {
		rep.Reason = "the panel has no DNS zone for it"
		return rep, nil
	}
	if zone.CloudflareEnabled != nil && !*zone.CloudflareEnabled {
		rep.Reason = "Cloudflare is turned off for this domain"
		return rep, nil
	}
	linked := strings.EqualFold(zone.Provider, "cloudflare") && strings.TrimSpace(zone.CloudflareZoneID) != ""
	if linked && !adoptLinked {
		rep.OnCF = true
		rep.Reason = "already linked"
		return rep, nil
	}

	live, err := lookupLiveNS(ctx, domain)
	if err != nil || !allCloudflare(live) {
		rep.Reason = "its nameservers are not at Cloudflare"
		return rep, nil
	}
	cfZone, cfRecs, err := cf.ListRecords(ctx, domain)
	if err != nil {
		return rep, err
	}
	if cfZone == nil {
		rep.Reason = "it is at Cloudflare, but not in the Cloudflare account of this panel"
		return rep, nil
	}
	if pair := lowerTrimAll(cfZone.NameServers); len(pair) > 0 && !subsetOf(pair, live) {
		rep.Reason = "its live Cloudflare zone is in another Cloudflare account (nameservers " + strings.Join(live, ", ") + ")"
		return rep, nil
	}
	rep.OnCF = true

	local, err := cf.localRecords(ctx, domain)
	if err != nil {
		return rep, err
	}
	currentIP, formerIPs := PanelServerIPs(ctx, db)
	rep.Changes = planCloudflareAdopt(domain, zone.ID, local, cfRecs, currentIP, formerIPs)
	if !apply {
		return rep, nil
	}

	if len(rep.Changes) > 0 {
		if err := os.MkdirAll(cfAdoptBackupDir, 0o700); err != nil {
			return rep, fmt.Errorf("could not save a copy of the records first: %w", err)
		}
		p := filepath.Join(cfAdoptBackupDir, fmt.Sprintf("cf-adopt-%s-%d.json", domain, time.Now().Unix()))
		data, _ := json.MarshalIndent(bson.M{"domain": domain, "panel_records": local, "changes": rep.Changes}, "", "  ")
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return rep, fmt.Errorf("could not save a copy of the records first: %w", err)
		}
		rep.Backup = p
	}

	recCol := db.Collection(database.ColDNSRecords)
	for _, c := range rep.Changes {
		if len(c.removeIDs) > 0 {
			if _, err := recCol.DeleteMany(ctx, bson.M{"_id": bson.M{"$in": c.removeIDs}}); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s %s: %v", c.Type, c.Name, err))
				continue
			}
		}
		if len(c.insert) > 0 {
			docs := make([]interface{}, 0, len(c.insert))
			for i := range c.insert {
				docs = append(docs, c.insert[i])
			}
			if _, err := recCol.InsertMany(ctx, docs); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s %s: %v", c.Type, c.Name, err))
				continue
			}
		}
		// The internet reads Cloudflare; this server's own PowerDNS copy only has
		// to follow, so a failure here is reported and the link still goes ahead.
		if dns != nil {
			if err := adoptReconcile(ctx, dns, zone.ID, domain, c.Name, c.Type); err != nil {
				rep.Errors = append(rep.Errors, fmt.Sprintf("%s %s on this server's DNS: %v", c.Type, c.Name, err))
			}
		}
	}

	// Record ids, so the next sync updates these records in place.
	for _, r := range cfRecs {
		t := strings.ToUpper(r.Type)
		if !adoptTypes[t] {
			continue
		}
		relName := "@"
		if n := normalizeName(r.Name, domain); n != domain {
			relName = strings.TrimSuffix(n, "."+domain)
		}
		proxied := r.Proxied
		_, _ = recCol.UpdateOne(ctx,
			bson.M{"zone_id": zone.ID, "type": t, "name": relName, "cf_record_id": bson.M{"$in": bson.A{nil, ""}}},
			bson.M{"$set": bson.M{"cf_record_id": r.ID, "proxied": proxied}})
	}

	if !linked {
		set := bson.M{
			"provider":       "cloudflare",
			"cf_zone_id":     cfZone.ID,
			"cf_status":      cfZone.Status,
			"cf_nameservers": lowerTrimAll(cfZone.NameServers),
			"sync_state":     "pending",
			"updated_at":     time.Now(),
		}
		if cfZone.Account.ID != "" {
			set["cf_account_id"] = cfZone.Account.ID
		}
		if _, err := db.Collection(database.ColDNSZones).UpdateByID(ctx, zone.ID, bson.M{"$set": set, "$inc": bson.M{"serial": 1}}); err != nil {
			return rep, err
		}
		rep.Linked = true
	}
	return rep, nil
}

// LinkCloudflareZones runs LinkCloudflareZone over every zone that is not linked
// yet and returns the zones that are at Cloudflare in the panel's account.
func LinkCloudflareZones(ctx context.Context, dns *DNSService, cf *CloudflareService, apply bool) ([]CloudflareLinkReport, error) {
	if _, err := cf.clientFor(ctx); err != nil {
		return nil, err
	}
	cur, err := cf.db.Collection(database.ColDNSZones).Find(ctx, bson.M{})
	if err != nil {
		return nil, err
	}
	var zones []models.DNSZone
	if err := cur.All(ctx, &zones); err != nil {
		return nil, err
	}
	var out []CloudflareLinkReport
	for _, z := range zones {
		if strings.EqualFold(z.Provider, "cloudflare") && strings.TrimSpace(z.CloudflareZoneID) != "" {
			continue
		}
		rep, err := LinkCloudflareZone(ctx, dns, cf, z.Domain, apply, false)
		if err != nil {
			out = append(out, CloudflareLinkReport{Domain: normalizeDomain(z.Domain), Errors: []string{err.Error()}})
			continue
		}
		if rep.OnCF {
			out = append(out, *rep)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Domain < out[j].Domain })
	return out, nil
}
