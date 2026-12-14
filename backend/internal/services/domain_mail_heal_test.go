package services

import (
	"context"
	"errors"
	"reflect"
	"sort"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestPanelMailShapeMatch(t *testing.T) {
	p := panelMailShape{zone: "example.com", mailHost: "mx.panel.com", ips: map[string]bool{"1.2.3.4": true}}
	for _, c := range []struct {
		typ, name, value string
		want             bool
	}{
		{"MX", "shop", "mx.panel.com.", true},
		{"MX", "shop.example.com", "10 mx.panel.com.", true}, // zone listing form
		{"MX", "shop", "mail.example.com", true},             // pre shared-host
		{"MX", "shop", "aspmx.l.google.com.", false},
		{"TXT", "shop", `"v=spf1 a:mx.panel.com ~all"`, true},
		{"TXT", "shop", "v=spf1 ip4:1.2.3.4 ~all", true},
		{"TXT", "shop", "v=spf1 ip4:9.9.9.9 ~all", false}, // someone else's sender
		{"TXT", "shop", "v=spf1 a:mx.panel.com include:sendgrid.net ~all", false},
		{"TXT", "_dmarc.shop", "v=DMARC1; p=none; rua=mailto:admin@shop.example.com", true},
		{"TXT", "_dmarc.shop", "v=DMARC1; p=reject; rua=mailto:admin@shop.example.com", false},
		{"TXT", "mail._domainkey.shop", "v=DKIM1; k=rsa; p=A", false},
		{"A", "mail.shop", "1.2.3.4", false},
		{"A", "shop", "1.2.3.4", false},
	} {
		if _, ok := p.match(models.DNSRecord{Type: c.typ, Name: c.name, Value: c.value}); ok != c.want {
			t.Errorf("%s %s %q = %v, want %v", c.typ, c.name, c.value, ok, c.want)
		}
	}
}

func TestWebOnlyDomains(t *testing.T) {
	row := func(k string, v any) map[string]any { return map[string]any{k: v} }
	off := webOnlyDomains(
		[]map[string]any{row("domain", "Web.Example.com"), row("domain", "box.example.com"), row("domain", "fwd.example.com"),
			{"domain": "flag.example.com", "mail": true}},
		[]map[string]any{row("email", "Info@Box.example.com")},
		[]map[string]any{row("source", "x@fwd.example.com")})
	if !reflect.DeepEqual(off, map[string]bool{"web.example.com": true}) {
		t.Errorf("web only = %v", off)
	}
}

func TestZoneLineMX(t *testing.T) {
	p := panelMailShape{zone: "example.com", mailHost: "mx.panel.com"}
	custom := p.customMXHosts(zoneLineMX("; note\nshop.example.com\t60\tIN\tMX\t10 mx.panel.com.\n" +
		"g.example.com 60 IN MX 1 aspmx.l.google.com.\nh.example.com. 60 MX 5 mail.other.com.\nshop.example.com 60 IN A 1.2.3.4\n"))
	if !reflect.DeepEqual(custom, map[string]bool{"g.example.com": true, "h.example.com": true}) {
		t.Errorf("custom = %v", custom)
	}
}

// After a transfer: mail flags come back only where there is mail, and only the
// panel's own leftovers on web-only subdomains are listed and removed.
func TestMailAfterTransfer(t *testing.T) {
	db, cleanup := mongoTestDB(t)
	defer cleanup()
	ctx := context.Background()
	ins := func(col string, doc bson.M) {
		t.Helper()
		if _, err := db.Collection(col).InsertOne(ctx, doc); err != nil {
			t.Skipf("local mongo not writable: %v", err)
		}
	}
	zone, ext := primitive.NewObjectID(), primitive.NewObjectID()
	ins(database.ColDNSZones, bson.M{"_id": zone, "domain": "example.com"})
	ins(database.ColDNSZones, bson.M{"_id": ext, "domain": "google.org"})
	for _, d := range []string{"example.com", "google.org", "web.example.com", "box.example.com", "own.example.com", "api.example.net"} {
		ins(database.ColDomains, bson.M{"domain": d, "user": "u"})
	}
	ins(database.ColMailboxes, bson.M{"email": "info@box.example.com"})
	ins(database.ColDNSRecords, bson.M{"zone_id": ext, "type": "MX", "name": "@", "value": "aspmx.l.google.com."})
	for _, h := range []string{"@", "web", "box", "own"} {
		dmarc, fqdn, mx := "_dmarc", "example.com", defaultMailHost+"."
		if h != "@" {
			dmarc, fqdn = "_dmarc."+h, h+".example.com"
		}
		if h == "own" {
			mx = "aspmx.l.google.com."
		}
		ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": "MX", "name": h, "value": mx})
		ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": "TXT", "name": h, "value": "v=spf1 a:" + defaultMailHost + " ~all"})
		ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": "TXT", "name": dmarc, "value": "v=DMARC1; p=none; rua=mailto:admin@" + fqdn})
	}
	ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": "TXT", "name": "web", "value": "google-site-verification=x"})
	ins(database.ColDNSRecords, bson.M{"zone_id": zone, "type": "A", "name": "web", "value": "1.2.3.4"})

	s := NewDNSService(db)
	healed, err := s.HealDomainMailFlags(ctx)
	if err != nil || !reflect.DeepEqual(healed, []string{"box.example.com", "example.com"}) {
		t.Fatalf("healed = %v, %v", healed, err)
	}
	if again, _ := s.HealDomainMailFlags(ctx); len(again) != 0 {
		t.Errorf("second run changed %v", again)
	}

	list, err := s.UnusedSubdomainMail(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, u := range list {
		names = append(names, u.Record.Type+" "+u.Record.Name)
	}
	sort.Strings(names)
	if want := []string{"MX web", "TXT _dmarc.web", "TXT web"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("listed %v, want %v", names, want)
	}

	count := func() int64 {
		n, _ := db.Collection(database.ColDNSRecords).CountDocuments(ctx, bson.M{"zone_id": zone})
		return n
	}
	before := count()
	fail := func(context.Context, primitive.ObjectID, string, string, string) error {
		return errors.New("pdns down")
	}
	if n, err := s.removeUnusedMailRecords(ctx, list, fail); n != 0 || err == nil || count() != before {
		t.Errorf("PowerDNS failure: removed %d, err %v, rows %d want %d", n, err, count(), before)
	}
	ok := func(context.Context, primitive.ObjectID, string, string, string) error { return nil }
	if n, err := s.removeUnusedMailRecords(ctx, list, ok); n != 3 || err != nil || count() != before-3 {
		t.Errorf("removed %d, err %v, rows %d want %d", n, err, count(), before-3)
	}
}
