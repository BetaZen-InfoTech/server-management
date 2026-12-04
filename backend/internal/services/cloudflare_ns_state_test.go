package services

import (
	"strings"
	"testing"
)

// TestDeriveNameserverState pins the Cloudflare nameserver-state logic, above all
// the "nameserver_mismatch" case: the registrar points at Cloudflare nameservers
// that are a DIFFERENT pair than the panel's zone assigned. The old code reported
// that as a generic "not yet delegated" and steered the operator to copy the
// panel's pair — which took konsultkaro.com down (its live zone was in another
// Cloudflare account with a different pair).
func TestDeriveNameserverState(t *testing.T) {
	ours := []string{"hayes.ns.cloudflare.com", "priscilla.ns.cloudflare.com"}
	otherCF := []string{"alfred.ns.cloudflare.com", "meera.ns.cloudflare.com"}
	registrarOther := []string{"dns1.registrar.example", "dns2.registrar.example"}

	cases := []struct {
		name          string
		zoneStatus    string
		cfNS          []string
		current       []string
		lookupFailed  bool
		wantState     string
		wantDelegated bool
	}{
		{"active wins", "active", ours, ours, false, "active", true},
		{"paused", "paused", ours, ours, false, "paused", true},
		{"delegated pending activation", "pending", ours, ours, false, "pending_activation", true},
		{"delegated with extra current NS", "pending", ours, append(append([]string{}, ours...), "x.ns.cloudflare.com"), false, "pending_activation", true},
		{"MISMATCH: registrar on a different Cloudflare pair", "pending", ours, otherCF, false, "nameserver_mismatch", false},
		{"registrar on non-cloudflare NS", "pending", ours, registrarOther, false, "nameserver_update_required", false},
		{"lookup failed, no current", "pending", ours, nil, true, "nameserver_update_required", false},
		{"no current, lookup ok", "pending", ours, nil, false, "nameserver_update_required", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			state, msg, delegated := deriveNameserverState(tc.zoneStatus, tc.cfNS, tc.current, tc.lookupFailed)
			if state != tc.wantState {
				t.Fatalf("state = %q, want %q (msg=%q)", state, tc.wantState, msg)
			}
			if delegated != tc.wantDelegated {
				t.Fatalf("delegated = %v, want %v", delegated, tc.wantDelegated)
			}
			// The mismatch message must name BOTH pairs so the operator can see the
			// conflict instead of blindly copying the wrong one.
			if tc.wantState == "nameserver_mismatch" {
				for _, want := range []string{"alfred.ns.cloudflare.com", "hayes.ns.cloudflare.com", "do NOT", "different Cloudflare account"} {
					if !strings.Contains(msg, want) {
						t.Fatalf("mismatch message missing %q: %s", want, msg)
					}
				}
			}
		})
	}
}
