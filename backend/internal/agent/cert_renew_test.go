package agent

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWebrootCerts(t *testing.T) {
	dir := t.TempDir()
	live, ren := filepath.Join(dir, "live"), filepath.Join(dir, "renewal")
	os.MkdirAll(ren, 0o755)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	add := func(name, auth string, left time.Duration) {
		tpl := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{name, "cname." + name},
			NotBefore: time.Now().Add(-24 * time.Hour * 100), NotAfter: time.Now().Add(left)}
		der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		os.MkdirAll(filepath.Join(live, name), 0o755)
		os.WriteFile(filepath.Join(live, name, "cert.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o644)
		os.WriteFile(filepath.Join(ren, name+".conf"), []byte("[renewalparams]\nauthenticator = "+auth+"\n"), 0o644)
	}
	const day = 24 * time.Hour
	add("soon.com", "webroot", 10*day)
	add("expired.com", "webroot", -5*day)
	add("fresh.com", "webroot", 80*day)
	add("manual.com", "manual", 10*day)
	os.WriteFile(filepath.Join(ren, "nofile.com.conf"), []byte("authenticator = webroot\n"), 0o644)

	got := map[string]int{}
	for _, c := range webrootCerts(filepath.Join(ren, "*.conf"), live, time.Now().Add(30*day)) {
		got[c.Name] = len(c.DNSNames)
	}
	if len(got) != 2 || got["soon.com"] != 2 || got["expired.com"] != 2 {
		t.Errorf("got %v, want soon.com and expired.com", got)
	}
}

// A validation failure must not be retried: every try uses up one of the five
// failures per hour Let's Encrypt allows for a name.
func TestCertbotRetryable(t *testing.T) {
	for s, want := range map[string]bool{
		"Some challenges have failed. DNS problem: query timed out looking up A for a.com": false,
		"too many failed authorizations (5) for \"a.com\"; connection reset by peer":         false,
		"HTTPSConnectionPool(host='acme-v02.api.letsencrypt.org'): Read timed out.":         true,
		"Another instance of Certbot is already running.":                                   true,
	} {
		if got := certbotErrRetryable(s); got != want {
			t.Errorf("%q: %v, want %v", s, got, want)
		}
	}
}
