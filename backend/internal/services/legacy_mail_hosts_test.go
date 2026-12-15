package services

import (
	"reflect"
	"testing"
)

func TestLegacyMailHostsAndPlan(t *testing.T) {
	ours := map[string]bool{"9.9.9.9": true, "1.2.3.4": true}
	z := zoneRecords{Zone: "example.com", Where: "powerdns", Recs: []zoneRec{
		{Type: "A", Name: "mail.example.com", Content: "9.9.9.9"},
		{Type: "AAAA", Name: "mail.example.com", Content: "2001:db8::1"},
		{Type: "A", Name: "mail.shop.example.com", Content: "1.2.3.4"},       // old server: ours
		{Type: "A", Name: "mail.mixed.example.com", Content: "9.9.9.9"},      // one address is not ours
		{Type: "A", Name: "mail.mixed.example.com", Content: "203.0.113.7"},  //
		{Type: "A", Name: "mail.google.example.com", Content: "203.0.113.8"}, // somebody else's
		{Type: "CNAME", Name: "mail.alias.example.com", Content: "mailmx.example.net."},
		{Type: "A", Name: "mail.site.example.com", Content: "9.9.9.9"}, // a site of its own
		{Type: "A", Name: "mailmx.example.com", Content: "9.9.9.9"},    // not mail.<x>
		{Type: "MX", Name: "example.com", Content: "10 mail.example.com."},
		{Type: "MX", Name: "example.com", Content: "10 mailmx.example.net."},
		{Type: "MX", Name: "shop.example.com", Content: "10 mail.shop.example.com."},
		{Type: "MX", Name: "ext.example.com", Content: "10 mail.google.example.com."},
		{Type: "TXT", Name: "example.com", Content: `"v=spf1 ip4:1.2.3.4 ~all"`},
		{Type: "TXT", Name: "shop.example.com", Content: `"v=spf1 a:mail.shop.example.com include:_spf.google.com ~all"`},
		{Type: "TXT", Name: "ext.example.com", Content: `"v=spf1 ip4:203.0.113.8 ~all"`},
		{Type: "TXT", Name: "mail._domainkey.example.com", Content: `"v=DKIM1; k=rsa; p=abc"`},
		{Type: "TXT", Name: "two.example.com", Content: `"v=spf1 a:mailmx.example.net ~all"`},
		{Type: "TXT", Name: "two.example.com", Content: `"v=spf1 ip4:9.9.9.9 ~all"`},
	}}
	hosts := legacyMailHosts(z, "mailmx.example.net", ours, map[string]bool{"mail.site.example.com": true})
	want := map[string]bool{"mail.example.com": true, "mail.shop.example.com": true, "mail.alias.example.com": true}
	if !reflect.DeepEqual(hosts, want) {
		t.Fatalf("hosts = %v", hosts)
	}
	var got []string
	for _, c := range planMailHostRetire(z, "mailmx.example.net", ours, hosts) {
		got = append(got, c.Action+" "+c.Type+" "+c.Name+" "+c.To)
	}
	wantPlan := []string{
		"delete A mail.example.com ",
		"delete AAAA mail.example.com ",
		"delete A mail.shop.example.com ",
		"delete CNAME mail.alias.example.com ",
		"delete MX example.com ",
		"update MX shop.example.com mailmx.example.net",
		`update TXT example.com "v=spf1 a:mailmx.example.net ~all"`,
		`update TXT shop.example.com "v=spf1 a:mailmx.example.net include:_spf.google.com ~all"`,
		"delete TXT two.example.com ",
	}
	if !reflect.DeepEqual(got, wantPlan) {
		t.Fatalf("plan:\n%v\nwant\n%v", got, wantPlan)
	}
	if mxValueFor("powerdns", "20 mail.example.com.", "mailmx.example.net") != "20 mailmx.example.net." ||
		mxValueFor("panel", "mail.example.com.", "mailmx.example.net") != "mailmx.example.net." ||
		mxValueFor("cloudflare", "mail.example.com", "mailmx.example.net") != "mailmx.example.net" {
		t.Error("mxValueFor")
	}
}
