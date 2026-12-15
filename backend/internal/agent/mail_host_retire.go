package agent

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Until v3.1.237 every domain got its own mail host, mail.<domain>, and
// `bzpanel mail-ssl` gave each one a Let's Encrypt certificate, a Postfix
// tls_server_sni_maps line, a Dovecot local_name block and an nginx helper vhost.
// Mail now runs on one shared host (Server Settings → Mail Hostname), so those
// pieces only cost renewals that fail once the mail.<domain> record is gone.
// RetireMailHostCerts removes them.

var (
	postfixSNIMap       = "/etc/postfix/sni-map"
	dovecotSNIConf      = "/etc/dovecot/conf.d/99-panel-mail-sni.conf"
	mailSSLSweepCron    = "/etc/cron.d/serverpanel-mail-ssl-sweep"
	mailRetireBackupDir = "/var/backups/bzpanel"
	certbotRenewalDir   = "/etc/letsencrypt/renewal"
)

// RetiredMailCert is one mail.<x> host whose certificate or SNI entry goes.
type RetiredMailCert struct {
	Host    string `json:"host"`
	Cert    bool   `json:"cert"`    // a certbot lineage of that name exists
	Postfix bool   `json:"postfix"` // a line in the Postfix SNI map
	Dovecot bool   `json:"dovecot"` // a local_name block for Dovecot
	Vhost   bool   `json:"vhost"`   // the nginx helper vhost bzpanel wrote
}

// isRetirableMailHost reports whether a name belongs to the per-domain model:
// mail.<something>, and not a name the caller must keep.
func isRetirableMailHost(name string, keep map[string]bool) bool {
	n := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(name), "."))
	return strings.HasPrefix(n, "mail.") && strings.Count(n, ".") >= 2 && !keep[n]
}

// filterSNIMap drops the Postfix SNI map lines whose host drop() accepts.
func filterSNIMap(text string, drop func(string) bool) (string, []string) {
	var out, removed []string
	for _, ln := range strings.Split(text, "\n") {
		f := strings.Fields(ln)
		if len(f) > 0 && !strings.HasPrefix(f[0], "#") && drop(f[0]) {
			removed = append(removed, strings.ToLower(f[0]))
			continue
		}
		if strings.TrimSpace(ln) != "" {
			out = append(out, ln)
		}
	}
	if len(out) == 0 {
		return "", removed
	}
	return strings.Join(out, "\n") + "\n", removed
}

// filterDovecotSNI drops the `local_name <host> { … }` blocks whose host drop()
// accepts. Anything it does not understand is kept as it is.
func filterDovecotSNI(text string, drop func(string) bool) (string, []string) {
	var out, removed []string
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		f := strings.Fields(lines[i])
		if len(f) >= 3 && f[0] == "local_name" && f[len(f)-1] == "{" && drop(f[1]) {
			depth, j := 0, i
			for ; j < len(lines); j++ {
				depth += strings.Count(lines[j], "{") - strings.Count(lines[j], "}")
				if depth <= 0 {
					break
				}
			}
			if j == len(lines) { // no closing brace: leave the file alone
				return text, nil
			}
			removed = append(removed, strings.ToLower(f[1]))
			i = j
			continue
		}
		out = append(out, lines[i])
	}
	// Collapse the blank lines the removed blocks leave behind.
	var tidy []string
	for _, ln := range out {
		if strings.TrimSpace(ln) == "" && len(tidy) > 0 && strings.TrimSpace(tidy[len(tidy)-1]) == "" {
			continue
		}
		tidy = append(tidy, ln)
	}
	return strings.TrimRight(strings.Join(tidy, "\n"), "\n") + "\n", removed
}

// certNames reads the names a certbot lineage covers.
func certNames(liveDir, name string) ([]string, bool) {
	raw, err := os.ReadFile(filepath.Join(liveDir, name, "cert.pem"))
	if err != nil {
		return nil, false
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, false
	}
	crt, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, false
	}
	return crt.DNSNames, true
}

// usedOutsideMailSNI reports whether a config other than the SNI files bzpanel
// manages points at the certificate: then it is in use and must stay.
func usedOutsideMailSNI(ctx context.Context, certName string) bool {
	path := "/etc/letsencrypt/live/" + certName + "/"
	r, _ := RunCommand(ctx, "grep", "-rlF", "--", path,
		"/etc/nginx", "/etc/postfix/main.cf", "/etc/postfix/master.cf", "/etc/dovecot")
	if r == nil {
		return false
	}
	for _, f := range strings.Fields(r.Output) {
		base := filepath.Base(f)
		if f == dovecotSNIConf || strings.HasPrefix(base, "mail-mail.") {
			continue
		}
		return true
	}
	return false
}

// RetireMailHostCerts finds, and with apply removes, the per-domain mail host
// certificates and SNI entries. keep holds names that must stay (the shared mail
// host, and any mail.<x> that is a site of its own). A copy of every file it
// changes or deletes is saved first; the path is returned.
func RetireMailHostCerts(ctx context.Context, keep map[string]bool, apply bool) ([]RetiredMailCert, string, error) {
	byHost := map[string]*RetiredMailCert{}
	get := func(h string) *RetiredMailCert {
		h = strings.ToLower(h)
		if byHost[h] == nil {
			byHost[h] = &RetiredMailCert{Host: h}
		}
		return byHost[h]
	}
	drop := func(h string) bool { return isRetirableMailHost(h, keep) }

	// Lineages: a live certificate, a renewal config, or an empty folder that a
	// transfer left behind. A certificate that also covers another name stays.
	lineages := map[string]bool{}
	if entries, err := os.ReadDir(certbotLiveDir); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				lineages[e.Name()] = true
			}
		}
	}
	confs, _ := filepath.Glob(filepath.Join(certbotRenewalDir, "*.conf"))
	for _, c := range confs {
		lineages[strings.TrimSuffix(filepath.Base(c), ".conf")] = true
	}
	for name := range lineages {
		if !drop(name) {
			continue
		}
		if names, ok := certNames(certbotLiveDir, name); ok {
			mailOnly := len(names) > 0
			for _, n := range names {
				mailOnly = mailOnly && drop(n)
			}
			if !mailOnly {
				continue
			}
		}
		if usedOutsideMailSNI(ctx, name) {
			continue
		}
		get(name).Cert = true
	}
	sniText, _ := os.ReadFile(postfixSNIMap)
	newSNI, sniGone := filterSNIMap(string(sniText), drop)
	for _, h := range sniGone {
		get(h).Postfix = true
	}
	dovText, _ := os.ReadFile(dovecotSNIConf)
	newDov, dovGone := filterDovecotSNI(string(dovText), drop)
	for _, h := range dovGone {
		get(h).Dovecot = true
	}
	vhosts, _ := filepath.Glob("/etc/nginx/sites-available/mail-mail.*")
	for _, v := range vhosts {
		if h := strings.TrimPrefix(filepath.Base(v), "mail-"); drop(h) {
			get(h).Vhost = true
		}
	}

	var list []RetiredMailCert
	for _, r := range byHost {
		list = append(list, *r)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Host < list[j].Host })
	if !apply {
		return list, "", nil
	}
	_ = os.Remove(mailSSLSweepCron) // the hourly job that issued these
	if len(list) == 0 {
		return nil, "", nil
	}

	// 1. A copy of everything that changes, before anything does.
	if err := os.MkdirAll(mailRetireBackupDir, 0o700); err != nil {
		return list, "", fmt.Errorf("backup folder: %w", err)
	}
	backup := filepath.Join(mailRetireBackupDir, fmt.Sprintf("mail-host-certs-%d.tar.gz", time.Now().Unix()))
	args := []string{"-czf", backup, "--ignore-failed-read", "-C", "/",
		strings.TrimPrefix(postfixSNIMap, "/"), strings.TrimPrefix(dovecotSNIConf, "/")}
	for _, r := range list {
		args = append(args,
			"etc/letsencrypt/live/"+r.Host, "etc/letsencrypt/archive/"+r.Host, "etc/letsencrypt/renewal/"+r.Host+".conf",
			"etc/nginx/sites-available/mail-"+r.Host)
	}
	if _, err := RunCommand(ctx, "tar", args...); err != nil {
		if _, statErr := os.Stat(backup); statErr != nil {
			return list, "", fmt.Errorf("could not save a copy first, so nothing was changed: %w", err)
		}
	}

	// 2. Postfix: the SNI map without these hosts.
	if len(sniGone) > 0 {
		if err := os.WriteFile(postfixSNIMap, []byte(newSNI), 0o644); err != nil {
			return list, backup, fmt.Errorf("postfix SNI map: %w", err)
		}
		if _, err := RunCommand(ctx, "postmap", "-F", "hash:"+postfixSNIMap); err != nil {
			return list, backup, fmt.Errorf("postmap: %w", err)
		}
		_, _ = RunCommand(ctx, "systemctl", "reload", "postfix")
	}

	// 3. Dovecot: drop the blocks; put the old file back if Dovecot rejects it.
	if len(dovGone) > 0 {
		if err := os.WriteFile(dovecotSNIConf, []byte(newDov), 0o644); err != nil {
			return list, backup, fmt.Errorf("dovecot SNI config: %w", err)
		}
		if _, err := RunCommand(ctx, "doveconf", "-n"); err != nil {
			_ = os.WriteFile(dovecotSNIConf, dovText, 0o644)
			return list, backup, fmt.Errorf("dovecot did not accept the config without the mail hosts, so it was put back: %w", err)
		}
		_, _ = RunCommand(ctx, "systemctl", "reload", "dovecot")
	}

	// 4. nginx helper vhosts.
	reloadNginx := false
	for _, r := range list {
		if r.Vhost {
			_ = os.Remove("/etc/nginx/sites-enabled/mail-" + r.Host)
			_ = os.Remove("/etc/nginx/sites-available/mail-" + r.Host)
			reloadNginx = true
		}
	}
	if reloadNginx {
		_ = ReloadNginx(ctx)
	}

	// 5. The certificates, last: nothing points at them any more. The files are
	// removed directly, as `certbot delete` does: that command waits for any
	// certbot run in progress, which can be the whole renewal timer.
	var firstErr error
	for _, r := range list {
		if !r.Cert {
			continue
		}
		for _, p := range []string{
			filepath.Join(certbotRenewalDir, r.Host+".conf"),
			filepath.Join(certbotLiveDir, r.Host),
			filepath.Join(filepath.Dir(certbotLiveDir), "archive", r.Host),
		} {
			if err := os.RemoveAll(p); err != nil && firstErr == nil {
				firstErr = fmt.Errorf("remove %s: %w", p, err)
			}
		}
	}
	return list, backup, firstErr
}
