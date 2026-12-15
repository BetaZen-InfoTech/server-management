package services

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/cloudflare"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func adoptSummary(cs []AdoptChange) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, fmt.Sprintf("%s %s %s [%s] -> [%s]", c.Action, c.Type, c.Name, strings.Join(c.Panel, ","), strings.Join(c.Cloudflare, ",")))
	}
	return out
}

// The zone is the one that was found live: main site hosted elsewhere, one
// subdomain on this server, a leftover record of the old server beside it.
func TestPlanCloudflareAdopt(t *testing.T) {
	const now, old = "9.9.9.9", "1.2.3.4"
	pri := 10
	zone := primitive.NewObjectID()
	local := []models.DNSRecord{
		{Type: "A", Name: "@", Value: now},
		{Type: "CNAME", Name: "www", Value: "example.com."},
		{Type: "MX", Name: "@", Value: "mailmx.example.net.", Priority: &pri},
		{Type: "TXT", Name: "@", Value: "v=spf1 a:mailmx.example.net ~all"},
		{Type: "TXT", Name: "@", Value: `"v=spf1 a:mailmx.example.net ~all"`}, // the same one, read back from PowerDNS
		{Type: "TXT", Name: "_dmarc", Value: "v=DMARC1; p=none"},
		{Type: "TXT", Name: "mail._domainkey", Value: "v=DKIM1; k=rsa; p=KEYOFTHISSERVER"},
		{Type: "A", Name: "menu", Value: now},
		{Type: "A", Name: "onlypanel", Value: now},
		{Type: "NS", Name: "@", Value: "ns1.panel.test."},
	}
	cf := []cloudflare.DNSRecord{
		{ID: "1", Type: "A", Name: "example.com", Content: "179.0.0.9", TTL: 1, Proxied: true},
		{ID: "2", Type: "A", Name: "www.example.com", Content: "179.0.0.9", TTL: 1, Proxied: true},
		{ID: "3", Type: "MX", Name: "example.com", Content: "mailmx.example.net", Priority: &pri, TTL: 300},
		{ID: "4", Type: "TXT", Name: "example.com", Content: `"v=spf1 include:_spf.google.com ~all"`, TTL: 300},
		{ID: "5", Type: "A", Name: "menu.example.com", Content: now, TTL: 1},
		{ID: "6", Type: "A", Name: "menu.example.com", Content: old, TTL: 1},
		{ID: "7", Type: "A", Name: "legacy.example.com", Content: old, TTL: 1},
		{ID: "8", Type: "NS", Name: "example.com", Content: "a.ns.cloudflare.com"},
		{ID: "9", Type: "SRV", Name: "_sip._tcp.example.com", Content: "1 5060 sip.example.com"},
		{ID: "10", Type: "CNAME", Name: "shop.example.com", Content: "shops.example.net", TTL: 1},
		{ID: "11", Type: "TXT", Name: "mail._domainkey.example.com", Content: `"v=DKIM1; k=rsa; p=KEYOFTHEOLDSERVER"`, TTL: 1},
		{ID: "12", Type: "TXT", Name: "google._domainkey.example.com", Content: `"v=DKIM1; k=rsa; p=GOOGLE"`, TTL: 1},
		{ID: "13", Type: "A", Name: "menu.example.com.example.com", Content: "203.0.113.7", TTL: 1},
	}
	got := planCloudflareAdopt("example.com", zone, local, cf, now, map[string]bool{old: true})
	want := []string{
		"replace A @ [9.9.9.9] -> [179.0.0.9]",
		"replace TXT @ [v=spf1 a:mailmx.example.net ~all,v=spf1 a:mailmx.example.net ~all] -> [v=spf1 include:_spf.google.com ~all]",
		"add TXT google._domainkey [] -> [v=dkim1; k=rsa; p=google]",
		"add A legacy [] -> [1.2.3.4]", // only the old IP: kept as it is, reported by stale-ips
		"add CNAME shop [] -> [shops.example.net]",
		"add A www [] -> [179.0.0.9]",
		"remove CNAME www [example.com] -> []",
	}
	if !reflect.DeepEqual(adoptSummary(got), want) {
		t.Fatalf("got\n  %s\nwant\n  %s", strings.Join(adoptSummary(got), "\n  "), strings.Join(want, "\n  "))
	}
	for _, c := range got {
		for _, r := range c.insert {
			if r.ZoneID != zone || r.CloudflareRecordID == "" || r.TTL <= 1 || r.Proxied == nil {
				t.Errorf("%s %s: incomplete row %+v", c.Type, c.Name, r)
			}
			if c.Type == "CNAME" && r.Value != "shops.example.net." {
				t.Errorf("CNAME value = %q", r.Value)
			}
			if c.Type == "TXT" && c.Name == "@" && r.Value != "v=spf1 include:_spf.google.com ~all" {
				t.Errorf("TXT value = %q", r.Value)
			}
		}
	}
	// Equal on both sides: nothing to do.
	if again := planCloudflareAdopt("example.com", zone, local[2:3], cf[2:3], now, nil); len(again) != 0 {
		t.Errorf("equal MX must not change, got %v", adoptSummary(again))
	}
}

func TestLinkCloudflareZone(t *testing.T) {
	cf, mock, add, done := staleIPFixture(t)
	defer done()
	ctx := context.Background()
	const now, old = "9.9.9.9", "1.2.3.4"
	if err := SeedServerIdentity(ctx, cf.db, now); err != nil {
		t.Fatal(err)
	}
	if _, err := RememberFormerServerIPs(ctx, cf.db, []string{old}, "test"); err != nil {
		t.Fatal(err)
	}

	liveNS := map[string][]string{
		"example.com":   {"a.ns.cloudflare.com", "b.ns.cloudflare.com"},
		"elsewhere.com": {"x.ns.cloudflare.com", "y.ns.cloudflare.com"}, // another Cloudflare account
		"onpanel.com":   {"ns1.panel.test", "ns2.panel.test"},
		"off.com":       {"a.ns.cloudflare.com", "b.ns.cloudflare.com"},
		"notours.com":   {"a.ns.cloudflare.com", "b.ns.cloudflare.com"},
	}
	oldNS, oldRec, oldDir := lookupLiveNS, adoptReconcile, cfAdoptBackupDir
	defer func() { lookupLiveNS, adoptReconcile, cfAdoptBackupDir = oldNS, oldRec, oldDir }()
	lookupLiveNS = func(_ context.Context, d string) ([]string, error) { return liveNS[d], nil }
	var reconciled []string
	adoptReconcile = func(_ context.Context, _ *DNSService, _ primitive.ObjectID, _, name, rtype string) error {
		reconciled = append(reconciled, rtype+" "+name)
		return nil
	}
	cfAdoptBackupDir = t.TempDir()

	zones := map[string]primitive.ObjectID{}
	off := false
	for d := range liveNS {
		zones[d] = primitive.NewObjectID()
		doc := bson.M{"_id": zones[d], "domain": d}
		if d == "off.com" {
			doc["cloudflare_enabled"] = off
		}
		if _, err := cf.db.Collection(database.ColDNSZones).InsertOne(ctx, doc); err != nil {
			t.Fatal(err)
		}
		if _, err := cf.db.Collection(database.ColDNSRecords).InsertOne(ctx, bson.M{"zone_id": zones[d], "type": "A", "name": "@", "value": now, "ttl": 60}); err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range [][3]string{{"CNAME", "www", "example.com."}, {"A", "menu", now}, {"A", "onlypanel", now}} {
		if _, err := cf.db.Collection(database.ColDNSRecords).InsertOne(ctx, bson.M{"zone_id": zones["example.com"], "type": r[0], "name": r[1], "value": r[2], "ttl": 60}); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range []string{"example.com", "elsewhere.com", "onpanel.com", "off.com"} {
		add(d,
			mockCFRecord{Type: "A", Name: d, Content: "179.0.0.9", Proxied: true},
			mockCFRecord{Type: "A", Name: "www." + d, Content: "179.0.0.9", Proxied: true},
			mockCFRecord{Type: "A", Name: "menu." + d, Content: now},
			mockCFRecord{Type: "A", Name: "menu." + d, Content: old},
		)
		mock.zones["zone-"+d].NameServers = []string{"a.ns.cloudflare.com", "b.ns.cloudflare.com"}
	}
	dns := NewDNSService(cf.db)

	panelA := func(d string) map[string][]string {
		out := map[string][]string{}
		cur, err := cf.db.Collection(database.ColDNSRecords).Find(ctx, bson.M{"zone_id": zones[d]})
		if err != nil {
			t.Fatal(err)
		}
		var recs []models.DNSRecord
		if err := cur.All(ctx, &recs); err != nil {
			t.Fatal(err)
		}
		for _, r := range recs {
			out[r.Type+" "+r.Name] = append(out[r.Type+" "+r.Name], r.Value)
		}
		for k := range out {
			sort.Strings(out[k])
		}
		return out
	}
	zoneDoc := func(d string) models.DNSZone {
		var z models.DNSZone
		if err := cf.db.Collection(database.ColDNSZones).FindOne(ctx, bson.M{"domain": d}).Decode(&z); err != nil {
			t.Fatal(err)
		}
		return z
	}

	// 1. Only looking: the zone is found, nothing is written.
	reps, err := LinkCloudflareZones(ctx, dns, cf, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 1 || reps[0].Domain != "example.com" || reps[0].Linked || len(reps[0].Changes) != 3 {
		t.Fatalf("dry run = %+v", reps)
	}
	if z := zoneDoc("example.com"); z.Provider != "" || z.CloudflareZoneID != "" {
		t.Fatalf("dry run linked the zone: %+v", z)
	}
	if got := panelA("example.com"); !reflect.DeepEqual(got["A @"], []string{now}) {
		t.Fatalf("dry run changed records: %v", got)
	}

	// 2. Linking takes over Cloudflare's records and leaves Cloudflare alone.
	before := fmt.Sprint(mock.recsFor("example.com"))
	reps, err = LinkCloudflareZones(ctx, dns, cf, true)
	if err != nil || len(reps) != 1 || !reps[0].Linked || len(reps[0].Errors) != 0 {
		t.Fatalf("apply = %+v, %v", reps, err)
	}
	if _, err := os.Stat(reps[0].Backup); err != nil {
		t.Errorf("no copy saved: %v", err)
	}
	if z := zoneDoc("example.com"); z.Provider != "cloudflare" || z.CloudflareZoneID != "zone-example.com" {
		t.Errorf("zone not linked: %+v", z)
	}
	want := map[string][]string{"A @": {"179.0.0.9"}, "A www": {"179.0.0.9"}, "A menu": {now}, "A onlypanel": {now}}
	if got := panelA("example.com"); !reflect.DeepEqual(got, want) {
		t.Errorf("panel records = %v, want %v", got, want)
	}
	sort.Strings(reconciled)
	if !reflect.DeepEqual(reconciled, []string{"A @", "A www", "CNAME www"}) {
		t.Errorf("sent to this server's DNS: %v", reconciled)
	}
	if after := fmt.Sprint(mock.recsFor("example.com")); after != before {
		t.Errorf("Cloudflare was changed:\n%s\n%s", before, after)
	}

	// 3. Nothing left to link; the other zones were never touched.
	if reps, _ := LinkCloudflareZones(ctx, dns, cf, true); len(reps) != 0 {
		t.Errorf("second run = %+v", reps)
	}
	for d, reason := range map[string]string{
		"elsewhere.com": "another Cloudflare account",
		"onpanel.com":   "not at Cloudflare",
		"off.com":       "turned off",
		"notours.com":   "not in the Cloudflare account",
	} {
		rep, err := LinkCloudflareZone(ctx, dns, cf, d, true, false)
		if err != nil || rep.Linked || rep.OnCF || !strings.Contains(rep.Reason, reason) {
			t.Errorf("%s: %+v, %v", d, rep, err)
		}
		if z := zoneDoc(d); z.Provider != "" || z.CloudflareZoneID != "" {
			t.Errorf("%s was linked: %+v", d, z)
		}
		if got := panelA(d); !reflect.DeepEqual(got, map[string][]string{"A @": {now}}) {
			t.Errorf("%s records changed: %v", d, got)
		}
	}

	// 4. A linked zone is compared only when asked, and then follows Cloudflare.
	mock.mu.Lock()
	recs := mock.records["zone-example.com"]
	for i := range recs {
		if recs[i].Name == "www.example.com" {
			recs[i].Content = "179.0.0.10"
		}
	}
	mock.mu.Unlock()
	if rep, _ := LinkCloudflareZone(ctx, dns, cf, "example.com", true, false); len(rep.Changes) != 0 || rep.Reason != "already linked" {
		t.Errorf("linked zone without the flag: %+v", rep)
	}
	rep, err := LinkCloudflareZone(ctx, dns, cf, "example.com", true, true)
	if err != nil || rep.Linked || len(rep.Changes) != 1 {
		t.Fatalf("adopt linked = %+v, %v", rep, err)
	}
	if got := panelA("example.com"); !reflect.DeepEqual(got["A www"], []string{"179.0.0.10"}) {
		t.Errorf("www = %v", got["A www"])
	}
}
