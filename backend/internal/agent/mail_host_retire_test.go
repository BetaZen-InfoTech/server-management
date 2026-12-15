package agent

import (
	"reflect"
	"testing"
)

func TestFilterMailSNI(t *testing.T) {
	keep := map[string]bool{"mailmx.example.net": true, "mail.keep.com": true}
	drop := func(h string) bool { return isRetirableMailHost(h, keep) }

	sni := "mail.a.com /k,/c\nmailmx.example.net /k2,/c2\nmail.keep.com /k3,/c3\n\nmail.b.org /k4,/c4\n"
	out, gone := filterSNIMap(sni, drop)
	if out != "mailmx.example.net /k2,/c2\nmail.keep.com /k3,/c3\n" || !reflect.DeepEqual(gone, []string{"mail.a.com", "mail.b.org"}) {
		t.Fatalf("sni = %q %v", out, gone)
	}

	dov := "# Managed by Betazen Server Panel — do not hand-edit.\n\nlocal_name mail.a.com {\n  ssl_cert = </a\n  ssl_key  = </b\n}\n\nlocal_name mail.keep.com {\n  ssl_cert = </c\n}\n\nlocal_name mail.b.org {\n  ssl_cert = </d\n}\n"
	out, gone = filterDovecotSNI(dov, drop)
	want := "# Managed by Betazen Server Panel — do not hand-edit.\n\nlocal_name mail.keep.com {\n  ssl_cert = </c\n}\n"
	if out != want || !reflect.DeepEqual(gone, []string{"mail.a.com", "mail.b.org"}) {
		t.Fatalf("dovecot = %q %v", out, gone)
	}
	if out, gone := filterDovecotSNI("local_name mail.a.com {\n  ssl_cert = </a\n", drop); gone != nil || out != "local_name mail.a.com {\n  ssl_cert = </a\n" {
		t.Fatalf("an unclosed block must leave the file alone: %q %v", out, gone)
	}
	for _, h := range []string{"mail.localhost", "mailmx.example.net", "mail.keep.com", "www.a.com"} {
		if drop(h) {
			t.Errorf("%s must stay", h)
		}
	}
}
