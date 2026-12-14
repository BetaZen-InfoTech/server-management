package services

import (
	"context"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestMailRecordHost(t *testing.T) {
	for _, c := range []struct {
		typ, name, value, host string
		mail                   bool
	}{
		{"MX", "shop", "mx.host.", "shop.example.com", true},
		{"TXT", "shop", "v=spf1 -all", "shop.example.com", true},
		{"TXT", "_dmarc.shop", "v=DMARC1; p=none", "shop.example.com", true},
		{"TXT", "mail._domainkey.shop", "v=DKIM1; p=A", "shop.example.com", true},
		{"A", "mail.shop", "1.2.3.4", "shop.example.com", true},
		{"A", "mail", "1.2.3.4", "example.com", true},
		{"MX", "@", "mx.host.", "example.com", true},
		{"A", "shop", "1.2.3.4", "", false},
		{"TXT", "shop", "google-site-verification=x", "", false},
	} {
		host, ok := mailRecordHost(models.DNSRecord{Type: c.typ, Name: c.name, Value: c.value}, "example.com")
		if ok != c.mail || host != c.host {
			t.Errorf("%s %s = %q,%v want %q,%v", c.typ, c.name, host, ok, c.host, c.mail)
		}
	}
}

// A sync must not add mail records for a web-only subdomain, and must still send
// them for the apex and for every subdomain that really has mail.
func TestCloudflareSync_SkipsMailForWebOnlySubdomains(t *testing.T) {
	db, cleanup := mongoTestDB(t)
	defer cleanup()
	ctx := context.Background()
	mock := newMockCF()
	defer mock.server.Close()
	cf := NewCloudflareService(db, []byte("0123456789abcdef0123456789abcdef"))
	cf.SetAPIBase(mock.server.URL)
	if _, err := cf.Save(ctx, &SaveCloudflareRequest{AccountID: "a", APIToken: "int-test-token", Enabled: true, DefaultProvider: "cloudflare"}); err != nil {
		t.Skipf("local mongo not writable: %v", err)
	}
	ins := func(col string, doc bson.M) {
		t.Helper()
		if _, err := db.Collection(col).InsertOne(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	zone := primitive.NewObjectID()
	ins(database.ColDNSZones, bson.M{"_id": zone, "domain": "example.com"})
	ins(database.ColDomains, bson.M{"domain": "example.com", "user": "u"})     // apex, no flag (legacy)
	ins(database.ColDomains, bson.M{"domain": "web.example.com", "user": "u"}) // web only
	ins(database.ColDomains, bson.M{"domain": "flag.example.com", "user": "u", "mail": true})
	ins(database.ColDomains, bson.M{"domain": "box.example.com", "user": "u"})      // legacy, has a mailbox
	ins(database.ColDomains, bson.M{"domain": "fwd.example.com", "user": "u"})      // legacy, has a forwarder
	ins(database.ColDomains, bson.M{"domain": "web.otherexample.com", "user": "u"}) // different zone
	ins(database.ColMailboxes, bson.M{"email": "Info@Box.Example.com"})
	ins(database.ColForwarders, bson.M{"source": "x@fwd.example.com"})
	add := func(typ, name, value string) {
		ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": typ, "name": name, "value": value, "ttl": 60, "priority": 10})
	}
	hosts := map[string]bool{"@": true, "web": false, "flag": true, "box": true, "fwd": true, "unhosted": true}
	for h := range hosts {
		dmarc := "_dmarc"
		if h != "@" {
			dmarc += "." + h
		}
		add("A", h, "1.2.3.4")
		add("MX", h, "mx.host.")
		add("TXT", h, "v=spf1 a:mx.host ~all")
		add("TXT", dmarc, "v=DMARC1; p=none")
	}
	if _, err := cf.ConnectDomain(ctx, "example.com"); err != nil {
		t.Fatal(err)
	}
	s := NewCloudflareSyncJobService(db, cf)
	run := func() *models.CloudflareSyncJob {
		job, err := s.StartSyncDomain(ctx, "example.com", true, primitive.NilObjectID, primitive.NilObjectID)
		if err != nil {
			t.Fatal(err)
		}
		pollJob(t, s, job.ID)
		job, _ = s.GetSyncJob(ctx, job.ID)
		return job
	}
	run()
	for h, want := range hosts {
		fq := normalizeName(h, "example.com")
		if mock.findRec("example.com", "A", fq) == nil {
			t.Errorf("%s: web record missing", fq)
		}
		for _, name := range []string{fq, "_dmarc." + fq} {
			if got := mock.findRec("example.com", "TXT", name) != nil; got != want {
				t.Errorf("TXT %s present=%v want %v", name, got, want)
			}
		}
		if got := mock.findRec("example.com", "MX", fq) != nil; got != want {
			t.Errorf("MX %s present=%v want %v", fq, got, want)
		}
	}
	if j := run(); j.Created != 0 || j.Updated != 0 || j.Deleted != 0 {
		t.Errorf("second sync is not a no-op: %+v", j)
	}
}
