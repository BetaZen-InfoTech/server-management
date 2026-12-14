package services

import (
	"reflect"
	"strings"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
)

func TestParseDig(t *testing.T) {
	const out = `; <<>> DiG 9.18 <<>> +norec @a.gtld-servers.net NS site.com.
;; AUTHORITY SECTION:
site.com.		172800	IN	NS	NS2.host.com.
site.com.		172800	IN	NS	ns1.host.com.
;; ADDITIONAL SECTION:
ns1.host.com.	172800	IN	A	1.2.3.4
ns2.host.com.	172800	IN	A	1.2.3.5`
	if got := parseDig(out, "site.com", "NS"); !reflect.DeepEqual(got, []string{"ns1.host.com", "ns2.host.com"}) {
		t.Errorf("NS: %v", got)
	}
	if got := parseDig(out, "ns1.host.com", "A"); !reflect.DeepEqual(got, []string{"1.2.3.4"}) {
		t.Errorf("A: %v", got)
	}
	if got := parseDig("", "site.com", "NS"); got != nil {
		t.Errorf("no answer: %v", got)
	}
	msg := RegistryNSMessage([]RegistryNSIssue{{Nameserver: "ns1.host.com", RegistryIPs: []string{"1.2.3.4"},
		ServerIP: "9.9.9.9", Registrable: "host.com", Domains: []string{"site.com"}}})
	for _, want := range []string{"1.2.3.4", "ns1.host.com", "site.com", "9.9.9.9", "registrar of host.com"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message misses %q: %s", want, msg)
		}
	}
}

func TestRenewableNames(t *testing.T) {
	st := map[string]nameState{"a.com": nameExists, "www.a.com": nameExists, "cname.a.com": nameGone,
		"cname.b.com": nameUnknown, "b.com": nameExists, "x.b.com": nameUnknown, "dead.com": nameGone}
	for _, c := range []struct {
		name  string
		names []string
		want  []string
	}{
		{"a.com", []string{"a.com", "cname.a.com", "www.a.com"}, []string{"a.com", "www.a.com"}},
		{"a.com", []string{"a.com", "www.a.com"}, nil},               // nothing missing: certbot's job
		{"a.com", []string{"a.com"}, nil},                            // single name
		{"b.com", []string{"b.com", "cname.b.com"}, []string{"b.com"}}, // alias the panel dropped
		{"b.com", []string{"b.com", "cname.b.com", "x.b.com"}, nil},  // x may exist: wait
		{"dead.com", []string{"cname.a.com", "dead.com"}, nil},       // the domain itself is gone
		{"a.com", []string{"*.a.com", "a.com", "cname.a.com"}, nil},  // wildcard
		{"a.com", []string{"b.com", "cname.a.com"}, nil},             // not its own certificate
	} {
		got := renewableNames(agent.LetsEncryptCert{Name: c.name, DNSNames: c.names}, func(n string) nameState { return st[n] })
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%v: %v, want %v", c.names, got, c.want)
		}
	}
}
