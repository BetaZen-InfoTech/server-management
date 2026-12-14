package services

import (
	"context"
	"strings"
	"testing"

	"github.com/betazeninfotech/whm-cpanel-management/internal/models"
)

func TestDeriveUsernameAvoidsReserved(t *testing.T) {
	for _, c := range []struct{ email, name, want string }{
		{"john@example.com", "John Doe", "john"},
		{"alice.smith@example.com", "Alice", "alice.smith"},
		{"root@example.com", "Rooty Site", "rootysite"},
		{"www-data@example.com", "", "user"},
		{"mysql@example.com", "mysql", "user"},
		{"7up@example.com", "Seven", "seven"},
		{"", "", "user"},
	} {
		if got := deriveUsername(c.email, c.name); got != c.want {
			t.Errorf("deriveUsername(%q, %q) = %q, want %q", c.email, c.name, got, c.want)
		}
	}
}

func TestEnsureUserRefusesSystemAccounts(t *testing.T) {
	for _, u := range []string{"root", "www-data", "mongodb", "0"} {
		err := ensureUser(context.Background(), u)
		if err == nil || strings.Contains(err.Error(), "failed to create user") {
			t.Errorf("ensureUser(%q) = %v, want a refusal before useradd", u, err)
		}
	}
}

func TestRunnableUsername(t *testing.T) {
	for name, want := range map[string]bool{"vendor1": true, "": false, "root": false, "0": false} {
		if got := runnableUsername(name); got != want {
			t.Errorf("runnableUsername(%q) = %v, want %v", name, got, want)
		}
	}
}

func scopeCtx(role string, usernames ...string) context.Context {
	return WithCallerScope(context.Background(), &CallerScope{Role: role, usernames: usernames, loaded: true})
}

func TestAssertRunAs(t *testing.T) {
	for _, c := range []struct {
		name string
		ctx  context.Context
		user string
		ok   bool
	}{
		{"tenant, own account", scopeCtx("customer", "site1"), "site1", true},
		{"tenant, root", scopeCtx("customer", "site1"), "root", false},
		{"tenant, other tenant", scopeCtx("vendor_admin", "site1"), "site2", false},
		{"tenant, blank", scopeCtx("vendor_admin", "site1"), "", false},
		{"owner, root", scopeCtx("vendor_owner"), "root", true},
		{"internal call", context.Background(), "root", true},
	} {
		if err := assertRunAs(c.ctx, nil, c.user); (err == nil) != c.ok {
			t.Errorf("%s: err = %v, want ok = %v", c.name, err, c.ok)
		}
	}
}

// A blank user means root, which only the platform owner may schedule as. The
// nil db proves the refusal happens before anything is stored.
func TestCronCreateRefusesRootForTenants(t *testing.T) {
	s := &CronService{}
	for _, user := range []string{"", "root"} {
		req := &models.CreateCronRequest{User: user, Command: "id", Schedule: "* * * * *"}
		if _, err := s.Create(scopeCtx("vendor_admin", "site1"), req); err == nil {
			t.Errorf("user %q: tenant created a root cron job", user)
		}
	}
}
