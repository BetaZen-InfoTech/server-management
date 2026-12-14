package services

import (
	"context"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
)

// certRepairPerRun keeps one run far below Let's Encrypt's 50 certificates per
// registered domain per week.
const certRepairPerRun = 25

type nameState int

const (
	nameUnknown nameState = iota // the lookup failed: never act on this
	nameExists
	nameGone
)

// RepairBlockedRenewals reissues certificates that can no longer renew because
// one of their names does not exist any more. Let's Encrypt refuses the whole
// certificate for one missing name, so an old cname.<site> alias would let the
// site itself run out. Only names that are certainly gone are left out, and a
// certificate whose names all exist is left to certbot's own timer.
func (s *SSLService) RepairBlockedRenewals(ctx context.Context) (fixed, failed int) {
	for _, c := range agent.WebrootCertsExpiringBefore(time.Now().Add(30 * 24 * time.Hour)) {
		if ctx.Err() != nil || fixed+failed >= certRepairPerRun {
			break
		}
		keep := renewableNames(c, func(name string) nameState { return lookupNameState(ctx, name) })
		if keep == nil {
			continue
		}
		if err := agent.ReissueWithNames(ctx, c.Name, "admin@"+c.Name, keep); err != nil {
			failed++
			log.Warn().Err(err).Str("cert", c.Name).Msg("could not renew the certificate without its missing names")
			if isRateLimited(err) {
				break
			}
			continue
		}
		fixed++
		log.Info().Str("cert", c.Name).Strs("names", keep).Msg("certificate renewed without the names that no longer exist")
	}
	if fixed > 0 {
		if err := agent.ReloadNginx(ctx); err != nil {
			log.Warn().Err(err).Msg("nginx reload after certificate repair failed")
		}
	}
	return fixed, failed
}

// renewableNames returns the names to reissue c with, or nil when c should be
// left alone: nothing is missing, its main name is missing, or a lookup failed.
func renewableNames(c agent.LetsEncryptCert, state func(string) nameState) []string {
	if len(c.DNSNames) < 2 || state(c.Name) != nameExists {
		return nil
	}
	keep := []string{c.Name}
	gone, hasMain := 0, false
	for _, n := range c.DNSNames {
		if strings.HasPrefix(n, "*.") {
			return nil
		}
		if strings.EqualFold(n, c.Name) {
			hasMain = true
			continue
		}
		switch state(n) {
		case nameExists:
			keep = append(keep, n)
		case nameGone:
			gone++
		default:
			// An unanswered cname.<x> alias is one the panel stopped creating in
			// v3.1.296; any other unanswered name may well exist.
			if !strings.HasPrefix(n, "cname.") {
				return nil
			}
			gone++
		}
	}
	if gone == 0 || !hasMain {
		return nil
	}
	return keep
}

// lookupNameState asks public resolvers about a name. Several tries, because a
// nameserver on a single IP sometimes leaves a query unanswered.
func lookupNameState(ctx context.Context, name string) nameState {
	st := nameUnknown
	for i := 0; i < 3; i++ {
		cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		addrs, err := publicDNSResolver().LookupHost(cctx, name)
		cancel()
		if err == nil && len(addrs) > 0 {
			return nameExists
		}
		var de *net.DNSError
		if errors.As(err, &de) && de.IsNotFound {
			if st == nameGone {
				return nameGone // said twice
			}
			st = nameGone
		}
		select {
		case <-ctx.Done():
			return nameUnknown
		case <-time.After(time.Second):
		}
	}
	return st
}
