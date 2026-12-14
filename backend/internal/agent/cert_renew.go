package agent

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LetsEncryptCert is a certificate certbot renews on this server.
type LetsEncryptCert struct {
	Name     string // certbot --cert-name
	DNSNames []string
	NotAfter time.Time
}

const certbotLiveDir = "/etc/letsencrypt/live"

// WebrootCertsExpiringBefore lists the certificates certbot renews over HTTP-01
// that run out before the given time.
func WebrootCertsExpiringBefore(limit time.Time) []LetsEncryptCert {
	return webrootCerts(certbotRenewalGlob, certbotLiveDir, limit)
}

func webrootCerts(renewalGlob, liveDir string, limit time.Time) []LetsEncryptCert {
	confs, _ := filepath.Glob(renewalGlob)
	var out []LetsEncryptCert
	for _, conf := range confs {
		body, err := os.ReadFile(conf)
		if err != nil || !strings.Contains(string(body), "authenticator = webroot") {
			continue
		}
		name := strings.TrimSuffix(filepath.Base(conf), ".conf")
		raw, err := os.ReadFile(filepath.Join(liveDir, name, "cert.pem"))
		if err != nil {
			continue
		}
		block, _ := pem.Decode(raw)
		if block == nil {
			continue
		}
		crt, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !crt.NotAfter.Before(limit) {
			continue
		}
		out = append(out, LetsEncryptCert{Name: name, DNSNames: crt.DNSNames, NotAfter: crt.NotAfter})
	}
	return out
}

// ReissueWithNames replaces the certificate stored under certName by one that
// covers exactly names. The files keep their path, so no config has to change.
func ReissueWithNames(ctx context.Context, certName, email string, names []string) error {
	ensureAcmeWebroot(ctx)
	args := []string{
		"certonly", "--webroot", "-w", AcmeChallengeRoot,
		"--non-interactive", "--agree-tos", "--force-renewal", "--renew-with-new-domains",
		"--cert-name", certName, "-m", email,
	}
	for _, n := range names {
		args = append(args, "-d", n)
	}
	_, err := runCertbot(ctx, args...)
	return err
}

const nginxRenewHook = "/etc/letsencrypt/renewal-hooks/deploy/bzpanel-nginx-reload.sh"

// ensureNginxRenewHook makes certbot's own timer reload nginx after a renewal.
// Without it nginx keeps serving the old certificate until something else happens
// to reload it, so a renewed site can still show an expired certificate.
func ensureNginxRenewHook() error {
	const body = "#!/bin/sh\n# Managed by the panel. Runs after every certbot renewal.\nnginx -t -q 2>/dev/null && systemctl reload nginx || true\n"
	if cur, err := os.ReadFile(nginxRenewHook); err == nil && string(cur) == body {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(nginxRenewHook), 0o755); err != nil {
		return err
	}
	return os.WriteFile(nginxRenewHook, []byte(body), 0o755)
}
