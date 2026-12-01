package services

import "testing"

// TestResolveGuestMailboxCap pins the guest-link mailbox-cap semantics:
//   - nil request  → default 5
//   - explicit 0   → honoured as 0 (pre-fix this was silently coerced to 5, so an
//     integrator could never mint an email-less guest link)
//   - negative     → clamped to 0
//   - mail-off     → forced to 0 regardless of what was requested, so a guest link
//     on a hosting-only domain never offers a mailbox the server would refuse.
func TestResolveGuestMailboxCap(t *testing.T) {
	ptr := func(n int) *int { return &n }

	cases := []struct {
		name        string
		requested   *int
		mailEnabled bool
		want        int
	}{
		{"unset defaults to 5", nil, true, 5},
		{"explicit zero honoured", ptr(0), true, 0},
		{"explicit positive kept", ptr(10), true, 10},
		{"negative clamps to 0", ptr(-3), true, 0},
		{"mail off forces 0 over requested", ptr(10), false, 0},
		{"mail off forces 0 over unset", nil, false, 0},
		{"mail off with explicit 0", ptr(0), false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveGuestMailboxCap(tc.requested, tc.mailEnabled); got != tc.want {
				t.Fatalf("resolveGuestMailboxCap(%v, %v) = %d, want %d", tc.requested, tc.mailEnabled, got, tc.want)
			}
		})
	}
}
