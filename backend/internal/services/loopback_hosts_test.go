package services

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

func TestLoopbackCandidateName(t *testing.T) {
	good := []string{"waapiapp.com", "api.waapiapp.com", "a-b.example.co.in", "x1.y2.z3.io", "xn--80ak6aa92e.com"}
	bad := []string{
		"", "localhost", "_", "*.example.com", ".example.com", "example.com.", "example", "EXAMPLE.com",
		"127.0.0.1", "10.0.0.5", "::1", "~^api\\.example\\.com$", "a b.com", "a.com\n127.0.0.1 evil.com",
		"a.com #x", "foo.local", "foo.localhost", "db.internal", "-a.com", "a-.com", "a..com", "1.2.3.4.5",
		"a.com;", "$host", "a_b.com", strings.Repeat("a", 64) + ".com", strings.Repeat("a.", 130) + "com",
	}
	for _, n := range good {
		if !loopbackCandidateName(n) {
			t.Errorf("%q should be accepted", n)
		}
	}
	for _, n := range bad {
		if loopbackCandidateName(n) {
			t.Errorf("%q should be refused", n)
		}
	}
}

func TestParseServerNames(t *testing.T) {
	conf := `
# server_name commented.example.com;
server {
    listen 80;
    server_name waapiapp.com www.waapiapp.com; # trailing api.hidden.com;
    location / { proxy_set_header X-Server_Name $server_name; proxy_pass http://127.0.0.1:5104; }
}
server {
    listen 443 ssl;
    server_name
        API.waapiapp.com
        *.wild.example.com _ 191.215.50.53 ~^(www\.)?re\.example\.com$ localhost;
    ssl_certificate /etc/letsencrypt/live/api.waapiapp.com/fullchain.pem;
}
server { server_name waapiapp.com; }
server{server_name tight.example.com;}
`
	got := parseServerNames(conf)
	want := []string{"api.waapiapp.com", "tight.example.com", "waapiapp.com", "www.waapiapp.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if n := parseServerNames("server { listen 80; }"); len(n) != 0 {
		t.Fatalf("expected none, got %v", n)
	}
}

const sampleHosts = `127.0.0.1 localhost
127.0.1.1 srv2272459.hstgr.cloud srv2272459

# The following lines are desirable for IPv6 capable hosts
::1 ip6-localhost ip6-loopback
`

func TestRenderLoopbackHosts(t *testing.T) {
	// Append when there is no block.
	out, err := renderLoopbackHosts(sampleHosts, []string{"b.example.com", "a.example.com", "b.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	wantTail := "\n" + loopbackBeginLine + "\n127.0.0.1 a.example.com\n127.0.0.1 b.example.com\n" + loopbackEnd + "\n"
	if !strings.HasPrefix(out, sampleHosts) || !strings.HasSuffix(out, wantTail) {
		t.Fatalf("unexpected result:\n%s", out)
	}
	if got := loopbackBlockNames(out); !reflect.DeepEqual(got, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("names read back: %v", got)
	}

	// Same names again: byte-identical.
	again, err := renderLoopbackHosts(out, []string{"a.example.com", "b.example.com"})
	if err != nil || again != out {
		t.Fatalf("not idempotent (err %v):\n%q\n%q", err, out, again)
	}

	// Replace in place, lines around the block stay where they are.
	mid := "10.0.0.1 before\n" + loopbackBegin + " (old text)\n127.0.0.1 old.example.com\n# note\n" + loopbackEnd + "\n10.0.0.2 after\n"
	rep, err := renderLoopbackHosts(mid, []string{"new.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if rep != "10.0.0.1 before\n"+loopbackBeginLine+"\n127.0.0.1 new.example.com\n"+loopbackEnd+"\n10.0.0.2 after\n" {
		t.Fatalf("in-place replace wrong:\n%s", rep)
	}

	// Empty list removes the block and nothing else.
	gone, err := renderLoopbackHosts(mid, nil)
	if err != nil || gone != "10.0.0.1 before\n10.0.0.2 after\n" {
		t.Fatalf("remove wrong (err %v):\n%q", err, gone)
	}
	// Add → remove → add does not grow the file.
	a1, _ := renderLoopbackHosts(sampleHosts, []string{"a.example.com"})
	r1, _ := renderLoopbackHosts(a1, nil)
	a2, _ := renderLoopbackHosts(r1, []string{"a.example.com"})
	if a1 != a2 {
		t.Fatalf("file grows over add/remove cycles:\n%q\n%q", a1, a2)
	}
	// Nothing to do on a file without a block.
	same, err := renderLoopbackHosts(sampleHosts, nil)
	if err != nil || same != sampleHosts {
		t.Fatalf("file without block changed: %q", same)
	}
	// No trailing newline in the original.
	nt, err := renderLoopbackHosts("127.0.0.1 localhost", []string{"a.example.com"})
	if err != nil || nt != "127.0.0.1 localhost\n\n"+loopbackBeginLine+"\n127.0.0.1 a.example.com\n"+loopbackEnd+"\n" {
		t.Fatalf("no-newline case wrong: %q", nt)
	}
	// Empty file.
	ef, err := renderLoopbackHosts("", []string{"a.example.com"})
	if err != nil || ef != loopbackBeginLine+"\n127.0.0.1 a.example.com\n"+loopbackEnd+"\n" {
		t.Fatalf("empty-file case wrong: %q", ef)
	}

	// A block that is never closed: refuse, do not eat the rest of the file.
	if _, err := renderLoopbackHosts("1.1.1.1 a\n"+loopbackBegin+"\n127.0.0.1 x.example.com\n2.2.2.2 important\n", []string{"a.example.com"}); err == nil {
		t.Fatal("unclosed block must be refused")
	}
	// Anything that is not a host name is refused, never written.
	for _, bad := range []string{"a.com\n0.0.0.0 evil.com", "a.com evil.com", "*.a.com", "127.0.0.1"} {
		if _, err := renderLoopbackHosts(sampleHosts, []string{bad}); err == nil {
			t.Fatalf("%q must be refused", bad)
		}
	}
}

func TestLoopbackBlockNames(t *testing.T) {
	content := "127.0.0.1 localhost outside.example.com\n" +
		loopbackBegin + " (x)\n" +
		"127.0.0.1 api.bizenly.com\n" +
		"127.0.0.1   API.insurancebuykaro.com  second.example.com # note.example.com\n" +
		"# 127.0.0.1 commented.example.com\n" +
		"10.0.0.9 other-ip.example.com\n" +
		"::1 v6.example.com\n" +
		loopbackEnd + "\n" +
		"127.0.0.1 after.example.com\n"
	got := loopbackBlockNames(content)
	want := []string{"api.bizenly.com", "api.insurancebuykaro.com", "second.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if n := loopbackBlockNames(sampleHosts); len(n) != 0 {
		t.Fatalf("expected none, got %v", n)
	}
}

func TestClassifyPublicProbe(t *testing.T) {
	const tok = "bzpanel-loopback-abc"
	cases := []struct {
		name    string
		status  int
		body    string
		offHost bool
		err     error
		want    string
	}{
		{"token", 200, tok, false, nil, loopbackPubHere},
		{"token with newline", 200, tok + "\n", false, nil, loopbackPubHere},
		{"other site's page", 200, "<html>welcome</html>", false, nil, loopbackPubElsewhere},
		{"token inside a page is not proof", 200, "<p>" + tok + "</p>", false, nil, loopbackPubElsewhere},
		{"not found", 404, "nope", false, nil, loopbackPubElsewhere},
		{"redirect to another host", 301, "", true, nil, loopbackPubElsewhere},
		{"redirect that was not followed (other host or port)", 302, "", true, nil, loopbackPubElsewhere},
		{"too many redirects on the same host comes back as an error", 0, "", false, errors.New("too many redirects"), loopbackPubUnknown},
		{"timeout", 0, "", false, errors.New("timeout"), loopbackPubUnknown},
		{"timeout after off-host flag", 0, "", true, errors.New("timeout"), loopbackPubUnknown},
		{"cloudflare challenge", 403, "Just a moment...", false, nil, loopbackPubUnknown},
		{"rate limited", 429, "", false, nil, loopbackPubUnknown},
		{"origin down", 522, "", false, nil, loopbackPubUnknown},
		{"bad gateway", 502, "", false, nil, loopbackPubUnknown},
		{"auth wall", 401, "", false, nil, loopbackPubUnknown},
	}
	for _, c := range cases {
		if got := classifyPublicProbe(c.status, c.body, tok, c.offHost, c.err); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

func TestDecideLoopback(t *testing.T) {
	ok := loopbackFacts{LocalServed: true, LocalTLS: true, PublicIPs: 1}
	with := func(f loopbackFacts, mut func(*loopbackFacts)) loopbackFacts { mut(&f); return f }
	cases := []struct {
		name   string
		f      loopbackFacts
		mapped bool
		status string
	}{
		{"proven", with(ok, func(f *loopbackFacts) { f.Public = loopbackPubHere }), true, LoopbackMapped},
		{"served elsewhere", with(ok, func(f *loopbackFacts) { f.Public = loopbackPubElsewhere }), false, LoopbackElsewhere},
		{"served elsewhere, was local: removed", with(ok, func(f *loopbackFacts) { f.Public = loopbackPubElsewhere; f.Current = true }), false, LoopbackElsewhere},
		{"unknown, new: not added", with(ok, func(f *loopbackFacts) { f.Public = loopbackPubUnknown }), false, LoopbackUnknown},
		{"unknown, was local: kept", with(ok, func(f *loopbackFacts) { f.Public = loopbackPubUnknown; f.Current = true }), true, LoopbackMapped},
		{"dns lookup failed, new", with(ok, func(f *loopbackFacts) { f.DNSFailed = true; f.PublicIPs = 0 }), false, LoopbackUnknown},
		{"dns lookup failed, was local: kept", with(ok, func(f *loopbackFacts) { f.DNSFailed = true; f.PublicIPs = 0; f.Current = true }), true, LoopbackMapped},
		{"no public address", with(ok, func(f *loopbackFacts) { f.PublicIPs = 0; f.Current = true }), false, LoopbackNoDNS},
		{"already direct", with(ok, func(f *loopbackFacts) { f.Direct = true; f.Current = true; f.Public = loopbackPubHere }), false, LoopbackDirect},
		{"direct is reported before the https check ran", loopbackFacts{LocalServed: true, PublicIPs: 1, Direct: true}, false, LoopbackDirect},
		{"no vhost here, even if public says here", loopbackFacts{PublicIPs: 1, Public: loopbackPubHere, Current: true}, false, LoopbackNotServed},
		{"no local https, even if public says here", loopbackFacts{LocalServed: true, PublicIPs: 1, Public: loopbackPubHere, Current: true}, false, LoopbackNoCert},
		{"local certificate refused, was local: removed", loopbackFacts{LocalBadTLS: true, LocalServed: true, Current: true, PublicIPs: 1, Public: loopbackPubHere}, false, LoopbackNoCert},
		{"nginx unreachable, was local: kept", loopbackFacts{LocalFailed: true, Current: true}, true, LoopbackMapped},
		{"nginx unreachable, new: not added", loopbackFacts{LocalFailed: true}, false, LoopbackUnknown},
		{"https unreachable after 80 answered, was local: kept", loopbackFacts{LocalFailed: true, LocalServed: true, PublicIPs: 1, Current: true}, true, LoopbackMapped},
		{"hand-made line wins over everything", with(ok, func(f *loopbackFacts) { f.Handmade = true; f.Public = loopbackPubHere; f.Current = true }), false, LoopbackUnknown},
	}
	for _, c := range cases {
		m, s := decideLoopback(c.f)
		if m != c.mapped || s != c.status {
			t.Errorf("%s: got (%v, %s), want (%v, %s)", c.name, m, s, c.mapped, c.status)
		}
	}
}

// The owner's choice: a name that passes but was not turned on is "available",
// and it never benefits from the keep rule.
func TestResolveLoopback(t *testing.T) {
	proven := loopbackFacts{LocalServed: true, LocalTLS: true, PublicIPs: 1, Public: loopbackPubHere}
	if m, s := resolveLoopback(proven, true); !m || s != LoopbackMapped {
		t.Fatalf("chosen + proven: %v %s", m, s)
	}
	if m, s := resolveLoopback(proven, false); m || s != LoopbackAvailable {
		t.Fatalf("proven, not chosen: %v %s", m, s)
	}
	unknown := proven
	unknown.Public, unknown.Current = loopbackPubUnknown, true
	if m, s := resolveLoopback(unknown, true); !m || s != LoopbackMapped {
		t.Fatalf("chosen, inconclusive, was local: %v %s", m, s)
	}
	// In the hosts file but not chosen (line added behind the panel's back).
	if m, s := resolveLoopback(unknown, false); m || s != LoopbackUnknown {
		t.Fatalf("not chosen must not be kept: %v %s", m, s)
	}
	elsewhere := proven
	elsewhere.Public = loopbackPubElsewhere
	if m, s := resolveLoopback(elsewhere, false); m || s != LoopbackElsewhere {
		t.Fatalf("elsewhere: %v %s", m, s)
	}
}

func TestCombinePublic(t *testing.T) {
	h, e, u := loopbackPubHere, loopbackPubElsewhere, loopbackPubUnknown
	cases := []struct {
		in   []string
		want string
	}{
		{nil, u}, {[]string{h}, h}, {[]string{h, h}, h}, {[]string{h, e}, e}, {[]string{e, h}, e},
		{[]string{h, u}, u}, {[]string{u, e}, e}, {[]string{u}, u},
	}
	for _, c := range cases {
		if got := combinePublic(c.in); got != c.want {
			t.Errorf("%v: got %s, want %s", c.in, got, c.want)
		}
	}
}

func TestCompareSiteAnswers(t *testing.T) {
	boom := errors.New("timeout")
	cases := []struct {
		name          string
		local, public int
		lerr, perr    error
		want          string
	}{
		{"same page", 200, 200, nil, nil, loopbackPubHere},
		{"same redirect", 302, 302, nil, nil, loopbackPubHere},
		{"same not found (an API root)", 404, 404, nil, nil, loopbackPubHere},
		{"same auth wall", 401, 401, nil, nil, loopbackPubHere},
		{"edge redirects, origin serves", 200, 301, nil, nil, loopbackPubElsewhere},
		{"origin only lets Cloudflare in", 403, 200, nil, nil, loopbackPubElsewhere},
		{"origin wants a client certificate", 400, 200, nil, nil, loopbackPubElsewhere},
		{"origin has no such site", 404, 200, nil, nil, loopbackPubElsewhere},
		{"edge challenge", 200, 403, nil, nil, loopbackPubUnknown},
		{"edge rate limit", 200, 429, nil, nil, loopbackPubUnknown},
		{"app down right now, both", 502, 502, nil, nil, loopbackPubUnknown},
		{"app down publicly", 200, 522, nil, nil, loopbackPubUnknown},
		{"app down locally", 502, 200, nil, nil, loopbackPubUnknown},
		{"public timeout", 200, 0, nil, boom, loopbackPubUnknown},
		{"local timeout", 0, 200, boom, nil, loopbackPubUnknown},
	}
	for _, c := range cases {
		if got := compareSiteAnswers(c.local, c.lerr, c.public, c.perr); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// A name is kept on "could not check" for a week at most.
func TestApplyProofAge(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	proven := map[string]time.Time{
		"fresh.example.com": now.Add(-2 * 24 * time.Hour),
		"stale.example.com": now.Add(-8 * 24 * time.Hour),
		"gone.example.com":  now.Add(-1 * time.Hour),
	}
	// Proven in this run: the clock starts again.
	h := LoopbackHost{Name: "stale.example.com", Mapped: true, Status: LoopbackMapped, proven: true}
	applyProofAge(&h, proven, now)
	if !h.Mapped || !proven["stale.example.com"].Equal(now) {
		t.Fatalf("proven now: %+v %v", h, proven["stale.example.com"])
	}
	// Kept, last proof two days old: stays, clock untouched.
	h = LoopbackHost{Name: "fresh.example.com", Mapped: true, Status: LoopbackMapped, Detail: "kept: public check answered HTTP 403"}
	applyProofAge(&h, proven, now)
	if !h.Mapped || !proven["fresh.example.com"].Equal(now.Add(-2*24*time.Hour)) {
		t.Fatalf("kept within the limit: %+v", h)
	}
	// Kept, last proof eight days old: removed, with the reason.
	proven["stale.example.com"] = now.Add(-8 * 24 * time.Hour)
	h = LoopbackHost{Name: "stale.example.com", Mapped: true, Status: LoopbackMapped, Detail: "kept: public check answered HTTP 403"}
	applyProofAge(&h, proven, now)
	if h.Mapped || h.Status != LoopbackUnknown || !strings.Contains(h.Detail, "not proven since 2026-12-08") || !strings.Contains(h.Detail, "HTTP 403") || strings.Contains(h.Detail, "kept:") {
		t.Fatalf("kept past the limit: %+v", h)
	}
	if _, still := proven["stale.example.com"]; still {
		t.Fatal("removed name still has a proof time")
	}
	// Kept, never seen before (list made by hand before the upgrade): the clock starts.
	h = LoopbackHost{Name: "seeded.example.com", Mapped: true, Status: LoopbackMapped}
	applyProofAge(&h, proven, now)
	if !h.Mapped || !proven["seeded.example.com"].Equal(now) {
		t.Fatalf("first sight: %+v", h)
	}
	// Not local any more: forgotten.
	h = LoopbackHost{Name: "gone.example.com", Status: LoopbackElsewhere}
	applyProofAge(&h, proven, now)
	if _, still := proven["gone.example.com"]; still {
		t.Fatal("name that is not local keeps a proof time")
	}
}

func TestDiffNames(t *testing.T) {
	a, r := diffNames([]string{"a", "b", "c"}, []string{"b", "d"})
	if !reflect.DeepEqual(a, []string{"d"}) || !reflect.DeepEqual(r, []string{"a", "c"}) {
		t.Fatalf("added %v removed %v", a, r)
	}
	a, r = diffNames([]string{"a"}, []string{"a"})
	if len(a)+len(r) != 0 || a == nil || r == nil {
		t.Fatalf("expected no difference and empty (not nil) lists, got %#v %#v", a, r)
	}
}

func TestPublicAddress(t *testing.T) {
	for _, ip := range []string{"191.215.50.53", "104.21.5.7", "8.8.8.8", "2606:4700::1111"} {
		if !publicAddress(ip) {
			t.Errorf("%s is public", ip)
		}
	}
	for _, ip := range []string{"127.0.0.1", "10.1.2.3", "172.16.0.9", "192.168.1.1", "169.254.169.254", "0.0.0.0",
		"100.64.0.1", "198.18.0.1", "224.0.0.1", "255.255.255.255", "::1", "fe80::1", "fc00::1", "::", "not-an-ip", ""} {
		if publicAddress(ip) {
			t.Errorf("%s is not public", ip)
		}
	}
}

// The client must connect to the given address whatever the name says, and must
// not follow a redirect to another host or another port.
func TestPinnedClient(t *testing.T) {
	var mu sync.Mutex
	var hits []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Host+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/token":
			_, _ = w.Write([]byte("tok"))
		case "/away":
			http.Redirect(w, r, "http://other.example.org/token", http.StatusFound)
		case "/port":
			http.Redirect(w, r, "http://pinned.example.org:8080/token", http.StatusFound)
		case "/same":
			http.Redirect(w, r, "/token", http.StatusFound)
		}
	}))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	base := "http://pinned.example.org:" + port

	// The redirect rule allows only ports 80 and 443, so a redirect that stays
	// on this test server's port counts as leaving: checked with "/same".
	get := func(path string, follow bool) loopbackAnswer {
		a := loopbackGet(context.Background(), "127.0.0.1", "pinned.example.org", base+path, follow, 5*time.Second)
		if a.Err != nil {
			t.Fatalf("%s: %v", path, a.Err)
		}
		return a
	}
	if a := get("/token", true); a.Status != 200 || a.Body != "tok" || a.OffHost {
		t.Fatalf("pinned fetch: %+v", a)
	}
	if a := get("/away", true); a.Status != http.StatusFound || !a.OffHost {
		t.Fatalf("redirect to another host must stop and be flagged: %+v", a)
	}
	if a := get("/port", true); a.Status != http.StatusFound || !a.OffHost {
		t.Fatalf("redirect to another port must stop and be flagged: %+v", a)
	}
	if a := get("/same", true); a.Status != http.StatusFound || !a.OffHost {
		t.Fatalf("redirect to a non-standard port must stop and be flagged: %+v", a)
	}
	// Without follow the first answer is the result and nothing is flagged.
	if a := get("/away", false); a.Status != http.StatusFound || a.OffHost {
		t.Fatalf("no-follow: %+v", a)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, h := range hits {
		if !strings.HasPrefix(h, "pinned.example.org:"+port) {
			t.Fatalf("request reached the server with host %q", h)
		}
	}
	if len(hits) != 5 {
		t.Fatalf("expected exactly 5 requests (no redirect followed), got %v", hits)
	}
}

// queryA against a small DNS server: A records, a CNAME chain, a name without
// an address, a server failure and an answer for the wrong question id.
func TestQueryA(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no UDP listener:", err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || len(q.Questions) != 1 {
				continue
			}
			name := q.Questions[0].Name
			r := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, RecursionAvailable: true}, Questions: q.Questions}
			hdr := dnsmessage.ResourceHeader{Name: name, Class: dnsmessage.ClassINET, TTL: 60}
			switch name.String() {
			case "two.example.com.":
				hdr.Type = dnsmessage.TypeA
				r.Answers = []dnsmessage.Resource{
					{Header: hdr, Body: &dnsmessage.AResource{A: [4]byte{104, 21, 5, 7}}},
					{Header: hdr, Body: &dnsmessage.AResource{A: [4]byte{172, 67, 1, 2}}},
				}
			case "alias.example.com.":
				ch := hdr
				ch.Type = dnsmessage.TypeCNAME
				ah := hdr
				ah.Type = dnsmessage.TypeA
				ah.Name = dnsmessage.MustNewName("target.example.net.")
				r.Answers = []dnsmessage.Resource{
					{Header: ch, Body: &dnsmessage.CNAMEResource{CNAME: dnsmessage.MustNewName("target.example.net.")}},
					{Header: ah, Body: &dnsmessage.AResource{A: [4]byte{191, 215, 50, 53}}},
				}
			case "none.example.com.":
				r.RCode = dnsmessage.RCodeNameError
			case "broken.example.com.":
				r.RCode = dnsmessage.RCodeServerFailure
			case "spoof.example.com.":
				r.ID = q.ID + 1
			}
			b, err := r.Pack()
			if err == nil {
				_, _ = pc.WriteTo(b, addr)
			}
		}
	}()
	srv := pc.LocalAddr().String()
	ctx := context.Background()

	if ips, err := queryA(ctx, srv, "two.example.com"); err != nil || !reflect.DeepEqual(ips, []string{"104.21.5.7", "172.67.1.2"}) {
		t.Fatalf("two: %v %v", ips, err)
	}
	if ips, err := queryA(ctx, srv, "alias.example.com"); err != nil || !reflect.DeepEqual(ips, []string{"191.215.50.53"}) {
		t.Fatalf("alias: %v %v", ips, err)
	}
	if ips, err := queryA(ctx, srv, "none.example.com"); err != nil || len(ips) != 0 {
		t.Fatalf("no address must be an empty answer without error: %v %v", ips, err)
	}
	if _, err := queryA(ctx, srv, "broken.example.com"); err == nil {
		t.Fatal("server failure must be an error, not 'no address'")
	}
	if _, err := queryA(ctx, srv, "spoof.example.com"); err == nil {
		t.Fatal("an answer with another id must be refused")
	}

	// publicA falls back to the second resolver when the first one fails.
	dead, _ := net.ListenPacket("udp", "127.0.0.1:0")
	deadAddr := dead.LocalAddr().String()
	dead.Close()
	old := loopbackPublicResolvers
	loopbackPublicResolvers = []string{deadAddr, srv}
	defer func() { loopbackPublicResolvers = old }()
	if ips, err := publicA(ctx, "two.example.com"); err != nil || len(ips) != 2 {
		t.Fatalf("fallback: %v %v", ips, err)
	}
}

// useLoopbackTempFiles points every path at a temporary folder.
func useLoopbackTempFiles(t *testing.T) (dir string) {
	t.Helper()
	dir = t.TempDir()
	oh, oc, os_, ob, ol := loopbackHostsFile, loopbackCloudTemplate, loopbackStateFile, loopbackBackupDir, loopbackLockFile
	loopbackLockFile = filepath.Join(dir, "lock")
	loopbackHostsFile = filepath.Join(dir, "hosts")
	loopbackCloudTemplate = filepath.Join(dir, "hosts.debian.tmpl")
	loopbackStateFile = filepath.Join(dir, "state", "loopback-hosts.json")
	loopbackBackupDir = filepath.Join(dir, "backups")
	t.Cleanup(func() {
		loopbackHostsFile, loopbackCloudTemplate, loopbackStateFile, loopbackBackupDir, loopbackLockFile = oh, oc, os_, ob, ol
	})
	return dir
}

func TestApplyLoopbackNames(t *testing.T) {
	dir := useLoopbackTempFiles(t)
	if err := os.WriteFile(loopbackHostsFile, []byte(sampleHosts), 0o644); err != nil {
		t.Fatal(err)
	}
	tpl := "## template:jinja\n127.0.1.1 {{fqdn}} {{hostname}}\n127.0.0.1 localhost\n"
	if err := os.WriteFile(loopbackCloudTemplate, []byte(tpl), 0o644); err != nil {
		t.Fatal(err)
	}

	backup, warn, err := applyLoopbackNames([]string{"api.waapiapp.com", "waapiapp.com"})
	if err != nil || warn != "" {
		t.Fatal(err, warn)
	}
	if backup == "" {
		t.Fatal("a changed hosts file must leave a copy of the old one")
	}
	if b, _ := os.ReadFile(backup); string(b) != sampleHosts {
		t.Fatalf("backup is not the old file: %q", b)
	}
	hosts, _ := os.ReadFile(loopbackHostsFile)
	if !strings.HasPrefix(string(hosts), sampleHosts) || !reflect.DeepEqual(loopbackBlockNames(string(hosts)), []string{"api.waapiapp.com", "waapiapp.com"}) {
		t.Fatalf("hosts file wrong:\n%s", hosts)
	}
	tplNow, _ := os.ReadFile(loopbackCloudTemplate)
	if !strings.HasPrefix(string(tplNow), tpl) || !reflect.DeepEqual(loopbackBlockNames(string(tplNow)), []string{"api.waapiapp.com", "waapiapp.com"}) {
		t.Fatalf("cloud-init template wrong:\n%s", tplNow)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, ".*bzpanel-*")); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}

	// Same names again: no write, no backup.
	if backup, warn, err := applyLoopbackNames([]string{"waapiapp.com", "api.waapiapp.com"}); err != nil || backup != "" || warn != "" {
		t.Fatalf("unchanged list must not write: %q %q %v", backup, warn, err)
	}
	// Remove everything: both files are back to what they were.
	b2, _, err := applyLoopbackNames(nil)
	if err != nil {
		t.Fatal(err)
	}
	if b2 == "" || b2 == backup {
		t.Fatalf("second change needs its own copy: %q vs %q", b2, backup)
	}
	hosts, _ = os.ReadFile(loopbackHostsFile)
	tplNow, _ = os.ReadFile(loopbackCloudTemplate)
	if strings.Contains(string(hosts), "bzpanel-loopback") || strings.Contains(string(tplNow), "bzpanel-loopback") {
		t.Fatalf("block not removed:\n%s\n%s", hosts, tplNow)
	}
	if strings.TrimRight(string(hosts), "\n") != strings.TrimRight(sampleHosts, "\n") {
		t.Fatalf("other lines changed:\n%q", hosts)
	}

	// A hosts file with an unclosed block is left alone.
	broken := sampleHosts + loopbackBegin + "\n127.0.0.1 x.example.com\n8.8.8.8 keep-me\n"
	_ = os.WriteFile(loopbackHostsFile, []byte(broken), 0o644)
	if _, _, err := applyLoopbackNames([]string{"a.example.com"}); err == nil {
		t.Fatal("unclosed block must be an error")
	}
	if b, _ := os.ReadFile(loopbackHostsFile); string(b) != broken {
		t.Fatal("hosts file with an unclosed block was changed")
	}
	// A broken template: the hosts file is still written, and the caller is told.
	_ = os.WriteFile(loopbackHostsFile, []byte(sampleHosts), 0o644)
	_ = os.WriteFile(loopbackCloudTemplate, []byte(tpl+loopbackBegin+"\n127.0.0.1 old.example.com\n"), 0o644)
	_, warn, err = applyLoopbackNames([]string{"a.example.com"})
	if err != nil || !strings.Contains(warn, "cloud-init") {
		t.Fatalf("broken template must be a warning, not an error or silence: %q %v", warn, err)
	}
	if b, _ := os.ReadFile(loopbackHostsFile); !reflect.DeepEqual(loopbackBlockNames(string(b)), []string{"a.example.com"}) {
		t.Fatalf("hosts file not written when only the template is broken:\n%s", b)
	}
	// No cloud-init template: not an error, and none is created.
	_ = os.WriteFile(loopbackHostsFile, []byte(sampleHosts), 0o644)
	_ = os.Remove(loopbackCloudTemplate)
	if _, warn, err := applyLoopbackNames([]string{"a.example.com"}); err != nil || warn != "" {
		t.Fatal(err, warn)
	}
	if _, err := os.Stat(loopbackCloudTemplate); err == nil {
		t.Fatal("cloud-init template must not be created")
	}
	// Old copies are thinned out.
	for i := 0; i < loopbackBackupsKept+8; i++ {
		if _, err := backupLoopbackHosts([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if all, _ := filepath.Glob(filepath.Join(loopbackBackupDir, "hosts-*")); len(all) > loopbackBackupsKept+1 {
		t.Fatalf("%d copies kept, want at most %d", len(all), loopbackBackupsKept+1)
	}
}

func TestScanHostsNames(t *testing.T) {
	content := "127.0.0.1 localhost Hand.example.com\r\n" +
		"10.0.0.7 db.example.com # mine.example.com\n" +
		loopbackBegin + " (x)\r\n" +
		"127.0.0.1 one.example.com\r\n" +
		loopbackBegin + " nested\n" + // a second BEGIN inside changes nothing
		"127.0.0.1 two.example.com\n" +
		loopbackEnd + "\n" +
		"127.0.0.1 between.example.com\n" +
		loopbackBegin + "\n" + // a second block
		"127.0.0.1 three.example.com\n" +
		loopbackEnd + "\n"
	block, outside := scanHostsNames(content)
	if !reflect.DeepEqual(block, []string{"one.example.com", "three.example.com", "two.example.com"}) {
		t.Fatalf("block: %v", block)
	}
	for _, n := range []string{"localhost", "hand.example.com", "db.example.com", "between.example.com"} {
		if !outside[n] {
			t.Errorf("%s is outside the block", n)
		}
	}
	for _, n := range []string{"mine.example.com", "one.example.com", "two.example.com", "three.example.com"} {
		if outside[n] {
			t.Errorf("%s is not a hand-made entry", n)
		}
	}
	// Writing collapses both blocks into the first, keeps the line between them.
	out, err := renderLoopbackHosts(content, []string{"one.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(out, loopbackBegin) != 1 || strings.Count(out, loopbackEnd) != 1 || !strings.Contains(out, "127.0.0.1 between.example.com") ||
		!strings.Contains(out, "10.0.0.7 db.example.com # mine.example.com") || strings.Contains(out, "three.example.com") {
		t.Fatalf("two blocks not collapsed cleanly:\n%s", out)
	}
}

// The projects whose settings mention a name: only .env* files, no links, not
// inside node_modules.
func TestLoopbackUsedBy(t *testing.T) {
	root := t.TempDir()
	og := loopbackHomeGlob
	loopbackHomeGlob = filepath.Join(root, "*")
	defer func() { loopbackHomeGlob = og }()
	write := func(rel, content string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("waapiapp/projects/waapi-app/frontend_vendor/.env", "PROD_BACKEND_URL=https://API.waapiapp.com\nNEXT_PUBLIC_SITE=https://waapiapp.com/\n")
	write("waapiapp/projects/waapi-app/frontend_vendor/.env.local", "BACKEND_URL=http://127.0.0.1:5103\n")
	write("waapiapp/projects/waapi-app/frontend_vendor/config.js", "x = 'https://hidden.example.com'")
	write("waapiapp/projects/waapi-app/node_modules/pkg/.env", "U=https://skipped.example.com")
	write("bizenly/projects/erp/api/.env", "API=https://api.bizenly.com/v1\nWA=https://api.waapiapp.com:443/x\n")
	write("bizenly/apps/crm/.env.production", "API=https://api.bizenly.com\n")
	write("bizenly/public_html/.env", "API=https://webroot.example.com\n")
	write("bizenly/projects/erp.deleted-1797070644/api/.env", "API=https://api.bizenly.com\nX=https://unused.example.com\n")
	write("bizenly/projects/erp/a/b/c/d/.env", "API=https://deep.example.com\n")

	got := loopbackUsedBy([]string{"api.waapiapp.com", "waapiapp.com", "api.bizenly.com", "hidden.example.com", "skipped.example.com", "webroot.example.com", "deep.example.com", "unused.example.com"})
	want := map[string][]string{
		"api.waapiapp.com": {"erp", "waapi-app"},
		"waapiapp.com":     {"waapi-app"},
		"api.bizenly.com":  {"crm", "erp"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// A name in the panel's block resolves to 127.0.0.1; the outbound guard and the
// certificate checks must still get its public address.
func TestPublicAnswerForMappedNames(t *testing.T) {
	useLoopbackTempFiles(t)
	hosts := sampleHosts + loopbackBeginLine + "\n127.0.0.1 two.example.com\n" + loopbackEnd + "\n127.0.0.1 handmade.example.com\n"
	if err := os.WriteFile(loopbackHostsFile, []byte(hosts), 0o644); err != nil {
		t.Fatal(err)
	}
	if !loopbackMappedName("two.example.com") || !loopbackMappedName("TWO.example.com.") {
		t.Fatal("name in the block not recognised")
	}
	for _, n := range []string{"handmade.example.com", "localhost", "other.example.com", "127.0.0.1", ""} {
		if loopbackMappedName(n) {
			t.Fatalf("%q is not in the panel's block", n)
		}
	}

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no UDP listener:", err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) != nil || len(q.Questions) != 1 {
				continue
			}
			r := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true}, Questions: q.Questions}
			if q.Questions[0].Name.String() == "two.example.com." {
				r.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
					Body:   &dnsmessage.AResource{A: [4]byte{104, 21, 5, 7}},
				}}
			}
			if b, err := r.Pack(); err == nil {
				_, _ = pc.WriteTo(b, addr)
			}
		}
	}()
	old := loopbackPublicResolvers
	loopbackPublicResolvers = []string{pc.LocalAddr().String()}
	defer func() { loopbackPublicResolvers = old }()
	ctx := context.Background()
	lo := []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}

	got := publicAddrsForMapped(ctx, "two.example.com", lo)
	if len(got) != 1 || got[0].IP.String() != "104.21.5.7" {
		t.Fatalf("mapped name: got %v", got)
	}
	// Not in the panel's block: stays loopback, so the guard refuses it.
	if got := publicAddrsForMapped(ctx, "handmade.example.com", lo); got != nil {
		t.Fatalf("a hand-made hosts line must not be rewritten: %v", got)
	}
	if got := publicAddrsForMapped(ctx, "localhost", lo); got != nil {
		t.Fatalf("localhost must stay refused: %v", got)
	}
	if got := publicAddrsForMapped(ctx, "127.0.0.1", lo); got != nil {
		t.Fatalf("a literal address must stay refused: %v", got)
	}
	// Resolved to something that is not loopback: left alone.
	if got := publicAddrsForMapped(ctx, "two.example.com", []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}); got != nil {
		t.Fatalf("non-loopback answers are not ours to replace: %v", got)
	}
	// In the block but without a public address: nothing to offer, guard refuses.
	_ = os.WriteFile(loopbackHostsFile, []byte(sampleHosts+loopbackBeginLine+"\n127.0.0.1 gone.example.com\n"+loopbackEnd+"\n"), 0o644)
	if got := publicAddrsForMapped(ctx, "gone.example.com", lo); got != nil {
		t.Fatalf("no public address: %v", got)
	}
	if !allLoopbackAddrs([]string{"127.0.0.1", "::1"}) || allLoopbackAddrs([]string{"127.0.0.1", "1.2.3.4"}) || allLoopbackAddrs(nil) {
		t.Fatal("allLoopbackAddrs wrong")
	}
}

func TestLoopbackEnabledSetting(t *testing.T) {
	useLoopbackTempFiles(t)
	if err := os.WriteFile(loopbackHostsFile, []byte(sampleHosts), 0o644); err != nil {
		t.Fatal(err)
	}
	if !LoopbackHostsEnabled() {
		t.Fatal("on by default")
	}
	if _, _, err := applyLoopbackNames([]string{"a.example.com"}); err != nil {
		t.Fatal(err)
	}
	// A stored report, as a finished run leaves it.
	loopbackStateMu.Lock()
	_ = writeLoopbackStored(loopbackStored{Seeded: true, Selected: []string{"a.example.com"}, Last: &LoopbackHostsReport{
		Applied: true, Changed: true, Mapped: []string{"a.example.com"}, Added: []string{"a.example.com"},
		Hosts: []LoopbackHost{{Name: "a.example.com", Status: LoopbackMapped, Mapped: true, Selected: true}, {Name: "b.example.com", Status: LoopbackElsewhere}},
	}})
	loopbackStateMu.Unlock()

	if err := SetLoopbackHostsEnabled(false); err != nil {
		t.Fatal(err)
	}
	if LoopbackHostsEnabled() {
		t.Fatal("still on after turning off")
	}
	if b, _ := os.ReadFile(loopbackHostsFile); strings.Contains(string(b), "bzpanel-loopback") {
		t.Fatalf("turning off must remove the lines:\n%s", b)
	}
	st := GetLoopbackHostsState()
	if st.Enabled || st.Running || st.Last == nil || len(st.Last.Mapped) != 0 || st.Last.Hosts[0].Mapped ||
		st.Last.Hosts[0].Status != LoopbackAvailable || !st.Last.Hosts[0].Selected || st.Last.Hosts[1].Status != LoopbackElsewhere {
		t.Fatalf("state after turning off: %+v %+v", st, st.Last)
	}
	// Turning a name on while the feature is off is refused; the choice survives.
	if _, err := SetLoopbackNames(context.Background(), []string{"a.example.com"}, true); !errors.Is(err, ErrLoopbackOff) {
		t.Fatalf("expected the off error, got %v", err)
	}
	loopbackStateMu.Lock()
	stored, _ := readLoopbackStored()
	loopbackStateMu.Unlock()
	if !reflect.DeepEqual(stored.Selected, []string{"a.example.com"}) {
		t.Fatalf("the owner's choice must survive turning off: %v", stored.Selected)
	}

	if err := SetLoopbackHostsEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !LoopbackHostsEnabled() {
		t.Fatal("off after turning on")
	}

	// Busy: a second run is refused, and the state says a check is running.
	release, ok := acquireLoopback()
	if !ok {
		t.Fatal("could not take the run lock")
	}
	loopbackRunning.Store(true)
	if _, err := SyncLoopbackHosts(context.Background(), false); !errors.Is(err, ErrLoopbackBusy) {
		t.Fatalf("expected busy, got %v", err)
	}
	if _, err := SetLoopbackNames(context.Background(), []string{"a.example.com"}, false); !errors.Is(err, ErrLoopbackBusy) {
		t.Fatalf("expected busy, got %v", err)
	}
	if StartLoopbackHostsSync() {
		t.Fatal("a second background run must not start")
	}
	if !GetLoopbackHostsState().Running {
		t.Fatal("state must say running")
	}
	loopbackRunning.Store(false)
	release()
}

// Turning a name off: its line goes at once, the other names stay, and names
// that are in the file without having been chosen are not carried along.
func TestSetLoopbackNamesOff(t *testing.T) {
	useLoopbackTempFiles(t)
	hosts := sampleHosts + loopbackBeginLine + "\n127.0.0.1 a.example.com\n127.0.0.1 b.example.com\n" + loopbackEnd + "\n"
	if err := os.WriteFile(loopbackHostsFile, []byte(hosts), 0o644); err != nil {
		t.Fatal(err)
	}
	// Never configured: the names the file has become the choice.
	res, err := SetLoopbackNames(context.Background(), []string{"B.example.com."}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 1 || res[0].Name != "b.example.com" || res[0].Mapped || res[0].Status != LoopbackAvailable {
		t.Fatalf("result: %+v", res)
	}
	b, _ := os.ReadFile(loopbackHostsFile)
	if !reflect.DeepEqual(loopbackBlockNames(string(b)), []string{"a.example.com"}) {
		t.Fatalf("hosts file:\n%s", b)
	}
	loopbackStateMu.Lock()
	st, _ := readLoopbackStored()
	loopbackStateMu.Unlock()
	if !st.Seeded || !reflect.DeepEqual(st.Selected, []string{"a.example.com"}) || st.Last == nil || !reflect.DeepEqual(st.Last.Mapped, []string{"a.example.com"}) {
		t.Fatalf("state: %+v last %+v", st, st.Last)
	}
	// Turning on a name that is already local needs no check and cannot drop it.
	res, err = SetLoopbackNames(context.Background(), []string{"a.example.com"}, true)
	if err != nil || len(res) != 1 || !res[0].Mapped || res[0].Status != LoopbackMapped {
		t.Fatalf("already local: %+v %v", res, err)
	}
	if b3, _ := os.ReadFile(loopbackHostsFile); string(b3) != string(b) {
		t.Fatal("turning on an already local name changed the hosts file")
	}
	// Not a host name: refused before anything is touched.
	for _, bad := range []string{"a.example.com\n10.0.0.1 x", "*.example.com", "", "127.0.0.1"} {
		if _, err := SetLoopbackNames(context.Background(), []string{bad}, false); !errors.Is(err, ErrLoopbackBadName) {
			t.Fatalf("%q must be refused as a bad name, got %v", bad, err)
		}
	}
	if b2, _ := os.ReadFile(loopbackHostsFile); string(b2) != string(b) {
		t.Fatal("a refused request changed the hosts file")
	}
}

// A settings file that is there but unreadable must not count as "on".
func TestLoopbackDamagedState(t *testing.T) {
	useLoopbackTempFiles(t)
	hosts := sampleHosts + loopbackBeginLine + "\n127.0.0.1 a.example.com\n" + loopbackEnd + "\n"
	_ = os.WriteFile(loopbackHostsFile, []byte(hosts), 0o644)
	_ = os.MkdirAll(filepath.Dir(loopbackStateFile), 0o755)
	_ = os.WriteFile(loopbackStateFile, []byte(""), 0o600) // what a crash before the data reached the disk leaves
	if LoopbackHostsEnabled() {
		t.Fatal("damaged settings must not mean on")
	}
	st := GetLoopbackHostsState()
	if st.Enabled || st.Last == nil || len(st.Last.Errors) == 0 {
		t.Fatalf("the page must show the problem: %+v", st)
	}
	if rep, err := RunLoopbackHostsDaily(context.Background()); rep != nil || err != nil {
		t.Fatalf("the daily run must do nothing: %v %v", rep, err)
	}
	if _, err := SyncLoopbackHosts(context.Background(), true); err == nil {
		t.Fatal("a run with damaged settings must fail, not write")
	}
	if b, _ := os.ReadFile(loopbackHostsFile); string(b) != hosts {
		t.Fatal("hosts file changed with damaged settings")
	}
	// Turning it on again repairs the file.
	if err := SetLoopbackHostsEnabled(true); err != nil {
		t.Fatal(err)
	}
	if !LoopbackHostsEnabled() {
		t.Fatal("not repaired")
	}
}

// A DNS answer that does not fit in one datagram is fetched again over TCP.
func TestQueryATruncated(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip("no TCP listener:", err)
	}
	defer l.Close()
	pc, err := net.ListenPacket("udp", l.Addr().String())
	if err != nil {
		t.Skip("no UDP listener on the same port:", err)
	}
	defer pc.Close()
	answer := func(q dnsmessage.Message, truncated bool) []byte {
		r := dnsmessage.Message{Header: dnsmessage.Header{ID: q.ID, Response: true, Truncated: truncated}, Questions: q.Questions}
		if !truncated {
			r.Answers = []dnsmessage.Resource{{
				Header: dnsmessage.ResourceHeader{Name: q.Questions[0].Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 60},
				Body:   &dnsmessage.AResource{A: [4]byte{104, 21, 5, 7}},
			}}
		}
		b, _ := r.Pack()
		return b
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var q dnsmessage.Message
			if q.Unpack(buf[:n]) == nil && len(q.Questions) == 1 {
				_, _ = pc.WriteTo(answer(q, true), addr)
			}
		}
	}()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var lb [2]byte
				if _, err := io.ReadFull(c, lb[:]); err != nil {
					return
				}
				buf := make([]byte, int(lb[0])<<8|int(lb[1]))
				if _, err := io.ReadFull(c, buf); err != nil {
					return
				}
				var q dnsmessage.Message
				if q.Unpack(buf) != nil || len(q.Questions) != 1 {
					return
				}
				out := answer(q, false)
				_, _ = c.Write(append([]byte{byte(len(out) >> 8), byte(len(out))}, out...))
			}()
		}
	}()
	ips, err := queryA(context.Background(), l.Addr().String(), "big.example.com")
	if err != nil || !reflect.DeepEqual(ips, []string{"104.21.5.7"}) {
		t.Fatalf("got %v %v", ips, err)
	}
}

// Off has to mean "no lines", also when the removal at turn-off never ran
// (the panel was restarted while a check held the lock).
func TestLoopbackOffClearsLeftovers(t *testing.T) {
	useLoopbackTempFiles(t)
	hosts := sampleHosts + loopbackBeginLine + "\n127.0.0.1 a.example.com\n" + loopbackEnd + "\n"
	_ = os.WriteFile(loopbackHostsFile, []byte(hosts), 0o644)
	off := false
	loopbackStateMu.Lock()
	_ = writeLoopbackStored(loopbackStored{Enabled: &off, Seeded: true, Selected: []string{"a.example.com"}})
	loopbackStateMu.Unlock()
	if rep, err := RunLoopbackHostsDaily(context.Background()); rep != nil || err != nil {
		t.Fatalf("daily run while off: %v %v", rep, err)
	}
	b, _ := os.ReadFile(loopbackHostsFile)
	if strings.Contains(string(b), "bzpanel-loopback") {
		t.Fatalf("lines left while off:\n%s", b)
	}
	loopbackStateMu.Lock()
	st, _ := readLoopbackStored()
	loopbackStateMu.Unlock()
	if !reflect.DeepEqual(st.Selected, []string{"a.example.com"}) {
		t.Fatalf("the choice must be kept: %v", st.Selected)
	}
}

func TestReadTenantFile(t *testing.T) {
	dir := t.TempDir()
	small := filepath.Join(dir, ".env")
	_ = os.WriteFile(small, []byte("A=https://a.example.com\n"), 0o644)
	if b := readTenantFile(small, 1024); string(b) != "A=https://a.example.com\n" {
		t.Fatalf("small file: %q", b)
	}
	big := filepath.Join(dir, ".env.big")
	_ = os.WriteFile(big, []byte(strings.Repeat("x", 2048)), 0o644)
	if b := readTenantFile(big, 1024); b != nil {
		t.Fatal("a file over the limit must not be read")
	}
	if b := readTenantFile(dir, 1024); b != nil {
		t.Fatal("a directory must not be read")
	}
	if b := readTenantFile(filepath.Join(dir, "missing"), 1024); b != nil {
		t.Fatal("a missing file must not be read")
	}
}
