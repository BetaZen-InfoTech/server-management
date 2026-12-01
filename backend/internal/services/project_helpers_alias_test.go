package services

import (
	"strings"
	"testing"
)

// TestExpandImplicitAliases_NoCname pins the v3.1.296 contract: the helper that
// feeds BOTH nginx server_name AND the Let's Encrypt SAN list for projects now
// emits ONLY the www.<x> variant — never the legacy cname.<x> flat alias, which
// was removed end-to-end (no DNS record is created for it on any path, so a
// cname SAN would only fail HTTP-01 and burn an LE failed-auth slot).
func TestExpandImplicitAliases_NoCname(t *testing.T) {
	got := expandImplicitAliases("a.com", []string{"b.com"})

	var haveWWWPrimary, haveWWWAlias bool
	for _, h := range got {
		if strings.HasPrefix(h, "cname.") {
			t.Errorf("expandImplicitAliases must not emit a cname alias; got %q in %v", h, got)
		}
		switch h {
		case "www.a.com":
			haveWWWPrimary = true
		case "www.b.com":
			haveWWWAlias = true
		}
	}
	if !haveWWWPrimary {
		t.Errorf("expected www.a.com (primary's www) in %v", got)
	}
	if !haveWWWAlias {
		t.Errorf("expected www.b.com (alias's www) in %v", got)
	}
}

// TestExpandImplicitAliases_PreservesOperatorCname makes sure removing the
// AUTO-generation of cname didn't start STRIPPING a cname alias an operator
// explicitly stored on a project (e.g. a legacy linked domain). The recursion
// guard skips the cname. prefix, so such an entry passes through untouched
// rather than becoming www.cname.<x>.
func TestExpandImplicitAliases_PreservesOperatorCname(t *testing.T) {
	got := expandImplicitAliases("a.com", []string{"cname.legacy.example"})
	found := false
	for _, h := range got {
		if h == "cname.legacy.example" {
			found = true
		}
		if h == "www.cname.legacy.example" {
			t.Errorf("must not expand an operator-stored cname alias into www.cname.<x>; got %v", got)
		}
	}
	if !found {
		t.Errorf("operator-stored cname.legacy.example must be preserved; got %v", got)
	}
}
