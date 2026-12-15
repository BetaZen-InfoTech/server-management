package services

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestPdnsRelName(t *testing.T) {
	for _, c := range [][2]string{
		{"example.com", "@"}, {"example.com.", "@"}, {"@", "@"}, {"", "@"},
		{"new.example.com", "new"}, {"new.example.com.", "new"}, {"New.Example.com", "New"},
		{"a.b.example.com", "a.b"}, {"new.example.com.example.com", "new.example.com"},
		{"notexample.com", "notexample.com"},
	} {
		if got := pdnsRelName(c[0], "example.com"); got != c[1] {
			t.Errorf("pdnsRelName(%q) = %q, want %q", c[0], got, c[1])
		}
	}
}

// The listing is what the live server printed for a domain whose apex is hosted
// elsewhere and whose subdomains were left on the old server.
func TestPlanZoneIPSwap(t *testing.T) {
	zone := strings.Join([]string{
		"$ORIGIN .",
		"example.com\t60\tIN\tA\t179.0.0.9",
		"example.com\t3600\tIN\tNS\tns1.host.com.",
		"example.com\t300\tIN\tTXT\t\"google-site-verification=a  b\"",
		"example.com\t300\tIN\tTXT\t\"v=spf1 ip4:1.2.3.4/32 ip4:1.2.3.40 ~all\"",
		"new.example.com\t30\tIN\tA\t1.2.3.4",
		"new.example.com.example.com\t3600\tIN\tA\t9.9.9.9",
		"two.example.com\t60\tIN\tA\t1.2.3.4",
		"two.example.com\t60\tIN\tA\t5.5.5.5",
		"both.example.com\t60\tIN\tA\t1.2.3.4",
		"both.example.com\t60\tIN\tA\t9.9.9.9",
		"new.example.com\t60\tIN\tAAAA\t2001:db8::1",
		"ext.example.com\t60\tIN\tAAAA\t2001:db8::2",
	}, "\n")
	got := planZoneIPSwap(zone, "example.com", "1.2.3.4", "9.9.9.9", "2001:db8::1", "2001:db8::9")
	want := []rrsetChange{
		{"@", "TXT", "300", []string{`"google-site-verification=a  b"`, `"v=spf1 ip4:9.9.9.9/32 ip4:1.2.3.40 ~all"`}, 1},
		{"new", "A", "30", []string{"9.9.9.9"}, 1},
		{"new.example.com", "A", "3600", nil, 1},
		{"two", "A", "60", []string{"9.9.9.9", "5.5.5.5"}, 1},
		{"both", "A", "60", []string{"9.9.9.9"}, 1},
		{"new", "AAAA", "60", []string{"2001:db8::9"}, 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
	if again := planZoneIPSwap(zone, "example.com", "8.8.4.4", "9.9.9.9", "", ""); len(again) != 1 {
		t.Errorf("an unrelated old IP must only clean the doubled name, got %+v", again)
	}
}

func TestMoveServerRecord(t *testing.T) {
	src := parseServerIPs("SERVER 1.2.3.4\n10.0.0.5 172.17.0.1 1.2.3.5 fe80::1 2001:db8::1 127.0.0.1")
	if !reflect.DeepEqual(src, map[string]bool{"1.2.3.4": true, "1.2.3.5": true}) {
		t.Fatalf("parseServerIPs = %v", src)
	}
	for _, c := range []struct{ typ, in, want string }{
		{"A", "1.2.3.4", "9.9.9.9"},
		{"A", "1.2.3.5", "9.9.9.9"},
		{"A", "179.0.0.9", "179.0.0.9"}, // hosted elsewhere, also when it is the main A record
		{"TXT", `"v=spf1 ip4:1.2.3.4 ip4:203.0.113.7 ~all"`, `"v=spf1 ip4:9.9.9.9 ip4:203.0.113.7 ~all"`},
		{"TXT", `"note ip4:1.2.3.4"`, `"note ip4:1.2.3.4"`},
		{"CNAME", "1.2.3.4", "1.2.3.4"},
	} {
		if got := moveServerRecord(c.typ, c.in, src, "9.9.9.9"); got != c.want {
			t.Errorf("%s %s = %s, want %s", c.typ, c.in, got, c.want)
		}
	}
}

func staleIPFixture(t *testing.T) (*CloudflareService, *mockCF, func(string, ...mockCFRecord), func()) {
	t.Helper()
	db, cleanup := mongoTestDB(t)
	mock := newMockCF()
	cf := NewCloudflareService(db, []byte("0123456789abcdef0123456789abcdef"))
	cf.SetAPIBase(mock.server.URL)
	if _, err := cf.Save(context.Background(), &SaveCloudflareRequest{AccountID: "a", APIToken: "int-test-token", Enabled: true, DefaultProvider: "cloudflare"}); err != nil {
		cleanup()
		t.Skipf("local mongo not writable: %v", err)
	}
	add := func(domain string, recs ...mockCFRecord) {
		id := "zone-" + domain
		mock.zones[id] = &mockCFZone{ID: id, Name: domain, Status: "active"}
		for i := range recs {
			recs[i].ID = mock.id("rec")
			recs[i].TTL = 1
		}
		mock.records[id] = recs
	}
	return cf, mock, add, func() { mock.server.Close(); cleanup() }
}

func aRecords(m *mockCF, zone string) map[string][]string {
	out := map[string][]string{}
	for _, r := range m.recsFor(zone) {
		if r.Type == "A" {
			out[r.Name] = append(out[r.Name], r.Content)
		}
	}
	return out
}

func TestStaleServerIPs_SyncSweepAndCleanup(t *testing.T) {
	cf, mock, add, done := staleIPFixture(t)
	defer done()
	ctx := context.Background()
	const older, old, now, other = "1.1.1.10", "1.2.3.4", "9.9.9.9", "203.0.113.7"

	zone := primitive.NewObjectID()
	ins := func(col string, doc bson.M) {
		t.Helper()
		if _, err := cf.db.Collection(col).InsertOne(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	ins(database.ColDNSZones, bson.M{"_id": zone, "domain": "example.com", "provider": "cloudflare", "cf_zone_id": "zone-example.com"})
	for _, r := range [][2]string{{"api", now}, {"lb", now}, {"lb", older}, {"solo", now}, {"unknown", now}} {
		ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": "A", "name": r[0], "value": r[1], "ttl": 60})
	}
	if err := SeedServerIdentity(ctx, cf.db, old); err != nil {
		t.Fatal(err)
	}
	if n, err := RememberFormerServerIPs(ctx, cf.db, []string{older, old, "bad", older}, "test"); err != nil || n != 1 {
		t.Fatalf("remembered %d, %v", n, err)
	}
	if err := AppendServerIPHistory(ctx, cf.db, old, now, "test"); err != nil {
		t.Fatal(err)
	}
	if cur, former := PanelServerIPs(ctx, cf.db); cur != now || !reflect.DeepEqual(former, map[string]bool{older: true, old: true}) {
		t.Fatalf("PanelServerIPs = %s %v", cur, former)
	}

	a := func(name, ip string) mockCFRecord { return mockCFRecord{Type: "A", Name: name, Content: ip} }
	seed := func() {
		add("example.com",
			a("api.example.com", older), a("api.example.com", now), // the reported fault
			a("lb.example.com", older), a("lb.example.com", now), // both are in the panel: wanted
			a("gone.example.com", older),                             // not in the panel, only address
			a("mail.example.com", older), a("mail.example.com", now), // the panel has no MX here: not our mail
			a("unknown.example.com", other), a("unknown.example.com", now), // not our server
			a("solo.example.com", now))
	}
	want := map[string][]string{
		"api.example.com": {now}, "lb.example.com": {older, now}, "gone.example.com": {older},
		"mail.example.com": {older, now}, "unknown.example.com": {other, now}, "solo.example.com": {now},
	}

	// 1. A normal sync, deletes off.
	seed()
	job, err := NewCloudflareSyncJobService(cf.db, cf).StartSyncDomain(ctx, "example.com", false, primitive.NilObjectID, primitive.NilObjectID)
	if err != nil {
		t.Fatal(err)
	}
	syncSvc := NewCloudflareSyncJobService(cf.db, cf)
	pollJob(t, syncSvc, job.ID)
	if got := aRecords(mock, "example.com"); !reflect.DeepEqual(got, want) {
		t.Errorf("after sync: %v\nwant        %v", got, want)
	}
	fin, _ := syncSvc.GetSyncJob(ctx, job.ID)
	if !eventMentions(fin, other) {
		t.Errorf("the unknown second IP was not reported: %+v", fin.Events)
	}

	// 2. The clean-up that runs after an IP change.
	seed()
	if n, err := cf.FixFormerServerRecords(ctx); err != nil || n != 1 {
		t.Errorf("removed %d, %v; want 1", n, err)
	}
	if got := aRecords(mock, "example.com"); !reflect.DeepEqual(got, want) {
		t.Errorf("after clean-up: %v\nwant            %v", got, want)
	}

	// 2b. A mail host is not moved: the per-domain mail host is retired instead.
	ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": "MX", "name": "@", "value": "mailmx.example.net."})
	mx := 10
	add("example.com", a("mail.example.com", older), a("mail.example.com", old), a("gone.example.com", older),
		mockCFRecord{Type: "MX", Name: "example.com", Content: "mail.example.com", Priority: &mx},
		mockCFRecord{Type: "TXT", Name: "example.com", Content: "\"v=spf1 ip4:" + old + " ~all\""},
		a("mail.other.example.com", other))
	if n, err := cf.FixFormerServerRecords(ctx); err != nil || n != 0 {
		t.Errorf("fixed %d, %v; want 0", n, err)
	}
	mailHostBackupDir = t.TempDir()
	rep, err := RetireLegacyMailHosts(ctx, cf.db, cf, "mailmx.example.net", true)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Hosts, []string{"mail.example.com"}) {
		t.Errorf("retired hosts %v", rep.Hosts)
	}
	if got := aRecords(mock, "example.com"); !reflect.DeepEqual(got, map[string][]string{"gone.example.com": {older}, "mail.other.example.com": {other}}) {
		t.Errorf("after the retirement: %v", got)
	}
	if r := mock.findRec("example.com", "MX", "example.com"); r == nil || r.Content != "mailmx.example.net" || r.Priority == nil || *r.Priority != 10 {
		t.Errorf("MX after the retirement: %+v", r)
	}
	if r := mock.findRec("example.com", "TXT", "example.com"); r == nil || r.Content != "\"v=spf1 a:mailmx.example.net ~all\"" {
		t.Errorf("SPF after the retirement: %+v", r)
	}
	if again, _ := RetireLegacyMailHosts(ctx, cf.db, cf, "mailmx.example.net", false); len(again.Changes) != 0 {
		t.Errorf("a second run still plans %+v", again.Changes)
	}

	// 3. The sweep itself, when the new IP is already there.
	add("example.com", a("x.example.com", old), a("x.example.com", now), a("y.example.com", old))
	if n, err := cf.UpdateWebRecordsForServerIPChange(ctx, old, now); err != nil || n != 2 {
		t.Errorf("sweep changed %d, %v; want 2", n, err)
	}
	if got := aRecords(mock, "example.com"); !reflect.DeepEqual(got, map[string][]string{"x.example.com": {now}, "y.example.com": {now}}) {
		t.Errorf("after sweep: %v", got)
	}
}

func eventMentions(job *models.CloudflareSyncJob, text string) bool {
	for _, e := range job.Events {
		if strings.Contains(e.Message, text) {
			return true
		}
	}
	return false
}

func TestServerDocIPs(t *testing.T) {
	got := serverDocIPs(map[string]any{
		"current_ip": "3.3.3.3", "previous_ip": "2.2.2.2",
		"ip_history": []any{map[string]any{"ip": "1.1.1.1"}, map[string]any{"ip": ""}},
	})
	if !reflect.DeepEqual(got, []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"}) {
		t.Errorf("got %v", got)
	}
}

func TestDropDuplicateARowsAndIPv6Guess(t *testing.T) {
	db, cleanup := mongoTestDB(t)
	defer cleanup()
	ctx := context.Background()
	z1, z2 := primitive.NewObjectID(), primitive.NewObjectID()
	for id, d := range map[primitive.ObjectID]string{z1: "example.com", z2: "other.com"} {
		if _, err := db.Collection(database.ColDNSZones).InsertOne(ctx, bson.M{"_id": id, "domain": d}); err != nil {
			t.Skipf("local mongo not writable: %v", err)
		}
	}
	keep := primitive.NewObjectID()
	for _, r := range []bson.M{
		{"zone_id": z1, "type": "A", "name": "new", "value": "9.9.9.9"},
		{"_id": keep, "zone_id": z1, "type": "A", "name": "new.example.com", "value": "9.9.9.9", "cf_record_id": "x"},
		{"zone_id": z1, "type": "A", "name": "new", "value": "5.5.5.5"},
		{"zone_id": z2, "type": "A", "name": "new", "value": "9.9.9.9"},
		{"zone_id": z1, "type": "AAAA", "name": "new", "value": "2001:db8::1"},
		{"zone_id": z1, "type": "AAAA", "name": "ext", "value": "2001:db8::2"},
		{"zone_id": z2, "type": "AAAA", "name": "ext", "value": "2001:db8::2"},
	} {
		if _, err := db.Collection(database.ColDNSRecords).InsertOne(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if v6 := inferOldServerIPv6(ctx, db, "1.2.3.4", "9.9.9.9"); v6 != "2001:db8::1" {
		t.Errorf("old IPv6 = %q; an address of names hosted elsewhere must not win", v6)
	}
	n, err := dropDuplicateARows(ctx, db, "9.9.9.9")
	if err != nil || n != 1 {
		t.Fatalf("removed %d, %v; want 1", n, err)
	}
	if c, _ := db.Collection(database.ColDNSRecords).CountDocuments(ctx, bson.M{"_id": keep}); c != 1 {
		t.Error("the row linked to Cloudflare was dropped instead of its copy")
	}
}
