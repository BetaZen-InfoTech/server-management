package services

// Local answers for self-hosted domains ("loopback hosts").
//
// An app on this server that calls its own API by the public name
// (https://api.example.com) leaves the server when that name is behind
// Cloudflare: the request goes to a Cloudflare edge — for this network often
// one in Europe — and comes back. Measured on the live server: 2–6 s for a call
// that takes 1 ms on loopback. The remedy is a line in /etc/hosts that points
// the name at 127.0.0.1, where nginx serves the same vhost with the same
// certificate.
//
// That list was kept by hand and was lost at every server move. It is also not
// safe to guess: a vhost and a valid certificate for a name can exist here
// while the public site is served by another server (the name was moved away,
// or an apex points elsewhere on purpose). A wrong line sends every local call
// for that name to the wrong copy.
//
// So each name is proven before it can be turned on:
//  1. this server's nginx answers it locally, over https, with a certificate a
//     strict client accepts;
//  2. the public DNS answer is not already this server (then there is nothing
//     to gain);
//  3. a random file placed in this server's ACME challenge folder can be
//     fetched over the public route, through every public address;
//  4. the site's front page answers with the same status over the public route
//     and on this server (an edge rule or an access list would make them differ).
//
// A name that fails a check is removed again. A check that could not be
// completed (timeout, Cloudflare challenge, 5xx) changes nothing for the
// moment: the name keeps the state it had, for at most a week without a new
// proof.
//
// Passing the checks makes a name "available", not local. The owner turns each
// name on in WHM, because a local answer is not right for every name: an app
// that refuses to send webhooks to local addresses (the usual SSRF protection)
// can no longer deliver to a site whose name answers with 127.0.0.1. The daily
// run never adds a name on its own; it only re-proves the chosen ones.

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
)

// Paths. Variables only so the tests can point them at a temporary folder.
var (
	loopbackHostsFile     = "/etc/hosts"
	loopbackCloudTemplate = "/etc/cloud/templates/hosts.debian.tmpl" // cloud-init rebuilds /etc/hosts from it at boot
	loopbackStateFile     = "/var/lib/serverpanel/loopback-hosts.json"
	loopbackBackupDir     = "/var/backups/bzpanel"
	loopbackLockFile      = "/run/bzpanel-loopback.lock" // shared by the panel and the bzpanel command
)

const (
	loopbackBegin     = "# BEGIN bzpanel-loopback"
	loopbackEnd       = "# END bzpanel-loopback"
	loopbackBeginLine = loopbackBegin + " (sites on this server that call their own API: answer locally, not through Cloudflare)"

	loopbackWorkers      = 8
	loopbackRunTimeout   = 20 * time.Minute
	loopbackNameTimeout  = 50 * time.Second
	loopbackCertMinLeft  = 48 * time.Hour
	loopbackProofMaxAge  = 7 * 24 * time.Hour // a kept name without a new proof for this long is removed
	loopbackMaxPublicIPs = 4
	loopbackBackupsKept  = 20
)

// Status of one name after a check.
const (
	LoopbackMapped    = "mapped"               // answered locally
	LoopbackAvailable = "available"            // passed every check, not turned on by the owner
	LoopbackDirect    = "direct"               // public DNS already is this server
	LoopbackElsewhere = "elsewhere"            // the public route ends on another server, or answers differently
	LoopbackNotServed = "not_served_here"      // nginx here does not answer the name
	LoopbackNoCert    = "no_valid_certificate" // a strict client would reject the local certificate
	LoopbackNoDNS     = "no_public_dns"        // the name has no public address
	LoopbackUnknown   = "unverified"           // a check could not be completed
)

// LoopbackHost is the result for one name.
type LoopbackHost struct {
	Name     string   `json:"name"`
	Status   string   `json:"status"`
	Mapped   bool     `json:"mapped"`
	Selected bool     `json:"selected"`          // the owner turned it on
	UsedBy   []string `json:"used_by,omitempty"` // projects on this server whose settings mention the name
	PublicIP string   `json:"public_ip,omitempty"`
	Detail   string   `json:"detail,omitempty"`

	proven bool // every check passed in this run (not: kept from before)
}

// LoopbackHostsReport is the result of one run.
type LoopbackHostsReport struct {
	RanAt      time.Time      `json:"ran_at"`
	DurationMs int64          `json:"duration_ms"`
	Applied    bool           `json:"applied"` // false: only looked, wrote nothing
	Changed    bool           `json:"changed"` // the list differs from what /etc/hosts had
	Checked    int            `json:"checked"`
	Mapped     []string       `json:"mapped"`
	Added      []string       `json:"added"`
	Removed    []string       `json:"removed"`
	Backup     string         `json:"backup,omitempty"`
	Hosts      []LoopbackHost `json:"hosts"`
	Errors     []string       `json:"errors,omitempty"`
}

// LoopbackHostsState is what the panel shows.
type LoopbackHostsState struct {
	Enabled bool                 `json:"enabled"`
	Running bool                 `json:"running"`
	Last    *LoopbackHostsReport `json:"last,omitempty"`
}

// ErrLoopbackBusy is returned when a run is asked for while one is in progress.
var ErrLoopbackBusy = errors.New("a check is already running")

// ErrLoopbackOff is returned when a name is turned on while the feature is off.
var ErrLoopbackOff = errors.New("local answers are turned off")

// ErrLoopbackBadName is returned for a request that names something other than
// a plain host name.
var ErrLoopbackBadName = errors.New("not a host name")

var (
	loopbackRunMu   sync.Mutex // one run at a time in this process
	loopbackRunning atomic.Bool
	loopbackStateMu sync.Mutex // guards the state file
)

// acquireLoopback takes the run lock: the mutex for this process and the lock
// file for the other one (panel and bzpanel command both write /etc/hosts).
func acquireLoopback() (release func(), ok bool) {
	if !loopbackRunMu.TryLock() {
		return nil, false
	}
	unlockFile, ok := lockLoopbackFile(loopbackLockFile)
	if !ok {
		loopbackRunMu.Unlock()
		return nil, false
	}
	return func() {
		unlockFile()
		loopbackRunMu.Unlock()
	}, true
}

// ─── pure helpers (unit-tested) ─────────────────────────────────────────────

var (
	loopbackNameRe       = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	loopbackServerNameRe = regexp.MustCompile(`(?s)(?:^|[\s;{}])server_name\s+([^;{}]+);`)
	loopbackCommentRe    = regexp.MustCompile(`(?m)#.*$`)
	loopbackAllDigitsRe  = regexp.MustCompile(`^[0-9]+$`)
)

// loopbackCandidateName reports whether n is a plain public host name. The name
// ends up in /etc/hosts, so anything that is not strictly a host name is refused.
func loopbackCandidateName(n string) bool {
	if n == "" || len(n) > 253 || n != strings.ToLower(n) || !loopbackNameRe.MatchString(n) {
		return false
	}
	if net.ParseIP(n) != nil {
		return false
	}
	labels := strings.Split(n, ".")
	tld := labels[len(labels)-1]
	if loopbackAllDigitsRe.MatchString(tld) {
		return false
	}
	switch tld {
	case "localhost", "local", "internal", "test", "invalid", "example", "lan", "home", "arpa":
		return false
	}
	return true
}

// parseServerNames returns the plain host names of every server_name directive
// in an nginx config. Wildcards, regular expressions, "_" and addresses are
// left out.
func parseServerNames(conf string) []string {
	conf = loopbackCommentRe.ReplaceAllString(conf, "")
	seen := map[string]bool{}
	var out []string
	for _, m := range loopbackServerNameRe.FindAllStringSubmatch(conf, -1) {
		for _, n := range strings.Fields(m[1]) {
			n = strings.ToLower(strings.TrimSpace(n))
			if !loopbackCandidateName(n) || seen[n] {
				continue
			}
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// scanHostsNames reads a hosts file once and returns the names inside the
// panel's block (lines for 127.0.0.1 only) and the names on every other line.
func scanHostsNames(content string) (block []string, outside map[string]bool) {
	seen := map[string]bool{}
	outside = map[string]bool{}
	in := false
	for _, line := range strings.Split(content, "\n") {
		t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		switch {
		case strings.HasPrefix(t, loopbackBegin):
			in = true
			continue
		case strings.HasPrefix(t, loopbackEnd):
			in = false
			continue
		case t == "" || strings.HasPrefix(t, "#"):
			continue
		}
		f := strings.Fields(t)
		if len(f) < 2 {
			continue
		}
		for _, n := range f[1:] {
			if strings.HasPrefix(n, "#") {
				break
			}
			n = strings.ToLower(n)
			if !in {
				outside[n] = true
				continue
			}
			if f[0] == "127.0.0.1" && loopbackCandidateName(n) && !seen[n] {
				seen[n] = true
				block = append(block, n)
			}
		}
	}
	sort.Strings(block)
	return block, outside
}

// loopbackBlockNames returns the names inside the panel's block of a hosts file.
func loopbackBlockNames(content string) []string {
	block, _ := scanHostsNames(content)
	return block
}

// renderLoopbackHosts returns content with the panel's block replaced by one
// line per name (or removed when names is empty). Every other line is kept as
// it is. A block that was opened but never closed is refused, so the rest of
// the file can never be taken for part of it.
func renderLoopbackHosts(content string, names []string) (string, error) {
	clean := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if !loopbackCandidateName(n) {
			return "", fmt.Errorf("not a host name: %q", n)
		}
		if !seen[n] {
			seen[n] = true
			clean = append(clean, n)
		}
	}
	sort.Strings(clean)

	var block []string
	if len(clean) > 0 {
		block = append(block, loopbackBeginLine)
		for _, n := range clean {
			block = append(block, "127.0.0.1 "+n)
		}
		block = append(block, loopbackEnd)
	}

	lines := strings.Split(content, "\n")
	var out []string
	in, placed := false, false
	for _, line := range lines {
		t := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if !in && strings.HasPrefix(t, loopbackBegin) {
			in = true
			if !placed {
				out = append(out, block...)
				placed = true
			}
			continue
		}
		if in {
			if strings.HasPrefix(t, loopbackEnd) {
				in = false
			}
			continue
		}
		out = append(out, line)
	}
	if in {
		return "", errors.New("hosts file has a bzpanel-loopback block without an end line; left untouched")
	}
	if !placed && len(block) > 0 {
		// strings.Split leaves one empty element after a final newline.
		for len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, block...)
		out = append(out, "")
	}
	return strings.Join(out, "\n"), nil
}

// Result of a public check of one name.
const (
	loopbackPubHere      = "here"
	loopbackPubElsewhere = "elsewhere"
	loopbackPubUnknown   = "unknown"
)

// classifyPublicProbe turns the answer to the public fetch of the test file
// into here / elsewhere / unknown. Only a definite answer without the file
// counts as "elsewhere"; an error, a 5xx or an access challenge is "unknown".
func classifyPublicProbe(status int, body, token string, offHost bool, err error) string {
	if err != nil {
		return loopbackPubUnknown
	}
	if offHost {
		return loopbackPubElsewhere
	}
	if status == http.StatusOK && strings.TrimSpace(body) == token {
		return loopbackPubHere
	}
	switch {
	case status >= 500, status == http.StatusUnauthorized, status == http.StatusForbidden, status == http.StatusTooManyRequests:
		return loopbackPubUnknown
	}
	return loopbackPubElsewhere
}

// combinePublic folds the result for each public address into one: every
// address has to end here.
func combinePublic(results []string) string {
	if len(results) == 0 {
		return loopbackPubUnknown
	}
	out := loopbackPubHere
	for _, r := range results {
		switch r {
		case loopbackPubElsewhere:
			return loopbackPubElsewhere
		case loopbackPubUnknown:
			out = loopbackPubUnknown
		}
	}
	return out
}

// compareSiteAnswers compares the status of the site's front page over the
// public route with the status on this server (neither follows a redirect).
// The same status means the same site answers both ways. A different one means
// something on the way answers for the site (an edge redirect, an access list
// that only lets Cloudflare in, a client-certificate rule): local callers would
// not get what they get today.
func compareSiteAnswers(local int, localErr error, public int, publicErr error) string {
	inconclusive := func(s int) bool { return s >= 500 || s == http.StatusTooManyRequests }
	switch {
	case localErr != nil || publicErr != nil:
		return loopbackPubUnknown
	case inconclusive(local) || inconclusive(public):
		return loopbackPubUnknown
	case local == public:
		return loopbackPubHere
	case public == http.StatusForbidden:
		// Cloudflare challenges unknown clients on ordinary paths but not on
		// the ACME path: says nothing about where the site lives.
		return loopbackPubUnknown
	}
	return loopbackPubElsewhere
}

// loopbackFacts is everything known about one name after its checks.
type loopbackFacts struct {
	Handmade    bool   // /etc/hosts already has a line for it outside the panel's block
	LocalFailed bool   // nginx here could not be reached at all (restart, reload)
	LocalBadTLS bool   // nginx here presented a certificate a strict client refuses
	LocalServed bool   // nginx here returned the test file for this name
	LocalTLS    bool   // nginx here answered over https with a valid certificate
	DNSFailed   bool   // the public lookup itself failed (not: "no address")
	PublicIPs   int    // number of public A records
	Direct      bool   // one of them is this server
	Public      string // loopbackPub*
	Current     bool   // the name is in /etc/hosts now
}

// decideLoopback says whether a name passes, and why not.
func decideLoopback(f loopbackFacts) (mapped bool, status string) {
	switch {
	case f.Handmade:
		return false, LoopbackUnknown
	case f.LocalBadTLS:
		return false, LoopbackNoCert
	case f.LocalFailed:
		return keepLoopback(f.Current)
	case !f.LocalServed:
		return false, LoopbackNotServed
	case f.DNSFailed:
		return keepLoopback(f.Current)
	case f.PublicIPs == 0:
		return false, LoopbackNoDNS
	case f.Direct:
		return false, LoopbackDirect
	case !f.LocalTLS:
		return false, LoopbackNoCert
	}
	switch f.Public {
	case loopbackPubHere:
		return true, LoopbackMapped
	case loopbackPubElsewhere:
		return false, LoopbackElsewhere
	}
	return keepLoopback(f.Current)
}

// resolveLoopback is decideLoopback with the owner's choice applied: a name that
// was not turned on is never local, however well it passes.
func resolveLoopback(f loopbackFacts, selected bool) (mapped bool, status string) {
	if !selected {
		f.Current = false
	}
	ok, st := decideLoopback(f)
	if ok && !selected {
		return false, LoopbackAvailable
	}
	return ok, st
}

func keepLoopback(current bool) (bool, string) {
	if current {
		return true, LoopbackMapped
	}
	return false, LoopbackUnknown
}

// applyProofAge limits how long a name stays local on "could not check": it
// records when each local name was last proven and drops one that has gone
// loopbackProofMaxAge without a proof.
func applyProofAge(h *LoopbackHost, proven map[string]time.Time, now time.Time) {
	if !h.Mapped {
		delete(proven, h.Name)
		return
	}
	last, known := proven[h.Name]
	switch {
	case h.proven || !known:
		proven[h.Name] = now
	case now.Sub(last) > loopbackProofMaxAge:
		h.Mapped = false
		h.Status = LoopbackUnknown
		h.Detail = strings.TrimSpace(fmt.Sprintf("removed: not proven since %s. %s", last.UTC().Format("2006-01-02"), strings.TrimPrefix(h.Detail, "kept: ")))
		delete(proven, h.Name)
	}
}

func diffNames(before, after []string) (added, removed []string) {
	b, a := map[string]bool{}, map[string]bool{}
	for _, n := range before {
		b[n] = true
	}
	for _, n := range after {
		a[n] = true
	}
	added, removed = []string{}, []string{}
	for _, n := range after {
		if !b[n] {
			added = append(added, n)
		}
	}
	for _, n := range before {
		if !a[n] {
			removed = append(removed, n)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	return added, removed
}

// publicAddress reports whether ip is an address on the public internet. The
// public checks are only ever sent to such an address: a DNS record that points
// into a private or local range gets no request from the panel.
func publicAddress(s string) bool {
	ip := net.ParseIP(s)
	if ip == nil {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		switch {
		case v4[0] == 0, v4[0] >= 224: // "this network", multicast, reserved
			return false
		case v4[0] == 100 && v4[1]&0xc0 == 64: // 100.64.0.0/10 carrier NAT
			return false
		case v4[0] == 198 && (v4[1] == 18 || v4[1] == 19): // benchmarking
			return false
		}
	}
	return true
}

// ─── checks ─────────────────────────────────────────────────────────────────

// loopbackPublicResolvers are asked directly, so /etc/hosts (which this feature
// itself writes) and the server's own resolver never take part in the answer.
var loopbackPublicResolvers = []string{"1.1.1.1:53", "8.8.8.8:53"}

// publicA returns the public A records of name. An empty list with a nil error
// means the name has no address.
func publicA(ctx context.Context, name string) ([]string, error) {
	var lastErr error
	for _, srv := range loopbackPublicResolvers {
		ips, err := queryA(ctx, srv, name)
		if err == nil {
			return ips, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

func queryA(ctx context.Context, server, name string) ([]string, error) {
	qn, err := dnsmessage.NewName(name + ".")
	if err != nil {
		return nil, err
	}
	var idb [2]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return nil, err
	}
	id := binary.BigEndian.Uint16(idb[:])
	msg := dnsmessage.Message{
		Header:    dnsmessage.Header{ID: id, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: qn, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}},
	}
	packed, err := msg.Pack()
	if err != nil {
		return nil, err
	}
	resp, err := dnsExchange(ctx, "udp", server, packed)
	if err == nil && resp.Truncated {
		resp, err = dnsExchange(ctx, "tcp", server, packed) // the answer did not fit in one datagram
	}
	if err != nil {
		return nil, err
	}
	if resp.ID != id || !resp.Response {
		return nil, errors.New("dns: answer does not match the question")
	}
	if resp.RCode != dnsmessage.RCodeSuccess && resp.RCode != dnsmessage.RCodeNameError {
		return nil, fmt.Errorf("dns: %s", resp.RCode.String())
	}
	var ips []string
	for _, a := range resp.Answers {
		if r, ok := a.Body.(*dnsmessage.AResource); ok {
			ips = append(ips, net.IP(r.A[:]).String())
		}
	}
	return ips, nil
}

func dnsExchange(ctx context.Context, network, server string, packed []byte) (*dnsmessage.Message, error) {
	d := net.Dialer{Timeout: 3 * time.Second}
	conn, err := d.DialContext(ctx, network, server)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	var buf []byte
	if network == "tcp" {
		out := make([]byte, 2+len(packed))
		binary.BigEndian.PutUint16(out, uint16(len(packed)))
		copy(out[2:], packed)
		if _, err := conn.Write(out); err != nil {
			return nil, err
		}
		var lb [2]byte
		if _, err := io.ReadFull(conn, lb[:]); err != nil {
			return nil, err
		}
		buf = make([]byte, binary.BigEndian.Uint16(lb[:]))
		if _, err := io.ReadFull(conn, buf); err != nil {
			return nil, err
		}
	} else {
		if _, err := conn.Write(packed); err != nil {
			return nil, err
		}
		buf = make([]byte, 4096)
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		buf = buf[:n]
	}
	var resp dnsmessage.Message
	if err := resp.Unpack(buf); err != nil {
		return nil, err
	}
	return &resp, nil
}

// ownAddresses returns the addresses that are this server: the ones on its
// interfaces and the configured SERVER_IP (a server behind 1:1 NAT does not
// carry its public address on an interface).
func ownAddresses() map[string]bool {
	out := map[string]bool{}
	if ip := net.ParseIP(strings.TrimSpace(os.Getenv("SERVER_IP"))); ip != nil {
		out[ip.String()] = true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() {
			out[ipn.IP.String()] = true
		}
	}
	return out
}

// pinnedClient returns a client whose every connection goes to ip, whatever the
// URL's host resolves to. With follow, redirects are followed only to the same
// host on the standard ports, so the client can never be led to another
// machine; without it, the first answer is the result.
func pinnedClient(ip, host string, offHost *bool, follow bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: 6 * time.Second}
	tr := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			return d.DialContext(ctx, "tcp", net.JoinHostPort(ip, port))
		},
		DisableKeepAlives:     true,
		TLSHandshakeTimeout:   6 * time.Second,
		ResponseHeaderTimeout: timeout,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout + 3*time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !follow {
				return http.ErrUseLastResponse
			}
			p := req.URL.Port()
			if !strings.EqualFold(req.URL.Hostname(), host) || (p != "" && p != "80" && p != "443") {
				if offHost != nil {
					*offHost = true
				}
				return http.ErrUseLastResponse
			}
			if len(via) >= 3 {
				return errors.New("too many redirects")
			}
			return nil
		},
	}
}

// loopbackAnswer is the answer to one check request.
type loopbackAnswer struct {
	Status   int
	Body     string    // first 512 bytes
	OffHost  bool      // a redirect to another host or port was refused
	NotAfter time.Time // end of the certificate, https only
	Err      error
}

// loopbackGet fetches rawURL from ip.
func loopbackGet(ctx context.Context, ip, host, rawURL string, follow bool, timeout time.Duration) loopbackAnswer {
	var a loopbackAnswer
	c := pinnedClient(ip, host, &a.OffHost, follow, timeout)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		a.Err = err
		return a
	}
	req.Header.Set("User-Agent", "bzpanel-loopback-check")
	resp, err := c.Do(req)
	if err != nil {
		a.Err = err
		return a
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	a.Status, a.Body = resp.StatusCode, string(b)
	if resp.TLS != nil && len(resp.TLS.PeerCertificates) > 0 {
		a.NotAfter = resp.TLS.PeerCertificates[0].NotAfter
	}
	return a
}

func isCertError(err error) (string, bool) {
	var ce *tls.CertificateVerificationError
	if errors.As(err, &ce) {
		return ce.Error(), true
	}
	return "", false
}

// checkLoopbackHost runs every check for one name.
func checkLoopbackHost(ctx context.Context, name, token string, own map[string]bool, selected, current, handmade bool) LoopbackHost {
	h := LoopbackHost{Name: name, Selected: selected}
	f := loopbackFacts{Current: current, Handmade: handmade}
	finish := func() LoopbackHost {
		h.Mapped, h.Status = resolveLoopback(f, selected)
		h.proven = h.Mapped && f.Public == loopbackPubHere
		if h.Mapped && !h.proven && h.Detail != "" {
			h.Detail = "kept: " + h.Detail
		}
		return h
	}
	if handmade {
		h.Detail = "/etc/hosts already has a hand-made line for this name"
		return finish()
	}
	ctx, cancel := context.WithTimeout(ctx, loopbackNameTimeout)
	defer cancel()
	tokenURL := "http://" + name + "/.well-known/acme-challenge/" + token
	siteURL := "https://" + name + "/"

	// 1. This server's nginx answers the name.
	lt := loopbackGet(ctx, "127.0.0.1", name, tokenURL, true, 5*time.Second)
	if why, bad := isCertError(lt.Err); bad {
		f.LocalBadTLS = true
		h.Detail = why
		return finish()
	}
	if lt.Err != nil {
		f.LocalFailed = true
		h.Detail = "this server's nginx did not answer: " + lt.Err.Error()
		return finish()
	}
	if lt.Status >= 500 || lt.Status == http.StatusTooManyRequests {
		f.LocalFailed = true // a rate limit or a hiccup, not "this name is not served"
		h.Detail = fmt.Sprintf("this server's nginx answered HTTP %d", lt.Status)
		return finish()
	}
	if lt.Status != http.StatusOK || strings.TrimSpace(lt.Body) != token {
		return finish()
	}
	f.LocalServed = true

	// 2. Public addresses.
	ips, err := publicA(ctx, name)
	if err != nil {
		f.DNSFailed = true
		h.Detail = "public DNS lookup failed: " + err.Error()
		return finish()
	}
	f.PublicIPs = len(ips)
	if len(ips) == 0 {
		return finish()
	}
	h.PublicIP = ips[0]
	for _, ip := range ips {
		if own[ip] {
			f.Direct = true
			return finish()
		}
	}

	// 3. Over https, with a certificate a strict client accepts.
	ls := loopbackGet(ctx, "127.0.0.1", name, siteURL, false, 8*time.Second)
	if why, bad := isCertError(ls.Err); bad {
		f.LocalBadTLS = true
		h.Detail = why
		return finish()
	}
	if ls.Err != nil {
		f.LocalFailed = true
		h.Detail = "this server's nginx did not answer over https: " + ls.Err.Error()
		return finish()
	}
	if !ls.NotAfter.IsZero() && time.Until(ls.NotAfter) < loopbackCertMinLeft {
		f.LocalBadTLS = true
		h.Detail = "certificate expires " + ls.NotAfter.UTC().Format("2006-01-02")
		return finish()
	}
	f.LocalTLS = true

	// 4. The test file comes back through every public address.
	if len(ips) > loopbackMaxPublicIPs {
		ips = ips[:loopbackMaxPublicIPs]
	}
	var each []string
	for _, ip := range ips {
		if !publicAddress(ip) {
			each = append(each, loopbackPubElsewhere)
			h.Detail = "public DNS points to a private address"
			break
		}
		pt := loopbackGet(ctx, ip, name, tokenURL, true, 10*time.Second)
		r := classifyPublicProbe(pt.Status, pt.Body, token, pt.OffHost, pt.Err)
		each = append(each, r)
		switch {
		case pt.Err != nil:
			h.Detail = "public check failed: " + pt.Err.Error()
		case r == loopbackPubUnknown:
			h.Detail = fmt.Sprintf("public check answered HTTP %d", pt.Status)
		case r == loopbackPubElsewhere:
			h.Detail = "the public address " + ip + " is served by another server"
		}
		if r == loopbackPubElsewhere {
			break
		}
	}
	f.Public = combinePublic(each)
	if f.Public != loopbackPubHere {
		return finish()
	}

	// 5. The site answers the same way over the public route and here.
	ps := loopbackGet(ctx, ips[0], name, siteURL, false, 10*time.Second)
	f.Public = compareSiteAnswers(ls.Status, nil, ps.Status, ps.Err)
	switch {
	case ps.Err != nil:
		h.Detail = "public check of the site failed: " + ps.Err.Error()
	case f.Public == loopbackPubElsewhere:
		h.Detail = fmt.Sprintf("the site answers differently on this server (here HTTP %d, public HTTP %d)", ls.Status, ps.Status)
	case f.Public == loopbackPubUnknown:
		h.Detail = fmt.Sprintf("could not compare the site (here HTTP %d, public HTTP %d)", ls.Status, ps.Status)
	}
	return finish()
}

// loopbackCandidates returns every name nginx serves on this server plus the
// given names.
func loopbackCandidates(extra ...[]string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(n string) {
		if loopbackCandidateName(n) && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	entries, _ := os.ReadDir(nginxEnabledDir)
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(nginxEnabledDir, e.Name()))
		if err != nil {
			continue
		}
		for _, n := range parseServerNames(string(b)) {
			add(n)
		}
	}
	for _, list := range extra {
		for _, n := range list {
			add(n)
		}
	}
	sort.Strings(out)
	return out
}

// Where deployed projects live. Variables for the tests.
var (
	loopbackHomeGlob     = "/home/*"
	loopbackProjectDirs  = []string{"projects", "apps"}
	loopbackURLHostRe    = regexp.MustCompile(`(?i)https?://([a-z0-9.-]+)`)
	loopbackSkipDirNames = map[string]bool{"node_modules": true, ".git": true, ".next": true, "dist": true, "build": true, "vendor": true, "logs": true, "uploads": true, "public": true}
)

// loopbackUsedBy finds, for each of names, the projects on this server whose
// .env files mention it in a URL. It is a hint for the owner ("an app here
// calls this name"), never a reason to change anything. Only regular files
// named .env* are read, links are not followed, and the walk is bounded.
func loopbackUsedBy(names []string) map[string][]string {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	found := map[string]map[string]bool{}
	budget := 40000 // directory entries
	var walk func(dir, label string, depth int)
	walk = func(dir, label string, depth int) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if budget--; budget < 0 {
				return
			}
			name := e.Name()
			if e.Type()&os.ModeSymlink != 0 {
				continue
			}
			if e.IsDir() {
				if depth < 3 && !loopbackSkipDirNames[name] {
					walk(filepath.Join(dir, name), label, depth+1)
				}
				continue
			}
			if !e.Type().IsRegular() || !strings.HasPrefix(name, ".env") {
				continue
			}
			b := readTenantFile(filepath.Join(dir, name), 512<<10)
			if b == nil {
				continue
			}
			for _, m := range loopbackURLHostRe.FindAllSubmatch(b, -1) {
				host := strings.ToLower(strings.TrimSuffix(string(m[1]), "."))
				if want[host] {
					if found[host] == nil {
						found[host] = map[string]bool{}
					}
					found[host][label] = true
				}
			}
		}
	}
	homes, _ := filepath.Glob(loopbackHomeGlob)
	for _, home := range homes {
		for _, sub := range loopbackProjectDirs {
			root := filepath.Join(home, sub)
			if fi, err := os.Lstat(root); err != nil || !fi.IsDir() { // a link is not followed
				continue
			}
			projects, err := os.ReadDir(root)
			if err != nil {
				continue
			}
			for _, pr := range projects {
				// "<name>.deleted-<time>" is what a deleted project leaves behind.
				if pr.IsDir() && pr.Type()&os.ModeSymlink == 0 && !strings.Contains(pr.Name(), ".deleted-") {
					walk(filepath.Join(root, pr.Name()), pr.Name(), 0)
				}
			}
		}
	}
	out := map[string][]string{}
	for host, set := range found {
		for label := range set {
			out[host] = append(out[host], label)
		}
		sort.Strings(out[host])
		if len(out[host]) > 6 {
			out[host] = out[host][:6]
		}
	}
	return out
}

// readTenantFile reads at most limit bytes of a file a tenant owns. The panel
// runs as root and the tenant can swap the file between the directory listing
// and the read, so: no link is followed, the open never blocks (a FIFO), and
// only a regular file is read, never past limit (/dev/zero). nil when the file
// is not a plain small file.
func readTenantFile(path string, limit int64) []byte {
	f, err := openNoFollow(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > limit {
		return nil
	}
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil
	}
	return b
}

// newLoopbackToken puts one random test file in the folder every vhost serves
// and returns its name and a function that removes it.
func newLoopbackToken() (token string, remove func(), err error) {
	rnd := make([]byte, 12)
	if _, err := rand.Read(rnd); err != nil {
		return "", nil, err
	}
	token = "bzpanel-loopback-" + hex.EncodeToString(rnd)
	dir := filepath.Join(agent.AcmeChallengeRoot, ".well-known", "acme-challenge")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", nil, fmt.Errorf("challenge folder: %w", err)
	}
	path := filepath.Join(dir, token)
	if err := os.WriteFile(path, []byte(token), 0o644); err != nil {
		return "", nil, fmt.Errorf("test file: %w", err)
	}
	return token, func() { _ = os.Remove(path) }, nil
}

// ─── for the rest of the panel ──────────────────────────────────────────────
//
// A name in the panel's block resolves to 127.0.0.1 for every program on this
// server, the panel included. Code that needs the public answer asks through
// these helpers.

// loopbackMappedName reports whether the panel's block in /etc/hosts answers
// name on this server.
func loopbackMappedName(name string) bool {
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	if !loopbackCandidateName(name) {
		return false
	}
	b, err := os.ReadFile(loopbackHostsFile)
	if err != nil {
		return false
	}
	for _, n := range loopbackBlockNames(string(b)) {
		if n == name {
			return true
		}
	}
	return false
}

func allLoopbackAddrs(addrs []string) bool {
	if len(addrs) == 0 {
		return false
	}
	for _, a := range addrs {
		ip := net.ParseIP(a)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	return true
}

// publicLookupHost is publicDNSResolver().LookupHost that also gives the public
// answer for a name the panel answers locally. (Go's resolver reads /etc/hosts
// before it asks any DNS server.)
func publicLookupHost(ctx context.Context, name string) ([]string, error) {
	addrs, err := publicDNSResolver().LookupHost(ctx, name)
	if err != nil || !allLoopbackAddrs(addrs) || !loopbackMappedName(name) {
		return addrs, err
	}
	ips, perr := publicA(ctx, strings.ToLower(strings.TrimSuffix(name, ".")))
	if perr != nil {
		return nil, perr
	}
	if len(ips) == 0 {
		return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
	}
	return ips, nil
}

// publicAddrsForMapped returns the public addresses of host when the only
// reason it resolved to loopback is the panel's own block, and nil otherwise.
// The outbound guard uses it so that a webhook to a site on this server still
// travels the public route it always did, instead of being refused as a
// loopback target or being let in to local ports.
func publicAddrsForMapped(ctx context.Context, host string, resolved []net.IPAddr) []net.IPAddr {
	if len(resolved) == 0 || net.ParseIP(host) != nil {
		return nil
	}
	for _, a := range resolved {
		if !a.IP.IsLoopback() {
			return nil
		}
	}
	if !loopbackMappedName(host) {
		return nil
	}
	ips, err := publicA(ctx, strings.ToLower(strings.TrimSuffix(host, ".")))
	if err != nil || len(ips) == 0 {
		return nil
	}
	out := make([]net.IPAddr, 0, len(ips))
	for _, s := range ips {
		if ip := net.ParseIP(s); ip != nil {
			out = append(out, net.IPAddr{IP: ip})
		}
	}
	return out
}

// ─── files ──────────────────────────────────────────────────────────────────

// writeFileSynced replaces path with data, keeping its mode: a sibling file is
// written, flushed to disk and renamed over it. Where the file is a mount
// point and cannot be renamed over, it is written in place.
func writeFileSynced(path string, data []byte, defaultMode os.FileMode) error {
	mode := defaultMode
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".bzpanel-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	_, werr := tmp.Write(data)
	if werr == nil {
		werr = tmp.Sync()
	}
	if cerr := tmp.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmpName)
		return werr
	}
	_ = os.Chmod(tmpName, mode)
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return os.WriteFile(path, data, mode)
	}
	return nil
}

// backupLoopbackHosts saves the hosts file as it was and keeps the newest
// loopbackBackupsKept copies.
func backupLoopbackHosts(old []byte) (string, error) {
	if err := os.MkdirAll(loopbackBackupDir, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(loopbackBackupDir, fmt.Sprintf("hosts-%s", time.Now().UTC().Format("20060102-150405.000000000")))
	if err := os.WriteFile(path, old, 0o600); err != nil {
		return "", err
	}
	if all, _ := filepath.Glob(filepath.Join(loopbackBackupDir, "hosts-*")); len(all) > loopbackBackupsKept {
		type aged struct {
			path string
			at   time.Time
		}
		var files []aged
		for _, p := range all {
			if fi, err := os.Lstat(p); err == nil && fi.Mode().IsRegular() {
				files = append(files, aged{p, fi.ModTime()})
			}
		}
		sort.Slice(files, func(i, j int) bool { return files[i].at.After(files[j].at) })
		for i := loopbackBackupsKept; i < len(files); i++ {
			if files[i].path != path {
				_ = os.Remove(files[i].path)
			}
		}
	}
	return path, nil
}

// applyLoopbackNames writes names into the hosts file and the cloud-init
// template. backup is the copy made of the old hosts file ("" when it did not
// have to change). err is about the hosts file; warn is about the template,
// which only matters at the next boot.
func applyLoopbackNames(names []string) (backup, warn string, err error) {
	old, err := os.ReadFile(loopbackHostsFile)
	if err != nil {
		return "", "", err
	}
	next, err := renderLoopbackHosts(string(old), names)
	if err != nil {
		return "", "", err
	}
	if next != string(old) {
		if backup, err = backupLoopbackHosts(old); err != nil {
			return "", "", fmt.Errorf("copy of the old hosts file: %w", err)
		}
		if err := writeFileSynced(loopbackHostsFile, []byte(next), 0o644); err != nil {
			return backup, "", err
		}
	}
	tpl, rerr := os.ReadFile(loopbackCloudTemplate)
	if rerr != nil {
		return backup, "", nil // no cloud-init template on this server
	}
	nextTpl, terr := renderLoopbackHosts(string(tpl), names)
	switch {
	case terr != nil:
		warn = "cloud-init hosts template not updated (a reboot may bring back old lines): " + terr.Error()
	case nextTpl != string(tpl):
		if werr := writeFileSynced(loopbackCloudTemplate, []byte(nextTpl), 0o644); werr != nil {
			warn = "cloud-init hosts template not updated (a reboot may bring back old lines): " + werr.Error()
		}
	}
	return backup, warn, nil
}

// ─── state ──────────────────────────────────────────────────────────────────

type loopbackStored struct {
	Enabled  *bool                `json:"enabled,omitempty"` // nil: never set, on by default
	Seeded   bool                 `json:"seeded,omitempty"`  // Selected was filled once from the lines /etc/hosts already had
	Selected []string             `json:"selected"`          // names the owner turned on
	Proven   map[string]time.Time `json:"proven,omitempty"`  // when each local name last passed every check
	Last     *LoopbackHostsReport `json:"last,omitempty"`
}

func (st *loopbackStored) on() bool { return st.Enabled == nil || *st.Enabled }

// selection returns the owner's choice as a set. The first time, the names the
// hosts file already has (an earlier hand-made list) become the choice, so an
// upgrade changes nothing.
func (st *loopbackStored) selection(blockNames []string) map[string]bool {
	if !st.Seeded {
		st.Seeded = true
		st.Selected = append([]string{}, blockNames...)
	}
	set := map[string]bool{}
	for _, n := range st.Selected {
		set[n] = true
	}
	return set
}

func (st *loopbackStored) setSelection(set map[string]bool) {
	st.Selected = []string{}
	for n, on := range set {
		if on {
			st.Selected = append(st.Selected, n)
		}
	}
	sort.Strings(st.Selected)
}

// readLoopbackStored reads the state file. A missing file is the default
// state. A file that is there but cannot be read as JSON is an error: the
// caller must not take it for "on".
func readLoopbackStored() (loopbackStored, error) {
	var st loopbackStored
	b, err := os.ReadFile(loopbackStateFile)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(b, &st); err != nil {
		return loopbackStored{}, fmt.Errorf("settings file %s is damaged: %w", loopbackStateFile, err)
	}
	return st, nil
}

func writeLoopbackStored(st loopbackStored) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(loopbackStateFile), 0o755); err != nil {
		return err
	}
	return writeFileSynced(loopbackStateFile, b, 0o600)
}

// LoopbackHostsEnabled reports whether the daily check may write. On unless it
// was turned off; off when the setting cannot be read.
func LoopbackHostsEnabled() bool {
	loopbackStateMu.Lock()
	defer loopbackStateMu.Unlock()
	st, err := readLoopbackStored()
	return err == nil && st.on()
}

// GetLoopbackHostsState returns the setting and the last run.
func GetLoopbackHostsState() LoopbackHostsState {
	loopbackStateMu.Lock()
	st, err := readLoopbackStored()
	loopbackStateMu.Unlock()
	out := LoopbackHostsState{Enabled: err == nil && st.on(), Running: loopbackRunning.Load(), Last: st.Last}
	if err != nil {
		out.Last = &LoopbackHostsReport{Mapped: []string{}, Added: []string{}, Removed: []string{}, Hosts: []LoopbackHost{},
			Errors: []string{err.Error() + ". Nothing is written until this is turned on again."}}
	}
	return out
}

// SetLoopbackHostsEnabled stores the setting. Turning it off takes the panel's
// lines out of the hosts file: at once, or as soon as a check that is running
// has finished (that check writes nothing once the setting is off). The
// owner's choice of names is kept for when it is turned on again.
func SetLoopbackHostsEnabled(enabled bool) error {
	loopbackStateMu.Lock()
	st, _ := readLoopbackStored() // a damaged file is replaced by a fresh one
	st.Enabled = &enabled
	if !enabled && st.Last != nil {
		markLoopbackReportOff(st.Last)
	}
	err := writeLoopbackStored(st)
	loopbackStateMu.Unlock()
	if err != nil || enabled {
		return err
	}
	removeLines := func(release func()) error {
		defer release()
		if LoopbackHostsEnabled() { // turned on again while waiting
			return nil
		}
		_, _, err := applyLoopbackNames(nil)
		return err
	}
	if release, ok := acquireLoopback(); ok {
		return removeLines(release)
	}
	go func() {
		for i := 0; i < 360; i++ { // a run takes minutes at most
			time.Sleep(5 * time.Second)
			if release, ok := acquireLoopback(); ok {
				if err := removeLines(release); err != nil {
					fmt.Fprintf(os.Stderr, "[loopback-hosts] remove lines: %v\n", err)
				}
				return
			}
		}
	}()
	return nil
}

// markLoopbackReportOff rewrites a report for the "turned off" state: nothing
// is local, names that were local are shown as available.
func markLoopbackReportOff(rep *LoopbackHostsReport) {
	rep.Mapped, rep.Added, rep.Removed, rep.Changed, rep.Applied = []string{}, []string{}, []string{}, false, false
	for i := range rep.Hosts {
		if rep.Hosts[i].Mapped {
			rep.Hosts[i].Mapped = false
			rep.Hosts[i].Status = LoopbackAvailable
		}
	}
}

// ─── run ────────────────────────────────────────────────────────────────────

// SyncLoopbackHosts checks every name nginx serves on this server. With apply
// it rewrites the panel's block in /etc/hosts to the chosen names that passed
// and stores the report for the panel; without, it only reports. When the
// feature is turned off nothing is written (Applied is false in the report).
// One run at a time.
func SyncLoopbackHosts(ctx context.Context, apply bool) (*LoopbackHostsReport, error) {
	release, ok := acquireLoopback()
	if !ok {
		return nil, ErrLoopbackBusy
	}
	loopbackRunning.Store(true)
	defer release()
	defer loopbackRunning.Store(false)
	return syncLoopbackHostsLocked(ctx, apply)
}

// syncLoopbackHostsLocked is SyncLoopbackHosts for a caller that holds the run
// lock.
func syncLoopbackHostsLocked(ctx context.Context, apply bool) (*LoopbackHostsReport, error) {
	ctx, cancel := context.WithTimeout(ctx, loopbackRunTimeout)
	defer cancel()
	start := time.Now()
	rep := &LoopbackHostsReport{RanAt: start.UTC(), Mapped: []string{}, Added: []string{}, Removed: []string{}, Hosts: []LoopbackHost{}}

	hostsBytes, err := os.ReadFile(loopbackHostsFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", loopbackHostsFile, err)
	}
	current, handmade := scanHostsNames(string(hostsBytes))
	isCurrent := map[string]bool{}
	for _, n := range current {
		isCurrent[n] = true
	}
	loopbackStateMu.Lock()
	st0, err := readLoopbackStored()
	loopbackStateMu.Unlock()
	if err != nil {
		return nil, err
	}
	selected := st0.selection(current)
	names := loopbackCandidates(current, st0.Selected)
	rep.Checked = len(names)

	// One test file for the whole run, in the folder every vhost serves.
	token, removeToken, err := newLoopbackToken()
	if err != nil {
		return nil, err
	}
	defer removeToken()

	own := ownAddresses()
	usedBy := loopbackUsedBy(names)
	results := make([]LoopbackHost, len(names))
	done := make([]bool, len(names))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < loopbackWorkers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				n := names[i]
				results[i] = checkLoopbackHost(ctx, n, token, own, selected[n], isCurrent[n] && selected[n], handmade[n])
				done[i] = true
			}
		}()
	}
	for i := range names {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if ctx.Err() != nil {
		rep.Errors = append(rep.Errors, "The check was stopped before it finished. Names it did not reach keep the state they had.")
	}
	for i, n := range names {
		if !done[i] { // not reached: nothing is known, so nothing changes
			keep := isCurrent[n] && selected[n]
			results[i] = LoopbackHost{Name: n, Selected: selected[n], Mapped: keep, Status: LoopbackUnknown, Detail: "not checked in this run"}
			if keep {
				results[i].Status, results[i].Detail = LoopbackMapped, "kept: not checked in this run"
			}
		}
		results[i].UsedBy = usedBy[n]
	}

	finish := func(st *loopbackStored) {
		if st.Proven == nil {
			st.Proven = map[string]time.Time{}
		}
		rep.Hosts, rep.Mapped = make([]LoopbackHost, len(results)), []string{}
		copy(rep.Hosts, results)
		for i := range rep.Hosts {
			applyProofAge(&rep.Hosts[i], st.Proven, start)
			if rep.Hosts[i].Mapped {
				rep.Mapped = append(rep.Mapped, rep.Hosts[i].Name)
			}
		}
		for n := range st.Proven { // names that are no longer chosen
			if !selected[n] {
				delete(st.Proven, n)
			}
		}
		sort.Strings(rep.Mapped)
		rep.Added, rep.Removed = diffNames(current, rep.Mapped)
		rep.Changed = len(rep.Added)+len(rep.Removed) > 0
	}

	if !apply {
		finish(&st0)
		rep.DurationMs = time.Since(start).Milliseconds()
		return rep, nil
	}

	// The setting is read and the file written under the state lock, so a
	// "turn off" that arrives now is either seen here or runs after this.
	loopbackStateMu.Lock()
	defer loopbackStateMu.Unlock()
	st, err := readLoopbackStored()
	if err != nil {
		return nil, err
	}
	st.selection(current)
	finish(&st)
	if st.on() {
		backup, warn, err := applyLoopbackNames(rep.Mapped)
		rep.Backup = backup
		rep.Applied = err == nil
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
		}
		if warn != "" {
			rep.Errors = append(rep.Errors, warn)
		}
	} else {
		// Turned off while this run was going: nothing is local, and lines that
		// are still in the file (a restart cut the removal short) go now.
		markLoopbackReportOff(rep)
		if _, _, err := applyLoopbackNames(nil); err != nil {
			rep.Errors = append(rep.Errors, err.Error())
		}
	}
	rep.DurationMs = time.Since(start).Milliseconds()
	st.Last = rep
	if werr := writeLoopbackStored(st); werr != nil {
		rep.Errors = append(rep.Errors, "state not saved: "+werr.Error())
	}
	return rep, nil
}

// SetLoopbackNames turns names on or off. Turning a name on checks it there and
// then: only a name that passes every check gets a line. The result has one row
// per name; when turning on, a row with Mapped false says why it was refused.
func SetLoopbackNames(ctx context.Context, names []string, local bool) ([]LoopbackHost, error) {
	clean := make([]string, 0, len(names))
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(n), "."))
		if !loopbackCandidateName(n) {
			return nil, fmt.Errorf("%w: %q", ErrLoopbackBadName, n)
		}
		if !seen[n] {
			seen[n] = true
			clean = append(clean, n)
		}
	}
	if len(clean) == 0 {
		return nil, fmt.Errorf("%w: no name given", ErrLoopbackBadName)
	}
	release, ok := acquireLoopback()
	if !ok {
		return nil, ErrLoopbackBusy
	}
	defer release()
	if local && !LoopbackHostsEnabled() {
		return nil, ErrLoopbackOff
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	hostsBytes, err := os.ReadFile(loopbackHostsFile)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", loopbackHostsFile, err)
	}
	current, handmade := scanHostsNames(string(hostsBytes))
	loopbackStateMu.Lock()
	st0, err := readLoopbackStored()
	loopbackStateMu.Unlock()
	if err != nil {
		return nil, err
	}
	chosen, inFile := st0.selection(current), namesSet(current)

	results := make([]LoopbackHost, 0, len(clean))
	if local {
		served := map[string]bool{}
		for _, n := range loopbackCandidates() {
			served[n] = true
		}
		token, removeToken, err := newLoopbackToken()
		if err != nil {
			return nil, err
		}
		own := ownAddresses()
		for _, n := range clean {
			if chosen[n] && inFile[n] { // already local: the daily run re-proves it
				results = append(results, LoopbackHost{Name: n, Status: LoopbackMapped, Mapped: true, Selected: true})
				continue
			}
			if !served[n] {
				results = append(results, LoopbackHost{Name: n, Status: LoopbackNotServed})
				continue
			}
			h := checkLoopbackHost(ctx, n, token, own, true, false, handmade[n])
			h.Selected = h.Mapped
			if h.Mapped {
				h.proven = true
			}
			results = append(results, h)
		}
		removeToken()
	} else {
		for _, n := range clean {
			results = append(results, LoopbackHost{Name: n, Status: LoopbackAvailable})
		}
	}

	loopbackStateMu.Lock()
	defer loopbackStateMu.Unlock()
	st, err := readLoopbackStored()
	if err != nil {
		return nil, err
	}
	sel := st.selection(current)
	next := map[string]bool{}
	for _, n := range current {
		if sel[n] {
			next[n] = true
		}
	}
	if st.Proven == nil {
		st.Proven = map[string]time.Time{}
	}
	now := time.Now()
	for _, h := range results {
		sel[h.Name], next[h.Name] = h.Mapped, h.Mapped
		switch {
		case h.proven:
			st.Proven[h.Name] = now
		case !h.Mapped:
			delete(st.Proven, h.Name)
		}
	}
	st.setSelection(sel)
	mapped := []string{}
	for n, on := range next {
		if on {
			mapped = append(mapped, n)
		}
	}
	sort.Strings(mapped)
	if st.on() {
		if _, _, err := applyLoopbackNames(mapped); err != nil {
			return nil, err
		}
	} else {
		mapped = []string{}
	}
	if st.Last == nil {
		st.Last = &LoopbackHostsReport{RanAt: now.UTC(), Applied: true, Added: []string{}, Removed: []string{}, Hosts: []LoopbackHost{}}
	}
	st.Last.Mapped = mapped
	for _, h := range results {
		placed := false
		for i := range st.Last.Hosts {
			if st.Last.Hosts[i].Name != h.Name {
				continue
			}
			old := st.Last.Hosts[i]
			h.UsedBy = old.UsedBy
			if !local { // turned off: what the last check found about it still holds
				h.PublicIP = old.PublicIP
				if old.Status != LoopbackMapped {
					h.Status, h.Detail = old.Status, old.Detail
				}
			} else if h.PublicIP == "" {
				h.PublicIP = old.PublicIP
			}
			st.Last.Hosts[i] = h
			placed = true
			break
		}
		if !placed {
			st.Last.Hosts = append(st.Last.Hosts, h)
		}
	}
	// A line that was in the file without ever having been chosen is gone now.
	for i := range st.Last.Hosts {
		if r := &st.Last.Hosts[i]; r.Mapped && !next[r.Name] {
			r.Mapped, r.Selected, r.Status, r.Detail = false, false, LoopbackUnknown, "was in /etc/hosts without having been turned on: removed"
		}
	}
	if err := writeLoopbackStored(st); err != nil {
		return results, err
	}
	return results, nil
}

// noteLoopbackFailure keeps the last good report and adds why the newest check
// did not finish, so the panel shows it.
func noteLoopbackFailure(err error) {
	loopbackStateMu.Lock()
	defer loopbackStateMu.Unlock()
	st, rerr := readLoopbackStored()
	if rerr != nil {
		return // the damaged-file message is what the page shows
	}
	if st.Last == nil {
		st.Last = &LoopbackHostsReport{RanAt: time.Now().UTC(), Mapped: []string{}, Added: []string{}, Removed: []string{}, Hosts: []LoopbackHost{}}
	}
	st.Last.Errors = []string{fmt.Sprintf("The check of %s did not finish: %v", time.Now().UTC().Format("2006-01-02 15:04 UTC"), err)}
	_ = writeLoopbackStored(st)
}

// RunLoopbackHostsDaily is the daily run: nothing when the feature is off, and
// a failure is stored for the panel to show. It returns nil, nil when there was
// nothing to do.
func RunLoopbackHostsDaily(ctx context.Context) (*LoopbackHostsReport, error) {
	loopbackStateMu.Lock()
	st, err := readLoopbackStored()
	loopbackStateMu.Unlock()
	if err != nil {
		return nil, nil // damaged settings: touch nothing, the page says so
	}
	if !st.on() {
		// Off has to mean no lines, also when the removal at "turn off" did
		// not happen (panel restarted while a check was running).
		if release, ok := acquireLoopback(); ok {
			_, _, err := applyLoopbackNames(nil)
			release()
			return nil, err
		}
		return nil, nil
	}
	rep, err := SyncLoopbackHosts(ctx, true)
	if errors.Is(err, ErrLoopbackBusy) {
		return nil, nil
	}
	if err != nil {
		noteLoopbackFailure(err)
	}
	return rep, err
}

func namesSet(names []string) map[string]bool {
	set := map[string]bool{}
	for _, n := range names {
		set[n] = true
	}
	return set
}

// StartLoopbackHostsSync starts a run in the background and reports whether it
// did (false: one is already running).
func StartLoopbackHostsSync() bool {
	release, ok := acquireLoopback()
	if !ok {
		return false
	}
	loopbackRunning.Store(true) // before returning: the page asks for the state right away
	go func() {
		defer release()
		defer loopbackRunning.Store(false)
		if _, err := syncLoopbackHostsLocked(context.Background(), true); err != nil {
			noteLoopbackFailure(err)
			fmt.Fprintf(os.Stderr, "[loopback-hosts] %v\n", err)
		}
	}()
	return true
}
