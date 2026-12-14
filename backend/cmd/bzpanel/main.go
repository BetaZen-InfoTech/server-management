// bzpanel is the SSH-facing admin CLI for the Betazen Server Panel.
//
// Installed at /opt/serverpanel/bin/bzpanel and symlinked from
// /usr/local/bin/bzpanel, so any operator with root SSH can run:
//
//	bzpanel info                        # show panel status + URL + admin
//	bzpanel admin-email  new@host.tld   # rotate super admin email
//	bzpanel admin-password [newpass]    # rotate super admin password
//	bzpanel domain       panel.foo.tld  # change panel access domain
//	bzpanel ssl         [--email a@b]   # issue/renew Let's Encrypt cert
//	bzpanel restart                     # restart the panel systemd unit
//	bzpanel status                      # show systemd status
//
// Design:
//   - Mongo writes use the same connection config the panel itself loads
//     from /opt/serverpanel/.env, so a fresh install "just works" without
//     any extra plumbing.
//   - Domain + SSL commands rewrite /etc/nginx/sites-available/serverpanel
//     from the same templates install.sh uses, keeping a single source of
//     truth for the proxy layout.
//   - All destructive operations print the before/after and exit non-zero
//     on failure so the SSH session surfaces the error cleanly.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/betazeninfotech/whm-cpanel-management/internal/agent"
	"github.com/betazeninfotech/whm-cpanel-management/internal/config"
	"github.com/betazeninfotech/whm-cpanel-management/internal/database"
	"github.com/betazeninfotech/whm-cpanel-management/internal/services"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/constants"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/crypto"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/password"
	"github.com/betazeninfotech/whm-cpanel-management/pkg/version"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"golang.org/x/term"
)

const (
	installDir = "/opt/serverpanel"
	envFile    = "/opt/serverpanel/.env"
	nginxSite  = "/etc/nginx/sites-available/serverpanel"
)

func main() {
	// Every action this binary performs (reading /opt/serverpanel/.env,
	// writing /etc/nginx/sites-available/serverpanel, running certbot,
	// restarting systemd units, rewriting the super admin user in
	// Mongo) requires root. Instead of failing later with cryptic
	// EACCES trails, we re-exec ourselves under sudo up front so a
	// regular user can type `bsp` and hit a password prompt exactly
	// once — matching the UX of ufw/snap/docker when run unprivileged.
	//
	// Only `help` / `-h` / `--help` escapes the root gate, so a user
	// can still discover the commands without needing sudo.
	if !isHelpInvocation() {
		ensureRoot()
	}

	// No subcommand → launch the interactive admin console. Lets an
	// operator SSH in, type `bsp` (or `bzpanel`), and manage the panel
	// from a numbered menu without having to remember subcommands.
	// Pipe-friendly: only starts the menu when stdin is a TTY; a
	// non-TTY invocation with no args keeps the old "print usage"
	// behaviour so scripts don't silently hang.
	if len(os.Args) < 2 {
		if isTTY(os.Stdin) {
			if err := interactiveMenu(); err != nil {
				fmt.Fprintf(os.Stderr, "bzpanel: %v\n", err)
				os.Exit(1)
			}
			return
		}
		usage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	var err error
	switch cmd {
	case "menu", "console", "bsp":
		// Explicit entry into the interactive console; handy when an
		// operator symlinks bzpanel to bsp but still invokes it with a
		// subcommand out of habit ("bsp menu").
		err = interactiveMenu()
	case "info":
		err = cmdInfo()
	case "admin-email":
		err = cmdAdminEmail(args)
	case "admin-password", "admin-pass", "passwd":
		err = cmdAdminPassword(args)
	case "domain":
		err = cmdDomain(args)
	case "ssl":
		err = cmdSSL(args)
	case "restart":
		err = run("systemctl", "restart", "serverpanel")
	case "status":
		err = run("systemctl", "status", "serverpanel", "--no-pager")
	case "mongo-bootstrap":
		err = cmdMongoBootstrap()
	case "rebuild":
		err = cmdRebuild()
	case "deploy", "update", "upgrade":
		err = cmdDeploy()
	case "heal-dns", "repair-dns":
		err = cmdHealDNS()
	case "heal-mail", "repair-mail":
		err = cmdHealMail()
	case "heal-mailboxes", "repair-mailboxes", "rehydrate-mailboxes":
		err = cmdHealMailboxes()
	case "heal-mail-perms", "repair-mail-perms":
		// Same code path as heal-mailboxes — RebuildMailboxMaps now
		// includes the vmail:vmail chown sweep. Aliased so an operator
		// looking for "fix mail permissions" finds it.
		err = cmdHealMailboxes()
	case "heal-mail-sso", "repair-mail-sso":
		err = cmdHealMailSSO()
	case "rekey-mail-sso", "recover-mail-sso":
		err = cmdRekeyMailSSO(os.Args[2:])
	case "repair-ssl-links", "fix-ssl-renewal":
		err = cmdRepairSSLLinks()
	case "heal-deployments", "repair-deployments":
		err = cmdHealDeployments()
	case "heal-after-transfer", "rehydrate-after-transfer", "post-transfer-heal":
		err = cmdHealAfterTransfer()
	case "reassign-ip", "ip-reassign", "rewrite-ip":
		err = cmdReassignIP(args)
	case "cf-relink", "reconnect-cloudflare", "cloudflare-relink", "relink-cloudflare":
		err = cmdCFRelink(args)
	case "reconcile", "reconcile-providers", "dns-reconcile", "fix-providers":
		err = cmdReconcileProviders()
	case "heal-tenants", "fix-tenants", "tenant-heal":
		err = cmdHealTenants(args)
	case "resync-users", "recover-users", "remirror-users":
		err = cmdResyncUsers(args)
	case "backup-run", "run-backup", "backup-schedule-run":
		err = cmdBackupRun(args)
	case "diag-mail-login", "diag-mail", "mail-diag":
		err = cmdDiagMailLogin(args)
	case "heal-www", "repair-www":
		err = cmdHealWWW()
	case "mail-host-ssl", "shared-mail-ssl", "mail-default-ssl":
		err = cmdMailHostSSL(args)
	case "mail-host", "ensure-mail-host", "mail-hostname-setup":
		err = cmdMailHost(args)
	case "renew-repair":
		err = cmdRenewRepair()
	case "stale-ips", "old-ips":
		err = cmdStaleIPs(args)
	case "mail-cleanup", "unused-mail-records":
		err = cmdMailCleanup(args)
	case "mail-ssl":
		err = cmdMailSSL(args)
	case "mail-ssl-sweep":
		err = cmdMailSSLSweep()
	case "heal-unit-limits", "fix-unit-limits", "raise-fd-limits":
		err = cmdHealUnitLimits(args)
	case "default-pages", "error-pages", "apply-error-pages", "welcome-pages":
		err = cmdDefaultPages()
	case "-h", "--help", "help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "bzpanel: unknown command %q\n\n", cmd)
		usage()
		os.Exit(1)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "bzpanel: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Println(`Betazen Server Panel — admin CLI (bzpanel / bsp)

Usage:
  bsp                       Interactive admin console (numbered menu)
  bzpanel <command> [args]  Scripted invocation

Commands:
  info                       Show panel version, domain, admin email, service state
  admin-email <new-email>    Change the super admin (vendor_owner) email
  admin-password [new-pass]  Change the super admin password (prompts if omitted)
  domain <new-domain>        Change panel access domain (.env + nginx + restart)
  ssl [--email EMAIL]        Issue/renew Let's Encrypt cert for current domain
  restart                    Restart the serverpanel systemd service
  status                     Show serverpanel systemd status
  mongo-bootstrap            Grant the panel's mongo user 'root' role so MongoDB
                             database creation works. One-shot fix for the
                             "not authorized to execute command createUser"
                             error on the WHM Databases page.
  mail-ssl-sweep             Walk every panel-tracked domain and run
                             mail-ssl for each. Cron-safe + idempotent
                             — newly-added domains get their mail
                             cert + SNI wiring on the next sweep pass
                             once public DNS lights up. install.sh
                             writes an hourly cron entry; operator
                             can also run it manually after a bulk
                             domain import.
  mail-ssl <domain>          Issue Let's Encrypt cert for mail.<domain>
                             and wire Postfix + Dovecot SNI dispatch so
                             strict clients (Gmail "Send mail as",
                             Outlook 365, modern Thunderbird) accept the
                             cert. Required to fix the "Authentication
                             error" Gmail shows when configuring the
                             panel as an outbound SMTP relay — the
                             default snake-oil cert fails Gmail's TLS
                             validation BEFORE auth is sent. Pre-flight:
                             mail.<domain> A record must point at this
                             server and port 80 must be reachable.
                             Idempotent.
  heal-mail                  Dedupe /etc/dovecot/users and
                             /etc/postfix/virtual_mailbox_maps so the LAST
                             entry per mailbox (most recent password)
                             wins. Run after seeing "User <email> exists
                             more than once" in mail.log or when manual
                             IMAP/SMTP login fails with the latest
                             panel-set password. Idempotent. Aliases:
                             repair-mail.
  heal-dns                   Backfill A + www CNAME records for any subdomain
                             rows that lack them. Idempotent. Use after a
                             pre-3.0.24 install where AddRecord errors were
                             silently swallowed and the panel ended up with
                             "domain row exists, but DNS not resolving"
                             ghost subdomains. Aliases: repair-dns.
  heal-mail-perms            Re-chown every /home/<user>/mail/ tree to
                             vmail:vmail. Server transfer preserves source
                             ownership so migrated maildirs land owned by
                             the destination's hosting user, Dovecot LMTP
                             (which runs as vmail) can't write to tmp/,
                             and every inbound delivery defers with
                             "open(...tmp/...) failed: Permission denied"
                             in mail.log. Same code path as heal-mailboxes
                             since v3.1.62. Aliases: repair-mail-perms.
  heal-mail-sso              Clear stale webmail-SSO ciphertexts left by
                             a pre-v3.1.61 migration (encrypted_pass sealed
                             under the SOURCE's JWT_SECRET that this box
                             can't decrypt). Affected mailboxes' "Open in
                             Webmail" arrow currently produces "Server
                             Error: Internal error occurred" in Roundcube;
                             after this heal they get a clean "Set password
                             to enable SSO" CTA. IMAP/SMTP login itself is
                             unaffected — the SHA512-CRYPT password hash
                             is portable. Aliases: repair-mail-sso.
                             Since v3.1.176 the blob is PARKED rather than
                             destroyed, so rekey-mail-sso can still recover it.
  rekey-mail-sso <SECRET>    Recover webmail SSO for mailboxes a transfer
                             parked in legacy_encrypted_pass, using the OLD
                             server's JWT_SECRET (or --from-env <old .env>).
                             Every blob that decrypts is re-sealed under this
                             panel's key — SSO works again with NO password
                             reset, so users keep their mail-client settings.
                             Non-destructive: blobs that don't decrypt stay
                             parked, so retrying with another key is free.
                             Aliases: recover-mail-sso.
  repair-ssl-links           Fix a Let's Encrypt tree flattened by a
                             pre-v3.1.177 migration: live/<d>/*.pem left as
                             regular files instead of symlinks into archive/
                             (certbot then skips every renewal with "expected
                             ... to be a symlink"), and renewal configs whose
                             ACME account key never came across ("Account ...
                             does not exist"). Only relinks when the archive
                             file is byte-identical to what is being served,
                             so the live certificate never changes; originals
                             are backed up. Idempotent.
                             Aliases: fix-ssl-renewal.
  heal-www                   Make https://www.<d> work for every domain on
                             the box. Walks every panel domain, ensures
                             www.<d> is in the nginx vhost server_name list,
                             and reissues the
                             Let's Encrypt cert with both as additional SANs.
                             Idempotent. Use after upgrading to v3.1.11+ to
                             heal Deploy Software / reverse-proxy / static-
                             frontend domains whose old vhost templates only
                             listed the bare apex (so https://www.<d> hit
                             the panel's catch-all 404). Aliases: repair-www.
  heal-unit-limits           Raise the file-descriptor + task ceilings on every
                             deployed app unit (sp-proj-*.service, sp-app-*.service)
                             via a non-destructive systemd drop-in
                             (<unit>.service.d/limits.conf: LimitNOFILE=65536:1048576,
                             TasksMax=16384) + daemon-reload. NEVER restarts apps
                             by default (limits apply on each app's next redeploy);
                             pass --restart to also restart running units whose
                             effective limit is still low (interrupts them). Also
                             ensures nginx worker_rlimit_nofile (nginx -t guarded).
                             Fixes high-concurrency apps freezing with
                             EMFILE at the default ~1024 fds. Unit files are
                             not rewritten. Idempotent, best-effort per unit.
                             Aliases: fix-unit-limits, raise-fd-limits.
  diag-mail-login <email>    Run end-to-end IMAP-login diagnostics on a
                             specific mailbox: Mongo row, password hash
                             presence + scheme, /etc/dovecot/users line,
                             /etc/postfix/virtual_mailbox_maps line,
                             /etc/postfix/virtual_mailbox_domains line,
                             maildir directory existence + ownership +
                             perms, dovecot service state, and a
                             doveadm-auth dry-run. Use after a transfer
                             when the operator reports "I can't log in
                             to email/webmail" — pinpoints exactly which
                             link in the chain is broken so the fix is
                             obvious. Aliases: diag-mail, mail-diag.
  reassign-ip <old> <new>    Rewrite every panel-tracked record that embeds
                             <old> server IP to use <new>. Scope: PowerDNS A
                             records + SPF TXT + Mongo domains.server_ip +
                             dns_zones.server_ip + /opt/serverpanel/.env
                             SERVER_IP + panel nginx vhost server_name. Also
                             re-stamps NS+SOA on every zone with the canonical
                             dns1-dns4.betazeninfotech.com nameservers so
                             transfer-imported zones stop advertising the
                             source's NS values. Idempotent — safe to re-run.
                             Aliases: ip-reassign, rewrite-ip. <old> may be
                             omitted to auto-detect from 'hostname -I'. Now also
                             rewrites AAAA records + pure-ftpd ForcePassiveIP.
  cf-relink                  Re-connect local DNS zones to Cloudflare by pulling
                             each zone's id straight from the Cloudflare account
                             (restamps provider + cf_zone_id + cf_record_id).
                             Repairs a box migrated before v3.1.222 whose zones
                             lost their Cloudflare link, so a following
                             'reassign-ip' can repoint the live CF origins.
                             Metadata-only, moves no traffic, idempotent.
                             Aliases: reconnect-cloudflare, cloudflare-relink.
  reconcile                  Correct dns_zones.provider for every zone to match
                             where its registrar nameservers ACTUALLY point now
                             (panel NS -> powerdns, Cloudflare NS -> cloudflare).
                             Fixes "switched Cloudflare->PowerDNS but the panel
                             still shows Cloudflare" after a migration. Classifies
                             by live NS, leaves unresolved/third-party untouched,
                             idempotent. Runs automatically after Sync Panel Records.
                             Aliases: reconcile-providers, dns-reconcile.
  renew-repair               Renew certificates that are stuck because one of their
                             names (an old cname.<site> alias) no longer exists.
                             The panel also does this once a day.
  stale-ips [<old-ip>...]    List Cloudflare A records that still point at an old
                             server of this panel (the addresses it remembers,
                             plus any you name). A name that has both the old and
                             the current IP loads only part of the time. Only
                             lists; --apply removes those old duplicates, after
                             saving a copy under /root. A name that has only the
                             old IP is reported, never removed. Alias: old-ips.
  mail-cleanup               List the MX/SPF/DMARC records of subdomains that have
                             no mail (mail off, no mailbox, no forwarder). Older
                             panels wrote these for every subdomain and server
                             transfers copied them. Only lists; add --apply to
                             remove them from the panel and PowerDNS, after saving
                             a copy under /root. Records you made yourself, DKIM
                             keys, main domains and Cloudflare are never touched.
  heal-tenants               Repair tenant_id integrity: enforce root.tenant_id
                             == _id for every vendor and re-point any child row
                             (projects/domains/services/databases/apps/wordpress)
                             whose tenant no longer resolves to its owner's
                             tenant. Fixes "projects/domains missing from a
                             vendor's view after migration". Source-independent,
                             idempotent. Aliases: fix-tenants, tenant-heal.
  resync-users <src-ip>      Re-mirror the SOURCE panel's user roster onto this
                             box + heal tenants — recovers accounts an older
                             migration dropped (e.g. pre-v3.1.224 @localhost
                             hosting customers) with NO file copy, NO DNS change,
                             NO IP cutover. Upsert-by-email, never deletes.
                             Source root password read from BZ_SRC_PASS env.
                             Aliases: recover-users, remirror-users.
  backup-run <schedule-id>   Run a scheduled in-panel backup now and enforce its
                             retention. This is what the backup scheduler's cron
                             entry calls. Aliases: run-backup.
  mail-host                  Publish the SHARED mail hostname's A record
                             (Server Settings -> Mail Hostname; default
                             mailmx.betazeninfotech.com) -> server IP in its own
                             zone, so every domain's MX (now a single shared host,
                             no per-domain mail.<domain>) resolves. Idempotent.
                             No-op if that zone is hosted off this server.
                             Aliases: ensure-mail-host, mail-hostname-setup.
  mail-host-ssl              Make the SHARED mail host the DEFAULT IMAP/POP3/SMTP
                             certificate: ensure its A record, issue a Let's
                             Encrypt cert if missing, point Postfix + Dovecot at
                             it, and install a renewal hook. One cert covers every
                             mailbox (all connect to the one shared host) -- no
                             per-domain mail.<domain> cert/SNI needed. Idempotent;
                             run it post-migration so clients stop hitting the
                             snakeoil/self-signed default. Aliases: shared-mail-ssl.
  rebuild                    Rebuild server + agent + bzpanel + seed from the
                             on-disk source at /opt/serverpanel and restart
                             the panel service. Use after editing source
                             locally; pairs with 'deploy' for git-pull form.
  deploy                     git pull (or git fetch + reset to origin/main on
                             the configured branch) then rebuild + restart.
                             The one-stop "ship the latest GitHub commit to
                             this VPS" command. Aliases: update, upgrade.
  help                       Show this message

Files touched:
  /opt/serverpanel/.env
  /etc/nginx/sites-available/serverpanel
  /etc/letsencrypt/live/<domain>/*.pem

Must be run as root.`)
}

// ---------------------------------------------------------------------------
// info
// ---------------------------------------------------------------------------

func cmdInfo() error {
	cfg := config.Load()

	// Idempotent self-heal: lowercases any mixed-case admin email row
	// from a pre-3.0.28 install. Reports inline so the operator
	// understands what just happened (and that login should now work).
	if healed, changes, err := healAdminEmailCasing(cfg); err == nil && healed > 0 {
		fmt.Println("Auto-fix: normalised mixed-case admin email row(s):")
		for _, c := range changes {
			fmt.Println("  •", c)
		}
		fmt.Println()
	}

	fmt.Printf("Panel:      %s %s\n", version.Name, version.Number())
	fmt.Printf("Domain:     %s\n", cfg.Domain)
	fmt.Printf("Server IP:  %s\n", cfg.ServerIP)
	fmt.Printf("Env:        %s\n", cfg.AppEnv)

	// SSL cert presence — mirrors the scheme logic in install.sh's summary.
	scheme := "http://"
	if _, err := os.Stat(fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", cfg.Domain)); err == nil {
		scheme = "https://"
	}
	fmt.Printf("Panel URL:  %s%s\n", scheme, cfg.Domain)
	fmt.Printf("WHM:        %s%s/whm\n", scheme, cfg.Domain)
	fmt.Printf("User Panel: %s%s/user-panel\n", scheme, cfg.Domain)

	// Super admin — look up whatever vendor_owner the DB currently has.
	owner, err := findSuperAdmin(cfg)
	if err != nil {
		fmt.Printf("Admin:      (lookup failed: %v)\n", err)
	} else {
		fmt.Printf("Admin:      %s\n", owner.email)
	}

	// systemd status — one-line form.
	out, _ := exec.Command("systemctl", "is-active", "serverpanel").Output()
	fmt.Printf("Service:    %s", string(out))
	return nil
}

// ---------------------------------------------------------------------------
// admin-email
// ---------------------------------------------------------------------------

func cmdAdminEmail(args []string) error {
	var newEmail string
	if len(args) > 0 {
		newEmail = strings.TrimSpace(args[0])
	} else {
		newEmail = prompt("New super admin email: ")
	}
	// Lowercase before validation + write so we honour the global
	// invariant the rest of auth_service.go enforces: every email in
	// users.email is stored lowercase. Pre-3.0.28 this binary saved
	// the typed string verbatim; if an operator typed `Admin@x.com`,
	// the row landed mixed-case and AuthService.LoginWithUA's
	// strings.ToLower-on-typed-input pass (added v3.0.27) could
	// never match it again — login was permanently broken until the
	// row was fixed by hand. Normalising here keeps bsp in lockstep
	// with every other write path.
	newEmail = strings.ToLower(strings.TrimSpace(newEmail))
	if !validEmail(newEmail) {
		return fmt.Errorf("invalid email: %q", newEmail)
	}

	cfg := config.Load()
	owner, err := findSuperAdmin(cfg)
	if err != nil {
		return err
	}
	if strings.EqualFold(owner.email, newEmail) {
		// Defensive: if the stored row IS mixed-case (legacy state from
		// a pre-3.0.28 bsp run), still rewrite it to the lowercase form
		// so login works again. EqualFold is true here, so the
		// `nothing to do` branch is misleading without this fix.
		if owner.email != newEmail {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			db, err := database.Connect(cfg)
			if err != nil {
				return fmt.Errorf("mongo connect: %w", err)
			}
			defer database.Disconnect()
			if _, err := db.Collection(database.ColUsers).UpdateOne(ctx,
				bson.M{"_id": owner.id},
				bson.M{"$set": bson.M{"email": newEmail, "updated_at": time.Now()}},
			); err != nil {
				return fmt.Errorf("normalise email casing: %w", err)
			}
			fmt.Printf("super admin email casing normalised: %s -> %s\n", owner.email, newEmail)
			return nil
		}
		fmt.Printf("admin email already %s — nothing to do\n", newEmail)
		return nil
	}

	// Enforce the same global email-uniqueness the service layer enforces,
	// so a second vendor_owner / customer with this address can't collide.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	col := db.Collection(database.ColUsers)
	n, err := col.CountDocuments(ctx, bson.M{
		"_id":   bson.M{"$ne": owner.id},
		"email": bson.M{"$regex": "^" + regexp.QuoteMeta(newEmail) + "$", "$options": "i"},
	})
	if err != nil {
		return fmt.Errorf("uniqueness check: %w", err)
	}
	if n > 0 {
		return fmt.Errorf("another account already uses %s", newEmail)
	}

	_, err = col.UpdateOne(ctx, bson.M{"_id": owner.id}, bson.M{"$set": bson.M{
		"email":      newEmail,
		"updated_at": time.Now(),
	}})
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}

	fmt.Printf("super admin email: %s -> %s\n", owner.email, newEmail)
	return nil
}

// ---------------------------------------------------------------------------
// admin-password
// ---------------------------------------------------------------------------

func cmdAdminPassword(args []string) error {
	var newPass string
	if len(args) > 0 {
		newPass = args[0]
	} else {
		p1, err := readPassword("New super admin password: ")
		if err != nil {
			return err
		}
		p2, err := readPassword("Confirm password: ")
		if err != nil {
			return err
		}
		if p1 != p2 {
			return errors.New("passwords do not match")
		}
		newPass = p1
	}
	if len(newPass) < 8 {
		return errors.New("password must be at least 8 characters")
	}

	cfg := config.Load()
	owner, err := findSuperAdmin(cfg)
	if err != nil {
		return err
	}

	hash, err := password.Hash(newPass)
	if err != nil {
		return fmt.Errorf("hash: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	// Bumping the password also clears any outstanding password-reset token
	// and invalidates the stored refresh token so stale sessions can't
	// keep sliding their access tokens forward after a rotation.
	//
	// Side-effect recovery: if the stored email has any uppercase
	// characters, normalise it to lowercase here too. Rotating the
	// password is the natural action an operator takes when "I can't
	// log in" — silently fixing the casing in the same write means a
	// pre-3.0.28 install with a mixed-case email row (the regression
	// scenario that motivated 3.0.28) gets healed without the operator
	// even knowing why login was broken.
	set := bson.M{
		"password":           hash,
		"refresh_token":      "",
		"refresh_expires_at": nil,
		"reset_token_hash":   "",
		"reset_expires_at":   nil,
		"failed_logins":      0,
		"locked_until":       nil,
		"updated_at":         time.Now(),
	}
	normalised := strings.ToLower(strings.TrimSpace(owner.email))
	if normalised != "" && normalised != owner.email {
		set["email"] = normalised
	}
	_, err = db.Collection(database.ColUsers).UpdateOne(ctx,
		bson.M{"_id": owner.id},
		bson.M{"$set": set},
	)
	if err != nil {
		return fmt.Errorf("update: %w", err)
	}

	if _, ok := set["email"]; ok {
		fmt.Printf("super admin password rotated; email casing normalised: %s -> %s\n",
			owner.email, normalised)
	} else {
		fmt.Printf("super admin password rotated for %s\n", owner.email)
	}
	return nil
}

// ---------------------------------------------------------------------------
// domain
// ---------------------------------------------------------------------------

func cmdDomain(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: bzpanel domain <new-domain>")
	}
	newDomain := strings.TrimSpace(args[0])
	if !validDomain(newDomain) {
		return fmt.Errorf("invalid domain: %q", newDomain)
	}

	cfg := config.Load()
	oldDomain := cfg.Domain
	if oldDomain == newDomain {
		fmt.Printf("domain already %s — nothing to do\n", newDomain)
		return nil
	}

	if err := setEnvVars(envFile, map[string]string{
		"DOMAIN":        newDomain,
		"MAIL_HOSTNAME": "mail." + newDomain,
	}); err != nil {
		return fmt.Errorf("update .env: %w", err)
	}
	fmt.Printf(".env:   DOMAIN %s -> %s\n", oldDomain, newDomain)

	// Rewrite nginx vhost using the plaintext template; operators rerun
	// `bzpanel ssl` afterwards to swap to the HTTPS form. This matches the
	// install.sh flow where SSL issuance is the last step.
	if err := writeNginxPlain(newDomain, cfg.ServerIP); err != nil {
		return fmt.Errorf("rewrite nginx: %w", err)
	}
	fmt.Printf("nginx:  wrote %s (HTTP)\n", nginxSite)

	if err := run("nginx", "-t"); err != nil {
		return fmt.Errorf("nginx -t failed; leaving service untouched: %w", err)
	}
	if err := run("systemctl", "reload", "nginx"); err != nil {
		return err
	}
	if err := run("systemctl", "restart", "serverpanel"); err != nil {
		return err
	}
	fmt.Println("serverpanel: restarted")
	fmt.Printf("\nNext step: bzpanel ssl --email <admin@%s>\n", newDomain)
	return nil
}

// ---------------------------------------------------------------------------
// ssl
// ---------------------------------------------------------------------------

func cmdSSL(args []string) error {
	var email string
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--email", "-e":
			if i+1 >= len(args) {
				return errors.New("--email requires a value")
			}
			email = args[i+1]
			i++
		}
	}

	cfg := config.Load()
	domain := cfg.Domain
	if domain == "" || domain == "localhost" || domain == cfg.ServerIP {
		return fmt.Errorf("cannot issue cert for %q — set a real domain first with: bzpanel domain <fqdn>", domain)
	}

	if email == "" {
		if owner, err := findSuperAdmin(cfg); err == nil {
			email = owner.email
		}
	}
	if !validEmail(email) {
		return fmt.Errorf("certbot needs a valid contact email (got %q); pass --email <addr>", email)
	}

	// certbot --webroot hits /var/www/certbot/.well-known/acme-challenge
	// which the plain-HTTP template already exposes. The SSL rewrite below
	// keeps that alias intact for auto-renewals.
	if err := os.MkdirAll("/var/www/certbot/.well-known/acme-challenge", 0o755); err != nil {
		return fmt.Errorf("prepare webroot: %w", err)
	}

	fmt.Printf("requesting cert for %s (contact: %s)...\n", domain, email)
	// Route through agent.RunCertbot (NOT a raw certbot exec) so this shares the
	// process-wide certbot lock, transient-failure retry, AND the multi-account
	// disambiguation (`--account`) — without which a MIGRATED box that ended up
	// with two /etc/letsencrypt accounts dies with "Please choose an account".
	certCtx, certCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer certCancel()
	if res, err := agent.RunCertbot(certCtx, "certonly", "--webroot",
		"-w", "/var/www/certbot",
		"--cert-name", domain,
		"-d", domain,
		"--non-interactive", "--agree-tos",
		"-m", email,
	); err != nil {
		if res != nil && strings.TrimSpace(res.Output) != "" {
			fmt.Println(strings.TrimSpace(res.Output))
		}
		return fmt.Errorf("certbot failed: %w", err)
	}

	if err := writeNginxSSL(domain, cfg.ServerIP); err != nil {
		return fmt.Errorf("rewrite nginx: %w", err)
	}
	fmt.Printf("nginx:  wrote %s (HTTPS)\n", nginxSite)

	if err := run("nginx", "-t"); err != nil {
		return err
	}
	if err := run("systemctl", "reload", "nginx"); err != nil {
		return err
	}
	fmt.Printf("SSL live: https://%s\n", domain)
	return nil
}

// ---------------------------------------------------------------------------
// helpers — mongo
// ---------------------------------------------------------------------------

type ownerRef struct {
	id    any
	email string
}

// findSuperAdmin returns the vendor_owner account the CLI should rotate.
// Prefers the is_super_admin flag; falls back to role match. Errors when
// the panel has no owner yet (fresh DB before seed ran).
//
// Looks up the email case-insensitively because pre-3.0.28 installs may
// have a mixed-case email row (a `bsp admin-email Admin@x.com` invocation
// landed the typed string verbatim). The lookup runs by role / is_super_admin
// flags — both stable — so casing on the email field doesn't gate finding
// the row. Callers that subsequently write back use the lowercase form so
// the row self-heals.
func findSuperAdmin(cfg *config.Config) (ownerRef, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	db, err := database.Connect(cfg)
	if err != nil {
		return ownerRef{}, fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	col := db.Collection(database.ColUsers)
	var doc struct {
		ID    any    `bson:"_id"`
		Email string `bson:"email"`
	}
	err = col.FindOne(ctx, bson.M{
		"role":           constants.RoleVendorOwner,
		"is_super_admin": true,
	}).Decode(&doc)
	if errors.Is(err, mongo.ErrNoDocuments) {
		// Fallback: any vendor_owner, most recently created.
		err = col.FindOne(ctx, bson.M{"role": constants.RoleVendorOwner}).Decode(&doc)
	}
	if err != nil {
		return ownerRef{}, fmt.Errorf("no vendor_owner in %s.%s: %w", cfg.MongoDBName, database.ColUsers, err)
	}
	return ownerRef{id: doc.ID, email: doc.Email}, nil
}

// healAdminEmailCasing walks every vendor_owner row, lowercases any
// mixed-case email, and reports whether anything changed. Idempotent —
// rows that are already lowercase are untouched. Called once from
// cmdInfo so the read-only `bsp info` command also serves as a passive
// health check; running it on a broken install fixes the row and the
// operator can immediately log in.
//
// Returns the count of rows it healed and the (possibly empty) list of
// before/after pairs for the operator-facing log message.
func healAdminEmailCasing(cfg *config.Config) (int, []string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	db, err := database.Connect(cfg)
	if err != nil {
		return 0, nil, fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	col := db.Collection(database.ColUsers)
	cur, err := col.Find(ctx, bson.M{"role": constants.RoleVendorOwner})
	if err != nil {
		return 0, nil, fmt.Errorf("scan owners: %w", err)
	}
	defer cur.Close(ctx)

	type ownerDoc struct {
		ID    any    `bson:"_id"`
		Email string `bson:"email"`
	}
	healed := 0
	var changes []string
	for cur.Next(ctx) {
		var d ownerDoc
		if err := cur.Decode(&d); err != nil {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(d.Email))
		if lower == "" || lower == d.Email {
			continue
		}
		if _, err := col.UpdateOne(ctx,
			bson.M{"_id": d.ID},
			bson.M{"$set": bson.M{"email": lower, "updated_at": time.Now()}},
		); err == nil {
			healed++
			changes = append(changes, fmt.Sprintf("%s -> %s", d.Email, lower))
		}
	}
	return healed, changes, nil
}

// ---------------------------------------------------------------------------
// helpers — .env
// ---------------------------------------------------------------------------

// setEnvVars rewrites KEY=VALUE pairs in-place inside an env file, preserving
// all other lines (comments, ordering). Missing keys are appended. The file
// is written atomically via rename so a crash mid-write doesn't leave the
// panel without config on the next boot.
func setEnvVars(path string, updates map[string]string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	lines := strings.Split(string(b), "\n")
	seen := make(map[string]bool, len(updates))

	for i, line := range lines {
		trim := strings.TrimSpace(line)
		if trim == "" || strings.HasPrefix(trim, "#") {
			continue
		}
		eq := strings.IndexByte(trim, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(trim[:eq])
		if val, ok := updates[key]; ok {
			lines[i] = key + "=" + val
			seen[key] = true
		}
	}
	for k, v := range updates {
		if !seen[k] {
			lines = append(lines, k+"="+v)
		}
	}

	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------------------------------------------------------------------------
// helpers — nginx
// ---------------------------------------------------------------------------

// writeNginxPlain rewrites the vhost in HTTP-only form, matching the first
// template block in install.sh (Step 12). Used after a domain change, before
// SSL issuance.
func writeNginxPlain(domain, serverIP string) error {
	body := nginxTemplate(nginxTmplVars{
		Domain:   domain,
		ServerIP: serverIP,
		SSL:      false,
	})
	return writeFile(nginxSite, body, 0o644)
}

// writeNginxSSL rewrites the vhost in the HTTPS-enabled form emitted by
// install.sh's "SSL configured" branch. Keeps the HTTP :80 server alive for
// ACME renewals and 301s everything else to HTTPS.
func writeNginxSSL(domain, serverIP string) error {
	body := nginxTemplate(nginxTmplVars{
		Domain:   domain,
		ServerIP: serverIP,
		SSL:      true,
	})
	if err := writeFile(nginxSite, body, 0o644); err != nil {
		return err
	}
	// sites-enabled symlink is created by install.sh; recreate if missing
	// so a raw cert rotation on a hand-patched box still works.
	enabled := "/etc/nginx/sites-enabled/serverpanel"
	if _, err := os.Lstat(enabled); os.IsNotExist(err) {
		_ = os.Symlink(nginxSite, enabled)
	}
	return nil
}

type nginxTmplVars struct {
	Domain   string
	ServerIP string
	SSL      bool
}

func nginxTemplate(v nginxTmplVars) string {
	// Kept close to install.sh's emitted config so the two stay in sync.
	// The proxy_pass target (127.0.0.1:8080) and phpmyadmin snippet include
	// are intentionally identical.
	common := `
    # Let's Encrypt HTTP-01 challenge
    location ^~ /.well-known/acme-challenge/ {
        root /var/www/certbot;
        default_type "text/plain";
        allow all;
    }

    client_max_body_size 2048m;
    client_body_buffer_size 128k;
    client_body_temp_path /var/cache/nginx/client_temp 1 2;

    if ($host !~* ^(` + v.Domain + `|` + v.ServerIP + `)$) { return 404; }

    include /etc/nginx/snippets/phpmyadmin.conf;

    # Roundcube Webmail — served at /webmail/ (the panel's "Open webmail"
    # button + the /webmail/sso.php SSO login both target this path).
    location ^~ /webmail/ {
        alias /var/lib/roundcube/public_html/;
        index index.php;

        location ~ ^/webmail/(.+\.php)$ {
            alias /var/lib/roundcube/public_html/$1;
            include fastcgi_params;
            fastcgi_pass unix:/var/run/php/php8.2-fpm.sock;
            fastcgi_param SCRIPT_FILENAME /var/lib/roundcube/public_html/$1;
            fastcgi_intercept_errors on;
        }

        location ~ /\. { deny all; }
    }

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection "upgrade";
        proxy_read_timeout 300s;
        proxy_send_timeout 300s;
        proxy_request_buffering off;
    }
`
	if !v.SSL {
		return `# Managed by bzpanel — do not edit by hand; run: bzpanel domain <fqdn>
server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name ` + v.Domain + ` ` + v.ServerIP + ` _;
` + common + `}
`
	}

	return `# Managed by bzpanel — do not edit by hand; run: bzpanel ssl
server {
    listen 80 default_server;
    listen [::]:80 default_server;
    server_name ` + v.Domain + ` ` + v.ServerIP + ` _;

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/certbot;
        default_type "text/plain";
        allow all;
    }

    if ($host !~* ^(` + v.Domain + `|` + v.ServerIP + `)$) { return 404; }
    if ($host = "` + v.Domain + `") { return 301 https://` + v.Domain + `$request_uri; }

    return 200 "Betazen Server Panel\n";
    add_header Content-Type text/plain;
}

server {
    listen 443 ssl http2 default_server;
    listen [::]:443 ssl http2 default_server;
    server_name ` + v.Domain + ` ` + v.ServerIP + ` _;

    ssl_certificate /etc/letsencrypt/live/` + v.Domain + `/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/` + v.Domain + `/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ciphers HIGH:!aNULL:!MD5;
    ssl_prefer_server_ciphers on;
    ssl_session_cache shared:SSL:10m;
    ssl_session_timeout 1d;
` + common + `}
`
}

// ---------------------------------------------------------------------------
// helpers — misc
// ---------------------------------------------------------------------------

func run(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func writeFile(path, body string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

var (
	emailRe  = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)
	domainRe = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9\-]{0,61}[a-zA-Z0-9])?(\.[a-zA-Z0-9]([a-zA-Z0-9\-]{0,61}[a-zA-Z0-9])?)+$`)
)

func validEmail(s string) bool  { return emailRe.MatchString(strings.TrimSpace(s)) }
func validDomain(s string) bool { return domainRe.MatchString(strings.TrimSpace(s)) }

func prompt(msg string) string {
	fmt.Print(msg)
	r := bufio.NewReader(os.Stdin)
	line, _ := r.ReadString('\n')
	return strings.TrimSpace(line)
}

// confirm asks an interactive y/N question and returns true only on
// an explicit yes. Defaults to no when stdin isn't a TTY (scripted
// invocation) so a destructive command can't accidentally proceed in
// a non-interactive context — caller should pass --yes there.
func confirm(msg string) bool {
	if !isTTY(os.Stdin) {
		return false
	}
	a := strings.ToLower(prompt(msg + " [y/N]: "))
	return a == "y" || a == "yes"
}

func readPassword(msg string) (string, error) {
	fmt.Print(msg)
	b, err := term.ReadPassword(int(syscall.Stdin))
	fmt.Println()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// keep installDir referenced so the constant is obvious in reviews even
// though we mostly derive paths from envFile / nginxSite.
var _ = installDir

// ---------------------------------------------------------------------------
// interactive console (bsp / bzpanel with no args)
// ---------------------------------------------------------------------------

// isTTY reports whether the given file is attached to a terminal. Used
// by main() to decide between "show interactive menu" and "print usage
// and exit 1" when the binary is invoked without a subcommand. A shell
// pipeline like `echo | bzpanel` should take the usage path so scripts
// don't hang waiting for stdin.
func isTTY(f *os.File) bool {
	if f == nil {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// isHelpInvocation returns true when the user asked for help. We skip
// the root gate for help so a plain user can still discover what the
// binary does before being asked for a password.
func isHelpInvocation() bool {
	if len(os.Args) < 2 {
		return false
	}
	switch os.Args[1] {
	case "-h", "--help", "help":
		return true
	}
	return false
}

// ensureRoot re-execs the current process via `sudo` when EUID != 0.
// Lets a plain user (in the sudoers file) type `bsp` and get the
// password prompt exactly once, instead of crashing midway through an
// action with an EACCES on /opt/serverpanel/.env.
//
// On success this function does NOT return — sudo takes over stdin/
// stdout/stderr and the parent waits for it, then exits with sudo's
// exit code. When sudo is missing or the user can't escalate, we bail
// with a clear message.
func ensureRoot() {
	if os.Geteuid() == 0 {
		return
	}
	sudoPath, err := exec.LookPath("sudo")
	if err != nil {
		fmt.Fprintln(os.Stderr, "bzpanel: this command must run as root.")
		fmt.Fprintln(os.Stderr, "         Install sudo, or log in as root (e.g. `su -`) and re-run.")
		os.Exit(1)
	}
	// Forward the full argv so flags / subcommands the caller typed
	// survive the re-exec. -E preserves important env (PATH etc.),
	// which matters because Go binaries in /usr/local/bin rely on it.
	forwarded := append([]string{"-E", os.Args[0]}, os.Args[1:]...)
	cmd := exec.Command(sudoPath, forwarded...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		// cmd.Run already printed sudo's own error (auth failure, etc.)
		// to stderr, so we just mirror the exit code.
		if exitErr, ok := err.(*exec.ExitError); ok {
			os.Exit(exitErr.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "bzpanel: sudo re-exec failed: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}

// interactiveMenu is the SSH-facing admin console the user sees when
// they type `bsp` (or `bzpanel` with no args). Each menu choice calls
// one of the existing subcommand functions so the console and the
// scripted form stay in lockstep — no drift between "bsp" menu item 1
// and "bzpanel admin-email".
//
// Loops until the user picks Exit or hits ^D/^C. Individual action
// failures are printed and the menu redraws rather than aborting, so a
// typo in an email doesn't kick the operator back to the shell.
func interactiveMenu() error {
	// Idempotent self-heal on first paint — lowercases any mixed-case
	// admin email row left over from a pre-3.0.28 bsp run. Silent on a
	// healthy install; reports inline when it actually fixed anything
	// so the operator sees why login was failing and that it's fixed.
	if cfg := config.Load(); cfg != nil {
		if healed, changes, err := healAdminEmailCasing(cfg); err == nil && healed > 0 {
			fmt.Println()
			fmt.Println("Auto-fix: normalised mixed-case admin email row(s) — login will work now:")
			for _, c := range changes {
				fmt.Println("  •", c)
			}
			fmt.Println()
		}
	}
	for {
		printBanner()
		fmt.Println()
		fmt.Println("  1) Update root admin email")
		fmt.Println("  2) Update root admin password")
		fmt.Println("  3) Set/update panel URL + activate SSL")
		fmt.Println("  4) Renew / update SSL")
		fmt.Println("  5) Customer support (coming soon)")
		fmt.Println("  6) Show panel info")
		fmt.Println("  7) Restart panel service")
		fmt.Println("  8) Deploy latest from GitHub (git pull + rebuild + restart)")
		fmt.Println("  9) Rebuild from on-disk source (no git pull)")
		fmt.Println(" 10) Heal DNS — backfill A/CNAME for orphan subdomains")
		fmt.Println(" 11) Heal Mail — dedupe dovecot/postfix mailbox files")
		fmt.Println(" 12) Mail SSL — issue LE cert for mail.<domain> + SNI wire-up")
		fmt.Println(" 13) Heal www — fix nginx server_name + reissue cert with www+cname SAN")
		fmt.Println("  0) Exit")
		fmt.Println()
		choice := prompt("Select [0-13]: ")
		fmt.Println()

		var actionErr error
		switch choice {
		case "0", "q", "quit", "exit", "":
			fmt.Println("Bye.")
			return nil
		case "1":
			actionErr = cmdAdminEmail(nil)
		case "2":
			actionErr = cmdAdminPassword(nil)
		case "3":
			actionErr = menuSetDomainAndSSL()
		case "4":
			actionErr = menuRenewSSL()
		case "5":
			fmt.Println("Customer support is coming soon. For now, email support@betazeninfotech.com.")
		case "6":
			actionErr = cmdInfo()
		case "7":
			actionErr = run("systemctl", "restart", "serverpanel")
			if actionErr == nil {
				fmt.Println("serverpanel: restarted")
			}
		case "8":
			actionErr = cmdDeploy()
		case "9":
			actionErr = cmdRebuild()
		case "10":
			actionErr = cmdHealDNS()
		case "11":
			actionErr = cmdHealMail()
		case "12":
			d := prompt("Domain (without 'mail.' prefix; e.g. iaj.cx): ")
			d = strings.TrimSpace(d)
			if d == "" {
				fmt.Println("cancelled")
				break
			}
			actionErr = cmdMailSSL([]string{d})
		case "13":
			actionErr = cmdHealWWW()
		default:
			fmt.Printf("Unknown choice %q — please pick 0-13.\n", choice)
		}

		if actionErr != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", actionErr)
		}

		fmt.Println()
		if strings.ToLower(prompt("Return to menu? [Y/n]: ")) == "n" {
			return nil
		}
	}
}

// printBanner renders the console header — panel name, version,
// current domain, admin email, and systemd status. Cheap to compute
// (one mongo lookup) and gives the operator an at-a-glance sanity
// check before they pick an action.
func printBanner() {
	cfg := config.Load()
	fmt.Println()
	fmt.Println("═══════════════════════════════════════════════════════════")
	fmt.Printf("  Betazen Server Panel — Admin Console  (%s)\n", version.Number())
	fmt.Println("───────────────────────────────────────────────────────────")

	scheme := "http://"
	if _, err := os.Stat(fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", cfg.Domain)); err == nil {
		scheme = "https://"
	}
	fmt.Printf("  Panel URL : %s%s\n", scheme, cfg.Domain)
	fmt.Printf("  Server IP : %s\n", cfg.ServerIP)

	if owner, err := findSuperAdmin(cfg); err == nil {
		fmt.Printf("  Admin     : %s\n", owner.email)
	} else {
		fmt.Printf("  Admin     : (lookup failed)\n")
	}

	// Trim the trailing newline from `systemctl is-active` so it sits
	// cleanly on the same line as the label.
	state := "unknown"
	if out, err := exec.Command("systemctl", "is-active", "serverpanel").Output(); err == nil {
		state = strings.TrimSpace(string(out))
	}
	fmt.Printf("  Service   : %s\n", state)
	fmt.Println("═══════════════════════════════════════════════════════════")
}

// menuSetDomainAndSSL is the combined "change panel URL + issue SSL"
// flow from the console's option 3. We chain cmdDomain → cmdSSL so
// the operator doesn't have to remember the two-step sequence, and
// SSL is made optional (some operators want to stage the cert later
// once DNS propagates).
func menuSetDomainAndSSL() error {
	newDomain := prompt("New panel domain (FQDN, e.g. panel.example.com): ")
	if newDomain == "" {
		return errors.New("domain is required")
	}
	if err := cmdDomain([]string{newDomain}); err != nil {
		return err
	}

	fmt.Println()
	if strings.ToLower(prompt("Issue / renew SSL for this domain now? [Y/n]: ")) == "n" {
		fmt.Println("Skipped SSL issuance. Run option 4 later when you're ready.")
		return nil
	}
	email := prompt("ACME contact email (leave blank to use the super admin email): ")
	var args []string
	if email != "" {
		args = []string{"--email", email}
	}
	return cmdSSL(args)
}

// menuRenewSSL is the console's option 4 — just cmdSSL with an
// optional contact-email override. Idempotent: certbot no-ops when
// the existing cert is still fresh.
func menuRenewSSL() error {
	email := prompt("ACME contact email (leave blank to use the super admin email): ")
	var args []string
	if email != "" {
		args = []string{"--email", email}
	}
	return cmdSSL(args)
}

// ---------------------------------------------------------------------------
// mongo-bootstrap — one-shot escalation of the panel's mongo user
// ---------------------------------------------------------------------------

// cmdMongoBootstrap fixes the "not authorized to execute command
// createUser" error operators see when clicking Create Database with
// type=MongoDB. The default panel install runs mongo with
// `authorization: enabled` and creates a `serverpanel` user scoped
// only to the `serverpanel` database — that user can't issue
// createUser on `betazeninfotech_<name>`, so every MongoDB-create
// click 500's. The transfer pipeline hits the same wall when it
// tries to recreate users / dump arbitrary DBs on the destination.
//
// The fix is a one-shot bootstrap: stop mongod, briefly run it
// without auth so the localhost-bypass-via-config approach lets us
// in, grant the panel's mongo user the `root` role, then re-enable
// auth and restart. After this runs once, every subsequent
// CreateMongoDatabase / CreateMongoUser / RemoteMongoDump auth
// against the same MONGO_URI but with cross-DB privileges, so the
// WHM Database page works without further intervention.
//
// Idempotent: re-running on an already-rooted user is a no-op
// (grantRolesToUser doesn't error when the role is already there).
//
// Safe-by-default: the auth-disabled window is gated by mongo's
// own bindIp (typically 127.0.0.1 in the install.sh template), so
// the LAN can't reach mongo while we're in the open phase. When
// bindIp is wider, this command refuses to run and prints a clear
// error — operator can either narrow bindIp or do the grant by hand.
func cmdMongoBootstrap() error {
	const conf = "/etc/mongod.conf"
	const backup = "/etc/mongod.conf.bz-mongo-bootstrap.bak"

	envMap, err := readEnv(envFile)
	if err != nil {
		return fmt.Errorf("read %s: %w", envFile, err)
	}
	uri := envMap["MONGO_URI"]
	if uri == "" {
		uri = envMap["MONGODB_URI"]
	}
	if uri == "" {
		return errors.New("MONGO_URI not set in /opt/serverpanel/.env — install seems incomplete")
	}
	panelUser := mongoUserFromURI(uri)
	if panelUser == "" {
		return fmt.Errorf("could not parse panel mongo user from MONGO_URI")
	}
	fmt.Printf("→ panel mongo user is %q; will be promoted to `root` role on admin\n", panelUser)

	confBytes, err := os.ReadFile(conf)
	if err != nil {
		return fmt.Errorf("read %s: %w", conf, err)
	}
	if !mongoBindIsLocalhostOnly(string(confBytes)) {
		return fmt.Errorf("aborting: mongod is configured to listen on a non-localhost address. " +
			"Run this command only when bindIp is 127.0.0.1 (default install). " +
			"Or perform the grant manually with an admin-credentialed mongosh session")
	}

	if !confirm(fmt.Sprintf(
		"This will briefly restart mongod with authorization disabled, grant %q the `root` role, then re-enable auth.\n"+
			"Mongo will be unreachable for a few seconds. Proceed?",
		panelUser)) {
		return errors.New("aborted by operator")
	}

	// 1. Backup mongod.conf so failures are recoverable.
	if err := os.WriteFile(backup, confBytes, 0644); err != nil {
		return fmt.Errorf("backup mongod.conf: %w", err)
	}
	fmt.Println("→ backed up mongod.conf to", backup)

	// 2. Comment out the authorization line.
	patched := commentMongoAuthorization(string(confBytes))
	if err := os.WriteFile(conf, []byte(patched), 0644); err != nil {
		return fmt.Errorf("write mongod.conf: %w", err)
	}

	// Defer guaranteed restoration so a panic / Ctrl-C can't leave
	// the box with auth disabled.
	restoreAndRestart := func() {
		_ = os.WriteFile(conf, confBytes, 0644)
		_ = run("systemctl", "restart", "mongod")
		// Wait briefly for mongo to start back up.
		time.Sleep(2 * time.Second)
	}

	// 3. Restart mongod (now without auth).
	fmt.Println("→ restarting mongod with authorization disabled...")
	if err := run("systemctl", "restart", "mongod"); err != nil {
		restoreAndRestart()
		return fmt.Errorf("systemctl restart mongod: %w", err)
	}
	if err := waitForMongo(15 * time.Second); err != nil {
		restoreAndRestart()
		return fmt.Errorf("mongod did not come up cleanly after restart: %w", err)
	}

	// 4. Grant root via no-auth mongosh on localhost.
	fmt.Printf("→ granting `root` role to %q...\n", panelUser)
	js := fmt.Sprintf(
		`try { db.getSiblingDB("admin").grantRolesToUser(%q, ["root"]); print("granted"); } `+
			`catch (e) { print("ERR " + e.message); throw e; }`,
		panelUser)
	if err := run("mongosh", "--quiet", "127.0.0.1:27017/admin", "--eval", js); err != nil {
		restoreAndRestart()
		return fmt.Errorf("grant root role: %w", err)
	}

	// 5. Restore mongod.conf and restart with auth.
	fmt.Println("→ restoring mongod.conf and restarting with authorization re-enabled...")
	restoreAndRestart()
	if err := os.Remove(backup); err == nil {
		fmt.Println("→ removed backup", backup)
	}

	// 6. Verify the panel can now createUser cross-DB. Test with a
	// throwaway DB that we drop right after.
	probeDB := "bzpanel_mongo_bootstrap_probe"
	probeUser := "bzpanel_probe_user"
	probeJS := fmt.Sprintf(
		`db.getSiblingDB(%q).createUser({user:%q,pwd:"x",roles:[{role:"readWrite",db:%q}]}); `+
			`db.getSiblingDB(%q).dropUser(%q); `+
			`db.getSiblingDB(%q).dropDatabase(); `+
			`print("ok");`,
		probeDB, probeUser, probeDB,
		probeDB, probeUser,
		probeDB)
	if err := run("mongosh", "--quiet", uri, "--eval", probeJS); err != nil {
		return fmt.Errorf("post-bootstrap verification failed: %w (the grant may not have applied; check mongod logs)", err)
	}

	fmt.Println()
	fmt.Println("✓ mongo bootstrap complete. The panel can now create MongoDB databases.")
	fmt.Println("  Try Create Database (type=MongoDB) again from the WHM Databases page.")
	return nil
}

// ---------------------------------------------------------------------------
// rebuild + deploy — make "ship the latest source to this VPS" a one-liner
// ---------------------------------------------------------------------------
//
// Motivation: the GitHub auto-deploy workflow points at a stale VPS_HOST
// secret on most installs, so `git push` to main does NOT actually update
// any production / testing VPS the user owns. Pre-3.0.29 the only path
// to ship a fix was:
//
//   ssh root@vps
//   cd /opt/serverpanel && git pull
//   cd backend && /opt/go/<ver>/bin/go build -o ../bin/server ./cmd/server
//   cd backend && /opt/go/<ver>/bin/go build -o ../bin/bzpanel ./cmd/bzpanel
//   cd backend && /opt/go/<ver>/bin/go build -o ../bin/agent ./cmd/agent
//   cd backend && /opt/go/<ver>/bin/go build -o ../bin/seed ./cmd/seed
//   systemctl restart serverpanel
//
// — six commands, plus the user has to know the version-specific Go path
// (install.sh writes /opt/go/<GO_VERSION>/bin/go, not /opt/go/bin/go).
// The user spent multiple sessions chasing "bsp doesn't work" on a
// stale binary and never realised the running version was four releases
// behind. So we collapse the whole loop into `bzpanel deploy`.

const sourceDir = "/opt/serverpanel"

// findGoBin locates the Go compiler shipped by install.sh. Tries the
// canonical install.sh paths first, then falls back to PATH lookup so
// hand-installed Go binaries still work. Returns "" when nothing
// resolves; callers print a usable error.
func findGoBin() string {
	candidates := []string{
		"/opt/go/1.23/bin/go", // current install.sh default
		"/opt/go/1.22/bin/go", // previous stable
		"/opt/go/1.21/bin/go",
		"/opt/go/bin/go", // hypothetical stable symlink (3.0.29 install.sh adds this)
		"/usr/local/go/bin/go",
		"/usr/local/bin/go",
	}
	for _, p := range candidates {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			return p
		}
	}
	if p, err := exec.LookPath("go"); err == nil {
		return p
	}
	return ""
}

// goBuildEnv returns the environment for a `go build` invocation, hardened so
// the build works regardless of how bzpanel was launched.
//
// Why this exists: `bzpanel deploy` / `rebuild` run fine from an interactive
// SSH shell because that shell exports HOME/PATH, so the Go toolchain derives
// GOPATH ($HOME/go) and finds the module cache. But the panel's own
// **"Update Panel"** self-update runs the SAME build from inside the
// serverpanel systemd service — a root process with a stripped environment
// that has no usable HOME. Go's os.UserHomeDir() on Unix reads ONLY $HOME
// (unlike Node's os.homedir(), which falls back to getpwuid — that's why the
// frontend npm/turbo step succeeds while `go build` dies). With HOME absent Go
// can't derive GOPATH and aborts with:
//
//	go: module cache not found: neither GOMODCACHE nor GOPATH is set
//
// The root cause is purely the missing HOME, so we fix exactly that: resolve a
// real home (env → passwd db → /root) and set HOME, plus a sane PATH so the
// linker / git the compiler shells out to resolve under a stripped env. We
// deliberately do NOT force GOPATH/GOMODCACHE/GOCACHE — once HOME is set Go
// derives them itself AND still honours any `go env -w` relocation (that config
// lives in $HOME/.config/go/env, not the environment, and an explicit env var
// would silently override an operator's relocated module cache). Overridden
// keys are filtered out of the inherited slice first so there's exactly one of
// each — glibc getenv returns the FIRST match, so appending an override after
// an empty inherited value would not take effect.
func goBuildEnv(goBin string, extra ...string) []string {
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" || home == "/" {
		if u, err := user.Current(); err == nil && strings.TrimSpace(u.HomeDir) != "" {
			home = strings.TrimSpace(u.HomeDir)
		}
	}
	if home == "" || home == "/" {
		home = "/root"
	}

	// Ensure the go toolchain dir + standard system bins are on PATH so the
	// linker and the git the compiler shells out to resolve under a stripped
	// systemd env. Keep any inherited PATH after our prepends.
	pathParts := []string{filepath.Dir(goBin), "/usr/local/sbin", "/usr/local/bin", "/usr/sbin", "/usr/bin", "/sbin", "/bin"}
	if p := strings.TrimSpace(os.Getenv("PATH")); p != "" {
		pathParts = append(pathParts, p)
	}

	override := map[string]string{
		"HOME": home,
		"PATH": strings.Join(pathParts, ":"),
	}
	for _, kv := range extra {
		if i := strings.IndexByte(kv, '='); i > 0 {
			override[kv[:i]] = kv[i+1:]
		}
	}

	env := make([]string, 0, len(os.Environ())+len(override))
	for _, kv := range os.Environ() {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, dup := override[key]; dup {
			continue // replaced below so there's exactly one entry per key
		}
		env = append(env, kv)
	}
	for k, v := range override {
		env = append(env, k+"="+v)
	}
	return env
}

// cmdRebuild rebuilds every binary the panel ships (server, agent,
// bzpanel, seed) AND the frontend SPA bundles from the source tree at
// /opt/serverpanel and restarts the systemd unit. Idempotent — safe to
// run on a tree that's already up to date; both the Go build cache and
// turbo's pipeline cache short-circuit anything unchanged.
//
// Pre-3.1.35 the frontend step was missing — every Go-only patch
// rebuilt fine but a deploy that bumped a frontend dep (e.g. v3.1.34's
// vite-plugin-pwa addition) failed with "Cannot find package X" because
// node_modules/ on the VPS still pointed at the previous lockfile's
// closure. Now the frontend rebuild runs first so a stale node_modules
// is healed before the Go binaries even start (and Go is the cheap
// part of this flow — running it last means an npm failure aborts
// before we overwrite a working bzpanel binary).
func cmdRebuild() error {
	goBin := findGoBin()
	if goBin == "" {
		return errors.New("go: not found. install.sh writes Go to /opt/go/<version>/bin/go — set up a stable symlink or install Go in PATH")
	}
	fmt.Printf("→ using go: %s\n", goBin)

	// Frontend rebuild — `npm install` first to reconcile node_modules
	// with the committed package-lock.json (cheap when nothing changed
	// thanks to npm's content-addressed cache + --prefer-offline), then
	// `npx turbo build` to emit dist/ for both SPAs. We let any ENOENT
	// on the frontend dir be a soft-skip — a slim-mode install that
	// only ships compiled binaries (e.g. a future Docker variant) is
	// still a valid topology.
	frontendDir := filepath.Join(sourceDir, "frontend")
	if _, statErr := os.Stat(frontendDir); statErr == nil {
		if _, lookErr := exec.LookPath("npm"); lookErr != nil {
			return errors.New("npm: not found in PATH — install Node 18+ via install.sh or set up a stable npm symlink")
		}
		fmt.Println("→ npm install (frontend) ...")
		ci := exec.Command("npm", "install", "--no-audit", "--no-fund", "--prefer-offline")
		ci.Dir = frontendDir
		ci.Stdout = os.Stdout
		ci.Stderr = os.Stderr
		if err := ci.Run(); err != nil {
			return fmt.Errorf("npm install in %s: %w", frontendDir, err)
		}
		fmt.Println("→ frontend build (turbo) ...")
		// `npm exec` over `npx` so we use the workspace-resolved turbo
		// binary instead of pulling a transient one off the registry.
		bld := exec.Command("npx", "--yes", "turbo", "build")
		bld.Dir = frontendDir
		bld.Stdout = os.Stdout
		bld.Stderr = os.Stderr
		if err := bld.Run(); err != nil {
			return fmt.Errorf("turbo build in %s: %w", frontendDir, err)
		}
		fmt.Println("✓ frontend bundles refreshed")
	} else {
		fmt.Println("→ no frontend/ directory — skipping SPA build")
	}

	backend := filepath.Join(sourceDir, "backend")
	binDir := filepath.Join(sourceDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", binDir, err)
	}

	// Build each cmd/<name> in turn. Order matters: bzpanel last so the
	// running CLI rebuilds itself with the freshest commit it just
	// pulled — earlier failures abort before bzpanel is overwritten.
	targets := []struct {
		bin string
		pkg string
	}{
		{"server", "./cmd/server"},
		{"agent", "./cmd/agent"},
		{"seed", "./cmd/seed"},
		{"bzpanel", "./cmd/bzpanel"},
	}
	for _, t := range targets {
		out := filepath.Join(binDir, t.bin)
		fmt.Printf("→ building %s ... ", t.bin)
		c := exec.Command(goBin, "build", "-ldflags=-s -w", "-o", out, t.pkg)
		c.Dir = backend
		c.Env = goBuildEnv(goBin, "CGO_ENABLED=0")
		c.Stdout = os.Stdout
		c.Stderr = os.Stderr
		if err := c.Run(); err != nil {
			return fmt.Errorf("build %s: %w", t.bin, err)
		}
		fmt.Println("ok")
	}

	fmt.Println("→ restarting serverpanel ...")
	if err := run("systemctl", "restart", "serverpanel"); err != nil {
		return fmt.Errorf("restart: %w", err)
	}

	// Refresh the dovecot sieve hook conf so any post-3.1.62 template
	// changes (notably the `sieve_plugins = sieve_extprograms` line
	// shipped in 3.1.62 that lets vnd.dovecot.pipe load and inbound
	// mail compile cleanly) roll out on every `bzpanel deploy` /
	// `bzpanel rebuild`. Pre-3.1.67 the rewrite only fired from
	// CreateMailbox's goroutine and the transfer rehydrate, so an
	// install upgraded without subsequently creating a fresh mailbox
	// kept its stale conf forever — operator had to know to run
	// `bzpanel heal-after-transfer` or hand-edit the file. Now every
	// upgrade path closes the gap automatically. Idempotent
	// (writeFileSecure atomic-renames the conf), best-effort (failures
	// are logged but don't fail the rebuild — a webhook-helper hiccup
	// shouldn't block the operator's deploy of the actual app).
	fmt.Println("→ refreshing dovecot sieve hook ...")
	if _, err := agent.EnsureMailHookInstalled(context.Background(), ""); err != nil {
		fmt.Printf("  ! sieve hook refresh: %v (mail will still deliver; run `bzpanel heal-after-transfer` to retry)\n", err)
	} else {
		fmt.Println("  ok")
	}

	// Mail Suite lives in the same repo but runs as a separate service; refresh
	// it too so a single `bzpanel deploy` ships BOTH the panel and the Mail
	// Suite (webmail + its backend). Best-effort — a Mail Suite build hiccup
	// must never fail the panel deploy; its previous build keeps serving.
	fmt.Println("→ refreshing mail-suite (if installed) ...")
	if err := rebuildMailSuite(goBin); err != nil {
		fmt.Printf("  ! mail-suite refresh failed: %v\n"+
			"     (its previous build keeps running; fix + re-run `bzpanel deploy`)\n", err)
	}

	// Brief settle so a follow-up `bzpanel info` reads the new version.
	time.Sleep(1 * time.Second)
	fmt.Println("✓ rebuild complete")
	return nil
}

// rebuildMailSuite refreshes the Mail Suite deployment (backend binary +
// webmail SPA) from the freshly-pulled source and restarts its service, so one
// `bzpanel deploy` ships both the panel and the Mail Suite. No-op when Mail
// Suite isn't installed on this box. Both artifacts are built BEFORE anything
// live is swapped, so a build failure leaves the running Mail Suite completely
// untouched (it never ships a half-updated / stale-webmail state).
func rebuildMailSuite(goBin string) error {
	const installDir = "/opt/mail-suite"
	liveBin := filepath.Join(installDir, "mail-suite")
	if _, err := os.Stat(installDir); err != nil {
		fmt.Println("  mail-suite not installed — skipping")
		return nil
	}
	msSrc := filepath.Join(sourceDir, "mail-suite")
	beDir := filepath.Join(msSrc, "backend")
	feDir := filepath.Join(msSrc, "webmail")
	if _, err := os.Stat(beDir); err != nil {
		fmt.Println("  mail-suite source not in this checkout — skipping")
		return nil
	}

	// 1. webmail build (npm install + build) in the repo dir. Fatal to this
	//    step — shipping a new backend with a stale webmail hides new UI.
	if _, err := exec.LookPath("npm"); err != nil {
		return errors.New("npm not found in PATH")
	}
	fmt.Println("  → webmail: npm install ...")
	if err := runIn(feDir, "npm", "install", "--no-audit", "--no-fund", "--prefer-offline"); err != nil {
		return fmt.Errorf("webmail npm install: %w", err)
	}
	fmt.Println("  → webmail: build ...")
	if err := runIn(feDir, "npm", "run", "build"); err != nil {
		return fmt.Errorf("webmail build: %w", err)
	}

	// 2. backend build → a .new sidecar so the live binary is only replaced
	//    once we know both artifacts are good.
	fmt.Println("  → backend: build ...")
	newBin := liveBin + ".new"
	bc := exec.Command(goBin, "build", "-ldflags=-s -w", "-o", newBin, "./cmd/server")
	bc.Dir = beDir
	bc.Env = goBuildEnv(goBin, "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
	bc.Stdout = os.Stdout
	bc.Stderr = os.Stderr
	if err := bc.Run(); err != nil {
		_ = os.Remove(newBin)
		return fmt.Errorf("backend build: %w", err)
	}

	// 3. Both built OK — swap in the binary + webmail dist, then restart.
	if err := os.Rename(newBin, liveBin); err != nil {
		_ = os.Remove(newBin)
		return fmt.Errorf("install binary: %w", err)
	}
	_ = os.Chmod(liveBin, 0o755)
	webDst := filepath.Join(installDir, "webmail")
	_ = os.RemoveAll(filepath.Join(webDst, "assets")) // drop stale hashed assets
	if err := os.MkdirAll(webDst, 0o755); err != nil {
		return fmt.Errorf("mkdir webmail: %w", err)
	}
	if err := runIn(msSrc, "cp", "-r", filepath.Join(feDir, "dist")+"/.", webDst+"/"); err != nil {
		return fmt.Errorf("copy webmail dist: %w", err)
	}
	fmt.Println("  → restarting mail-suite ...")
	if err := run("systemctl", "restart", "mail-suite"); err != nil {
		return fmt.Errorf("restart mail-suite: %w", err)
	}
	fmt.Println("✓ mail-suite refreshed")
	return nil
}

// cmdDeploy is the one-stop "ship the latest GitHub commit to this VPS"
// flow. Runs `git fetch --all` + `git reset --hard origin/<current-branch>`
// against /opt/serverpanel so a hand-edited tree resyncs cleanly, then
// chains into cmdRebuild. Reset rather than pull so a divergent local
// branch (a hotfix the operator made on the box that's already on
// GitHub) doesn't dead-stop with a merge prompt.
//
// We DO take a snapshot first via `git stash --include-untracked` so an
// operator who hand-edited a config file doesn't silently lose it.
// Stash entry is left in place — they can `git stash pop` if they need
// the changes back.
func cmdDeploy() error {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		return errors.New("git: not found in PATH")
	}

	// Resolve the current branch so we reset to origin/<branch>, not
	// hardcode origin/main. install.sh checks out main but a few
	// operators run an environment-specific branch.
	branchOut, err := exec.Command(gitBin, "-C", sourceDir, "rev-parse", "--abbrev-ref", "HEAD").Output()
	if err != nil {
		return fmt.Errorf("read current branch: %w", err)
	}
	branch := strings.TrimSpace(string(branchOut))
	if branch == "" || branch == "HEAD" {
		branch = "main"
	}
	fmt.Printf("→ deploying %s\n", branch)

	// Snapshot any local edits before we hard-reset.
	stash := exec.Command(gitBin, "-C", sourceDir, "stash", "push",
		"--include-untracked", "-m", "bzpanel-deploy-"+time.Now().UTC().Format("20060102-150405"))
	stashOut, _ := stash.CombinedOutput()
	if msg := strings.TrimSpace(string(stashOut)); msg != "" && !strings.Contains(msg, "No local changes") {
		fmt.Println("→ stashed local edits:", msg)
		fmt.Println("  recover with: git -C " + sourceDir + " stash pop")
	}

	fmt.Println("→ git fetch --all ...")
	if err := runIn(sourceDir, gitBin, "fetch", "--all", "--prune"); err != nil {
		return fmt.Errorf("git fetch: %w", err)
	}
	fmt.Printf("→ git reset --hard origin/%s ...\n", branch)
	if err := runIn(sourceDir, gitBin, "reset", "--hard", "origin/"+branch); err != nil {
		return fmt.Errorf("git reset: %w", err)
	}

	// Chain into rebuild for the rest of the flow.
	return cmdRebuild()
}

// runIn is run() with a working-directory override. Kept local instead
// of expanding the existing run() signature so the existing call sites
// don't need touching.
func runIn(dir, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Dir = dir
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}

// ---------------------------------------------------------------------------
// heal-dns — backfill A + www CNAME for orphan subdomain rows
// ---------------------------------------------------------------------------
//
// Scenario this fixes: an operator created subdomains with a pre-3.0.24
// build of the panel. findParentDomain queried `domains` (greedy match
// on subdomain rows) instead of `dns_zones` (only real DNS authorities),
// so the AddRecord call landed in a non-existent zone and silently
// failed. The `domains` row was inserted anyway because Domain.Create
// treated the AddRecord error as a stderr-only warning (3.0.30 fixes
// that path too).
//
// Net effect: subdomain rows in `domains` for which no A record exists
// in the parent's `dns_zone`. The site looks created in the panel UI
// but DNS resolution fails — bulk-SSL-issue then fails too because
// certbot's HTTP-01 challenge can't reach the host.
//
// heal-dns walks every domain row, computes the correct parent zone via
// the SAME parentZoneOf-style longest-suffix walk the runtime now uses,
// checks whether an A record + www CNAME live at the right relative
// name, and inserts them when missing. Idempotent — already-correct
// records are left alone. Reports `fixed N / total M` so the operator
// sees the scope.
//
// Apex domains (no parent zone in dns_zones) are skipped — those need
// CreateZone, which is a different flow and outside heal-dns's scope.

type zoneInfo struct {
	id       primitive.ObjectID
	serverIP string
}

func cmdHealDNS() error {
	cfg := config.Load()
	if cfg.ServerIP == "" {
		return errors.New("ServerIP not configured in /opt/serverpanel/.env — heal-dns needs it for the A record value")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	// Cache every dns_zone keyed by domain so the longest-suffix walk
	// below is cheap regardless of zone count.
	zonesByDomain := map[string]zoneInfo{}
	zCur, err := db.Collection("dns_zones").Find(ctx, bson.M{})
	if err != nil {
		return fmt.Errorf("read dns_zones: %w", err)
	}
	for zCur.Next(ctx) {
		var z struct {
			ID       primitive.ObjectID `bson:"_id"`
			Domain   string             `bson:"domain"`
			ServerIP string             `bson:"server_ip"`
		}
		if err := zCur.Decode(&z); err == nil {
			ip := z.ServerIP
			if ip == "" {
				ip = cfg.ServerIP
			}
			zonesByDomain[z.Domain] = zoneInfo{id: z.ID, serverIP: ip}
		}
	}
	zCur.Close(ctx)
	fmt.Printf("→ %d dns zones loaded\n", len(zonesByDomain))

	// Stale-zone prune pass — runs FIRST so the A/CNAME backfill loop
	// below walks against the cleaned-up zonesByDomain. Without this
	// ordering, a stale orphan in zonesByDomain would still hijack the
	// apex-wins lookup for any domain whose label happens to match the
	// stale row exactly (rare but real).
	type stalePrune struct {
		domain      string
		recsRemoved int64
	}
	var stale []stalePrune
	zonesCol := db.Collection("dns_zones")
	for domain, info := range zonesByDomain {
		out, runErr := exec.Command("pdnsutil", "list-zone", domain).CombinedOutput()
		pdnsHasZone := runErr == nil && !strings.Contains(string(out), "Zone '")
		if pdnsHasZone {
			continue
		}
		res, _ := db.Collection("dns_records").DeleteMany(ctx, bson.M{"zone_id": info.id})
		recsRemoved := int64(0)
		if res != nil {
			recsRemoved = res.DeletedCount
		}
		zonesCol.DeleteOne(ctx, bson.M{"_id": info.id})
		delete(zonesByDomain, domain)
		stale = append(stale, stalePrune{domain: domain, recsRemoved: recsRemoved})
		fmt.Printf("  - pruned stale dns_zone %q (no pdns SOA; %d orphan records cleaned)\n", domain, recsRemoved)
	}

	dCur, err := db.Collection("domains").Find(ctx, bson.M{})
	if err != nil {
		return fmt.Errorf("read domains: %w", err)
	}
	defer dCur.Close(ctx)

	var (
		total, withParent, healedA, healedWWW, alreadyOK, skippedApex int
		failures                                                                   []string
	)
	for dCur.Next(ctx) {
		var d struct {
			Domain string `bson:"domain"`
		}
		if err := dCur.Decode(&d); err != nil {
			continue
		}
		total++
		labels := strings.Split(d.Domain, ".")
		if len(labels) < 3 {
			// Apex (≤ 2 labels) — out of scope.
			skippedApex++
			continue
		}

		// Walk shortest-suffix-first (apex-wins) — matches the
		// 3.0.31 parentZoneOf rule. Stepping over stale subdomain
		// dns_zones rows is the whole point of this command.
		var parent string
		var subPart string
		var z zoneInfo
		for i := len(labels) - 2; i >= 1; i-- {
			cand := strings.Join(labels[i:], ".")
			if zi, ok := zonesByDomain[cand]; ok {
				parent = cand
				subPart = strings.Join(labels[:i], ".")
				z = zi
				break
			}
		}
		if parent == "" {
			skippedApex++
			continue
		}
		withParent++

		// A record check
		recCol := db.Collection("dns_records")
		aCount, _ := recCol.CountDocuments(ctx, bson.M{
			"zone_id": z.id, "type": "A", "name": subPart,
		})
		if aCount == 0 {
			now := time.Now()
			if _, err := recCol.InsertOne(ctx, bson.M{
				"zone_id":    z.id,
				"type":       "A",
				"name":       subPart,
				"value":      z.serverIP,
				"ttl":        3600,
				"created_at": now,
				"updated_at": now,
			}); err == nil {
				if e := exec.Command("pdnsutil", "replace-rrset", parent, subPart, "A", "3600", z.serverIP).Run(); e == nil {
					healedA++
					fmt.Printf("  + A %s.%s → %s\n", subPart, parent, z.serverIP)
				} else {
					failures = append(failures, fmt.Sprintf("%s: pdnsutil replace-rrset %s A failed: %v", d.Domain, subPart, e))
				}
			} else {
				failures = append(failures, fmt.Sprintf("%s: insert A: %v", d.Domain, err))
			}
		}

		// www CNAME check
		wwwName := "www." + subPart
		cCount, _ := recCol.CountDocuments(ctx, bson.M{
			"zone_id": z.id, "type": "CNAME", "name": wwwName,
		})
		if cCount == 0 {
			now := time.Now()
			cnameTarget := d.Domain + "."
			if _, err := recCol.InsertOne(ctx, bson.M{
				"zone_id":    z.id,
				"type":       "CNAME",
				"name":       wwwName,
				"value":      cnameTarget,
				"ttl":        3600,
				"created_at": now,
				"updated_at": now,
			}); err == nil {
				if e := exec.Command("pdnsutil", "replace-rrset", parent, wwwName, "CNAME", "3600", cnameTarget).Run(); e == nil {
					healedWWW++
					fmt.Printf("  + CNAME %s.%s → %s\n", wwwName, parent, cnameTarget)
				} else {
					failures = append(failures, fmt.Sprintf("%s: pdnsutil replace-rrset www CNAME failed: %v", d.Domain, e))
				}
			} else {
				failures = append(failures, fmt.Sprintf("%s: insert CNAME: %v", d.Domain, err))
			}
		}

		// v3.1.296: the `cname.<sub>` flat alias is no longer backfilled — the
		// cname.<domain> feature was removed end-to-end (no path creates it).
		// Any legacy cname record already in the zone is left untouched;
		// Domain.Delete still sweeps it on removal.
		if aCount > 0 && cCount > 0 {
			alreadyOK++
		}
	}

	// (stale-zone prune ran BEFORE the heal loop — see top of function)

	// Reload pdns once at the end so the live answer set picks up every
	// rrset we just wrote in one shot.
	if healedA+healedWWW > 0 {
		_ = exec.Command("pdns_control", "reload").Run()
	}

	fmt.Println()
	fmt.Println("─── DNS heal summary ───")
	fmt.Printf("  domains scanned       : %d\n", total)
	fmt.Printf("  with registered parent: %d\n", withParent)
	fmt.Printf("  already healthy       : %d\n", alreadyOK)
	fmt.Printf("  A records added       : %d\n", healedA)
	fmt.Printf("  www CNAMEs added      : %d\n", healedWWW)
	fmt.Printf("  skipped (apex / no parent): %d\n", skippedApex)
	fmt.Printf("  stale dns_zones pruned: %d\n", len(stale))
	if len(failures) > 0 {
		fmt.Printf("  failures              : %d\n", len(failures))
		for _, f := range failures {
			fmt.Println("    !", f)
		}
	}
	totalChanges := healedA + healedWWW + len(stale)
	if totalChanges == 0 && len(failures) == 0 {
		fmt.Println("✓ no orphan subdomain rows or stale zones — DNS state is clean")
	} else if len(failures) == 0 {
		fmt.Println("✓ heal complete")
	}
	return nil
}

// ---------------------------------------------------------------------------
// heal-mail — dedupe /etc/dovecot/users + /etc/postfix/virtual_mailbox_maps
// ---------------------------------------------------------------------------
//
// Scenario: an operator re-creates a subdomain whose admin@<sub>
// auto-mailbox previously existed. Pre-3.0.33, CreateMailbox blindly
// appended a new line to /etc/dovecot/users without removing the
// previous one. Each repeat added another entry, and Dovecot logged
// "User <email> exists more than once" then picked the FIRST match —
// which still held the OLD password. Result: panel says "your mail
// password is X" but IMAP/SMTP login with X fails because Dovecot
// is verifying against the original hash. Roundcube auto-login keeps
// working because the SSO flow bypasses passdb.
//
// 3.0.33's CreateMailbox is now idempotent (sed-removes any prior
// entry before append) so the bug stops at the source. heal-mail
// fixes installs that already accumulated duplicates: it keeps the
// LAST entry per email (most recent password hash) and discards
// older copies, then reloads dovecot + postfix.
//
// cmdHealWWW makes https://www.<d> + https://cname.<d> work for every
// domain on the box.
//
// Background — pre-3.1.11 three vhost template families published a
// `server_name {{.Domain}};` line with no www / cname:
//   * reverseProxyTemplate   (Deploy Software for Next.js / Node / Go)
//   * reverseProxySSLTemplate
//   * CreateStaticVhost / CreateStaticVhostWithSSL (static frontends)
//
// Plus Deploy Software's IssueLetsEncryptMulti was called with
// operator-aliases-only — www.<primary> was never auto-added to the
// cert SAN list. Net effect: any domain of those shapes had a dead
// www DNS leaf — nginx fell through to the catch-all default vhost
// (wrong cert + 404), and even fixing nginx wouldn't help because
// the cert's SAN list didn't cover www.
//
// v3.1.11 fixed BOTH the templates and the deploy SAN list, but
// existing installs still have the old vhost files + old certs. This
// command sweeps every panel domain and:
//
//   1. Reads /etc/nginx/sites-available/<d>, finds every server_name
//      line, ensures www.<d> and cname.<d> are present. Sed-style
//      in-place edit: preserves all other server_name entries (so
//      operator-added aliases survive).
//   2. If a Let's Encrypt cert exists for the domain on disk, parses
//      its current SAN list (openssl x509 -text). If www.<d> or
//      cname.<d> are missing, runs certbot --force-renewal with the
//      union of (existing SANs) + www + cname so the new cert
//      covers everything the old one did PLUS the missing names.
//   3. nginx -t once at the end + systemctl reload nginx if the test
//      passed. If nginx -t fails (very rare — would need a manually
//      broken vhost file pre-existing), the new vhost files stay in
//      place but the reload is skipped and the failure is reported
//      so the operator can investigate.
//
// Idempotent: a re-run on an already-healed domain is a no-op.
//
// Skipped:
//   * Wildcard-cert domains — their *.X SAN already covers the names.
//   * Suspended domains (the suspended placeholder vhost is rewritten
//     by Suspend/Unsuspend on its own schedule).
func cmdHealWWW() error {
	cfg := config.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	// Walk every domain row. Read just (domain, status) — we don't
	// need anything else from the row.
	cur, err := db.Collection("domains").Find(ctx, bson.M{})
	if err != nil {
		return fmt.Errorf("read domains: %w", err)
	}
	defer cur.Close(ctx)

	var (
		total           int
		nginxHealed     int
		nginxAlreadyOK  int
		certHealed      int
		certAlreadyOK   int
		skippedSuspend  int
		skippedNoVhost  int
		skippedWildcard int
		failures        []string
	)

	for cur.Next(ctx) {
		var d struct {
			Domain string `bson:"domain"`
			Status string `bson:"status"`
		}
		if err := cur.Decode(&d); err != nil {
			continue
		}
		dom := strings.TrimSpace(strings.ToLower(d.Domain))
		if dom == "" {
			continue
		}
		total++
		if d.Status == "suspended" {
			skippedSuspend++
			continue
		}

		vhostPath := "/etc/nginx/sites-available/" + dom
		body, readErr := os.ReadFile(vhostPath)
		if readErr != nil {
			skippedNoVhost++
			continue
		}

		// 1. nginx server_name backfill.
		newBody, changedNginx := healVhostServerNames(string(body), dom)
		if changedNginx {
			if err := os.WriteFile(vhostPath, []byte(newBody), 0644); err != nil {
				failures = append(failures, fmt.Sprintf("%s: write vhost: %v", dom, err))
				continue
			}
			nginxHealed++
			fmt.Printf("  + nginx server_name updated for %s\n", dom)
		} else {
			nginxAlreadyOK++
		}

		// 2. cert SAN backfill.
		certPath := "/etc/letsencrypt/live/" + dom + "/cert.pem"
		if _, statErr := os.Stat(certPath); statErr != nil {
			// No cert on disk — can't reissue. Domain may not have
			// SSL active yet; the operator can issue it from the SSL
			// page once DNS settles.
			continue
		}

		sans, isWildcard, err := readCertSANs(certPath)
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: read cert SANs: %v", dom, err))
			continue
		}
		if isWildcard {
			skippedWildcard++
			continue
		}

		// v3.1.296: only www is ensured now — the cname.<d> flat alias was
		// removed end-to-end (no DNS record is created for it), so adding a
		// cname SAN would just fail HTTP-01 against a name that doesn't resolve.
		// Existing cname SANs on a legacy cert are preserved (re-added below via
		// the `sans` loop), just never freshly added.
		needWWW := !sansContains(sans, "www."+dom)
		if !needWWW {
			certAlreadyOK++
			continue
		}

		// Build certbot -d args: preserve every existing SAN
		// (including the primary) and add the missing ones.
		args := []string{
			"certonly", "--force-renewal", "--non-interactive", "--agree-tos",
			"--webroot", "-w", "/var/www/html",
			"--cert-name", dom,
		}
		seen := map[string]bool{}
		add := func(name string) {
			if name == "" {
				return
			}
			k := strings.ToLower(strings.TrimSpace(name))
			if seen[k] {
				return
			}
			seen[k] = true
			args = append(args, "-d", name)
		}
		add(dom)
		for _, s := range sans {
			add(s)
		}
		if needWWW {
			add("www." + dom)
		}

		if out, runErr := exec.CommandContext(ctx, "certbot", args...).CombinedOutput(); runErr != nil {
			tail := strings.TrimSpace(string(out))
			if len(tail) > 240 {
				tail = "…" + tail[len(tail)-240:]
			}
			failures = append(failures, fmt.Sprintf("%s: certbot: %v (%s)", dom, runErr, tail))
			continue
		}
		certHealed++
		fmt.Printf("  + cert reissued for %s with www\n", dom)
	}

	// 3. Reload nginx ONCE at the end if anything changed. nginx -t
	// first to catch a malformed file before we kick the live server.
	if nginxHealed+certHealed > 0 {
		if out, terr := exec.Command("nginx", "-t").CombinedOutput(); terr != nil {
			failures = append(failures, fmt.Sprintf("nginx -t failed after heal: %v (%s)", terr, strings.TrimSpace(string(out))))
		} else {
			if _, rerr := exec.Command("systemctl", "reload", "nginx").CombinedOutput(); rerr != nil {
				failures = append(failures, fmt.Sprintf("nginx reload failed: %v", rerr))
			}
		}
	}

	fmt.Println()
	fmt.Println("─── www / cname heal summary ───")
	fmt.Printf("  domains scanned          : %d\n", total)
	fmt.Printf("  nginx server_name healed : %d\n", nginxHealed)
	fmt.Printf("  nginx already OK         : %d\n", nginxAlreadyOK)
	fmt.Printf("  certs reissued (www+cname): %d\n", certHealed)
	fmt.Printf("  certs already OK         : %d\n", certAlreadyOK)
	fmt.Printf("  skipped (suspended)      : %d\n", skippedSuspend)
	fmt.Printf("  skipped (no vhost file)  : %d\n", skippedNoVhost)
	fmt.Printf("  skipped (wildcard cert)  : %d\n", skippedWildcard)
	if len(failures) > 0 {
		fmt.Printf("  failures                 : %d\n", len(failures))
		for _, f := range failures {
			fmt.Println("    !", f)
		}
	}
	if nginxHealed+certHealed == 0 && len(failures) == 0 {
		fmt.Println("✓ every domain already covers www — nothing to do")
	}
	return nil
}

// healVhostServerNames walks an nginx vhost body and adds www.<d> to every
// `server_name <d> ...;` line where it's missing. Preserves indentation,
// existing aliases, and trailing semicolons. Returns (newBody, changed) —
// changed=false means the body was already healthy and the caller should skip
// the file write.
//
// v3.1.296: only www is ensured now (the cname.<d> flat alias was removed
// end-to-end). Any legacy cname.<d> already present on a server_name line is
// left untouched — we neither add nor strip it.
//
// Matches every server_name line that mentions the apex domain so a
// vhost with separate :80 and :443 blocks both get fixed in one pass.
func healVhostServerNames(body, domain string) (string, bool) {
	lines := strings.Split(body, "\n")
	changed := false
	wantWWW := "www." + domain
	for i, line := range lines {
		// Trim once for the matcher; preserve original on no-op.
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "server_name") {
			continue
		}
		if !strings.Contains(trim, domain) {
			continue
		}
		// Strip the trailing ';' (and any whitespace) for parsing,
		// then split on whitespace. Re-emit with the same indent.
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		cleaned := strings.TrimSuffix(strings.TrimRight(trim, " \t;"), ";")
		parts := strings.Fields(cleaned) // ["server_name", "<d>", "www.<d>", ...]
		if len(parts) < 2 || parts[0] != "server_name" {
			continue
		}
		hosts := parts[1:]
		hostSet := map[string]bool{}
		for _, h := range hosts {
			hostSet[strings.ToLower(h)] = true
		}
		mutated := false
		if !hostSet[strings.ToLower(wantWWW)] {
			hosts = append(hosts, wantWWW)
			mutated = true
		}
		if mutated {
			lines[i] = indent + "server_name " + strings.Join(hosts, " ") + ";"
			changed = true
		}
	}
	if !changed {
		return body, false
	}
	return strings.Join(lines, "\n"), true
}

// readCertSANs parses an X.509 certificate at certPath and returns
// (sans, isWildcard, err). isWildcard is true when ANY SAN starts
// with "*." — those certs already cover www.<d> by the wildcard, so
// the heal command can skip them.
func readCertSANs(certPath string) ([]string, bool, error) {
	out, err := exec.Command("openssl", "x509", "-in", certPath, "-noout", "-text").CombinedOutput()
	if err != nil {
		return nil, false, fmt.Errorf("openssl: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	// Find "Subject Alternative Name:" then collect "DNS:..." entries
	// from the next non-empty line.
	body := string(out)
	idx := strings.Index(body, "Subject Alternative Name:")
	if idx < 0 {
		return nil, false, nil
	}
	// The line immediately after the header holds the SANs.
	rest := body[idx:]
	nl := strings.Index(rest, "\n")
	if nl < 0 {
		return nil, false, nil
	}
	sansLine := strings.TrimSpace(rest[nl+1:])
	if newline := strings.Index(sansLine, "\n"); newline >= 0 {
		sansLine = sansLine[:newline]
	}
	var sans []string
	wildcard := false
	for _, raw := range strings.Split(sansLine, ",") {
		entry := strings.TrimSpace(raw)
		if !strings.HasPrefix(entry, "DNS:") {
			continue
		}
		host := strings.TrimSpace(strings.TrimPrefix(entry, "DNS:"))
		if host == "" {
			continue
		}
		if strings.HasPrefix(host, "*.") {
			wildcard = true
		}
		sans = append(sans, host)
	}
	return sans, wildcard, nil
}

// sansContains is a case-insensitive membership check on a SAN list.
func sansContains(sans []string, target string) bool {
	t := strings.ToLower(strings.TrimSpace(target))
	for _, s := range sans {
		if strings.ToLower(strings.TrimSpace(s)) == t {
			return true
		}
	}
	return false
}

// Mirrors the heal-dns shape: idempotent, prints before/after, no-op
// when the file is already clean.
func cmdHealMail() error {
	const dovecotUsers = "/etc/dovecot/users"
	const postfixMaps = "/etc/postfix/virtual_mailbox_maps"

	dovecotDupes, err := dedupePasswdFile(dovecotUsers, ":")
	if err != nil {
		return fmt.Errorf("dedupe %s: %w", dovecotUsers, err)
	}

	// Postfix's virtual_mailbox_maps is whitespace-separated:
	//     admin@example.com    example.com/admin/
	// Split on whitespace runs to extract the key.
	postfixDupes, err := dedupePasswdFile(postfixMaps, "")
	if err != nil {
		// Postfix file may be absent on installs that never enabled
		// mail — log and continue rather than abort the whole heal.
		fmt.Printf("  ! %s: %v\n", postfixMaps, err)
	}

	if dovecotDupes > 0 {
		fmt.Println("→ reloading dovecot")
		_ = run("systemctl", "reload", "dovecot")
	}
	if postfixDupes > 0 {
		fmt.Println("→ rebuilding postfix maps + reloading postfix")
		_ = run("postmap", postfixMaps)
		_ = run("systemctl", "reload", "postfix")
	}

	fmt.Println()
	fmt.Println("─── mail heal summary ───")
	fmt.Printf("  /etc/dovecot/users          duplicates removed: %d\n", dovecotDupes)
	fmt.Printf("  /etc/postfix/virtual_mailbox_maps duplicates removed: %d\n", postfixDupes)
	if dovecotDupes+postfixDupes == 0 {
		fmt.Println("✓ no duplicate mailbox entries — both files are clean")
	} else {
		fmt.Println("✓ heal complete — mail clients should now authenticate against the latest panel-set password")
	}
	return nil
}

// cmdHealMailboxes — rebuild /etc/dovecot/users + virtual_mailbox_maps
// + virtual_mailbox_domains from EVERY mailbox row in Mongo, then
// postmap + reload Postfix + Dovecot once. Same code path the
// v3.1.47 server-transfer recovery + the WHM
// POST /email/mailboxes/rehydrate endpoint call.
//
// Used when an operator notices "transferred mailboxes appear in the
// panel but inbound mail bounces 'user unknown'" or "IMAP login fails
// for all mailboxes after a server transfer" — symptoms of the
// destination's filesystem being out of sync with Mongo. heal-mail
// (above) only DEDUPES the existing files; this command REBUILDS
// them from the authoritative Mongo state.
//
// Distinct from `heal-mail`:
//   * heal-mail        → dedupes existing dovecot/users + postfix maps
//   * heal-mailboxes   → REBUILDS those files from Mongo (use after
//                        a transfer / restore / accidental file edit
//                        leaves the panel + filesystem out of sync)
func cmdHealMailboxes() error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	svc := services.NewEmailService(db, cfg.JWTSecret)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	count, err := svc.RebuildMailboxMaps(ctx)
	if err != nil {
		return fmt.Errorf("rebuild mailbox maps: %w", err)
	}
	fmt.Println()
	fmt.Println("─── heal-mailboxes summary ───")
	fmt.Printf("  mailboxes wired into /etc/dovecot/users: %d\n", count)
	fmt.Printf("  /etc/postfix/virtual_mailbox_maps + .db rebuilt\n")
	fmt.Printf("  /etc/postfix/virtual_mailbox_domains + .db rebuilt\n")
	fmt.Println("  → postmap + reload (Postfix + Dovecot) executed")
	fmt.Println()
	fmt.Println("✓ heal complete — IMAP login + inbound mail delivery should work for every panel-listed mailbox.")
	fmt.Println("  If a specific mailbox still fails, its `password` field on the Mongo row is likely blank")
	fmt.Println("  (skipped during rebuild). Re-set the password from the panel UI to re-emit a fresh dovecot line.")
	return nil
}

// cmdHealDeployments retro-fixes project_deployments rows whose status
// was wrongly stamped "running" by the pre-v3.1.66 finalize() (line
// 2557 of project_service.go used to pass "running" instead of
// "success" for completed deploys). Affects every deploy ever recorded
// on a pre-3.1.66 install — the WHM Deploy-Software "Recent
// deployments" list shows them as in-progress spinners forever, the
// success-count badge reads 0, and the operator can't tell at a glance
// which deploys actually succeeded.
//
// Detection rule: status="running" AND finished_at IS NOT NULL AND
// (error_msg IS EMPTY OR NULL). Those three together mean finalize()
// ran on the happy path — the only way to get there in the pre-fix
// code was the success branch. Rows that are LEGITIMATELY still
// running (finished_at == null) are left alone so the heal can be
// re-run safely while a deploy is in flight.
//
// Also $set commit_sha to the matching service's last_commit_sha when
// the deployment row's own commit_sha is empty AND the service has
// one stamped — closes the v3.1.66 git-safe.directory gap for historic
// rows where the git rev-parse failed but the project-level
// inPlaceSync had already populated service.last_commit_sha.
//
// Idempotent. Re-running on a healed install reports 0 changes.
func cmdHealDeployments() error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	depCol := db.Collection("project_deployments")
	svcCol := db.Collection("project_services")

	// 1. Reclassify the obvious-success rows: status=running + finished_at
	//    set + no error_msg → status=success.
	relabelFilter := bson.M{
		"status":      "running",
		"finished_at": bson.M{"$ne": nil, "$exists": true},
		"$or": []bson.M{
			{"error_msg": ""},
			{"error_msg": bson.M{"$exists": false}},
			{"error_msg": nil},
		},
	}
	relabelRes, err := depCol.UpdateMany(ctx, relabelFilter, bson.M{"$set": bson.M{"status": "success"}})
	if err != nil {
		return fmt.Errorf("relabel running→success: %w", err)
	}

	// 2. Backfill commit_sha for rows that are missing it but the matching
	//    service has last_commit_sha. One pass over the deployments stream,
	//    in-process join against a small service lookup (typically <100
	//    services per install).
	type svcRow struct {
		ID            primitive.ObjectID `bson:"_id"`
		LastCommitSHA string             `bson:"last_commit_sha"`
	}
	svcCur, err := svcCol.Find(ctx, bson.M{"last_commit_sha": bson.M{"$ne": "", "$exists": true}})
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	defer svcCur.Close(ctx)
	svcCommit := map[primitive.ObjectID]string{}
	for svcCur.Next(ctx) {
		var s svcRow
		if svcCur.Decode(&s) == nil && s.LastCommitSHA != "" {
			svcCommit[s.ID] = s.LastCommitSHA
		}
	}

	backfilled := 0
	depMissingCur, err := depCol.Find(ctx, bson.M{
		"$or": []bson.M{
			{"commit_sha": ""},
			{"commit_sha": bson.M{"$exists": false}},
			{"commit_sha": nil},
		},
	})
	if err != nil {
		return fmt.Errorf("list deployments missing commit_sha: %w", err)
	}
	defer depMissingCur.Close(ctx)
	for depMissingCur.Next(ctx) {
		var d struct {
			ID        primitive.ObjectID `bson:"_id"`
			ServiceID primitive.ObjectID `bson:"service_id"`
		}
		if depMissingCur.Decode(&d) != nil {
			continue
		}
		sha, ok := svcCommit[d.ServiceID]
		if !ok {
			continue
		}
		if _, uerr := depCol.UpdateOne(ctx, bson.M{"_id": d.ID}, bson.M{"$set": bson.M{"commit_sha": sha}}); uerr == nil {
			backfilled++
		}
	}

	// 3. v3.1.70 — service.status="success" → "running". v3.1.66's fix
	//    propagated "success" to service.status too, but the frontend
	//    StatusBadge mapping doesn't know "success" so every row
	//    rendered as a "pending" badge. Translate to the runtime state
	//    the badge already understands ("running" = active green).
	//    Skips services in error / deploying / stopped / needs_env_vars
	//    so legitimate states aren't clobbered.
	svcStatusRes, _ := svcCol.UpdateMany(ctx,
		bson.M{"status": "success"},
		bson.M{"$set": bson.M{"status": "running"}},
	)

	fmt.Println()
	fmt.Println("─── heal-deployments summary ───")
	fmt.Printf("  rows relabeled running→success     : %d\n", relabelRes.ModifiedCount)
	fmt.Printf("  rows backfilled with commit_sha    : %d\n", backfilled)
	if svcStatusRes != nil {
		fmt.Printf("  services status=success → running  : %d\n", svcStatusRes.ModifiedCount)
	}
	if relabelRes.ModifiedCount == 0 && backfilled == 0 && (svcStatusRes == nil || svcStatusRes.ModifiedCount == 0) {
		fmt.Println("✓ no stuck deployment rows — every project_deployment is consistent.")
	} else {
		fmt.Println("✓ heal complete — WHM Deploy-Software activity list should now show")
		fmt.Println("  the right success/error counts and commit hashes for historic deploys.")
	}
	return nil
}

// cmdHealMailSSO clears stale webmail-SSO ciphertexts left behind by a
// pre-v3.1.61 server migration. The on-disk encrypted_pass blob was
// sealed under the SOURCE panel's JWT_SECRET; the destination's secret
// can't decrypt it, so the "Open in Webmail" arrow on the Email page
// hands Roundcube garbage and produces the generic "Server Error:
// Internal error occurred" toast (the bipvt.in / domain@bzn flow the
// user reported).
//
// Mailboxes that still work normally (IMAP/SMTP login with the panel-
// set password) are unaffected — only the SSO sugar-button is. After
// this heal runs, the panel UI falls back to a clean "Set password to
// enable SSO" CTA; the next time the mailbox owner resets their
// password from the panel, encrypted_pass is repopulated under the
// destination's JWT_SECRET and the SSO arrow starts working again.
func cmdHealMailSSO() error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	svc := services.NewEmailService(db, cfg.JWTSecret)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rep, err := svc.HealStaleSSOEncryption(ctx)
	if err != nil {
		return fmt.Errorf("heal sso: %w", err)
	}
	fmt.Println()
	fmt.Println("─── heal-mail-sso summary ───")
	fmt.Printf("  total mailboxes scanned        : %d\n", rep.Total)
	fmt.Printf("  SSO already healthy            : %d\n", rep.Healthy)
	fmt.Printf("  no SSO data (nothing to do)    : %d\n", rep.NoSSO)
	fmt.Printf("  stale ciphertext cleared       : %d\n", rep.Cleared)
	if len(rep.ClearedTo) > 0 {
		fmt.Println("  cleared addresses (first 10):")
		for _, e := range rep.ClearedTo {
			fmt.Printf("    - %s\n", e)
		}
	}
	if rep.Cleared == 0 {
		fmt.Println("✓ no stale SSO ciphertext on this box — every encrypted_pass decrypts cleanly.")
	} else {
		fmt.Println("✓ cleared stale SSO blobs — affected users will see a 'Set password to enable SSO'")
		fmt.Println("  CTA in the panel UI. Resetting the password from the panel re-arms SSO under")
		fmt.Println("  this server's JWT_SECRET. IMAP/SMTP login was unaffected throughout.")
	}
	return nil
}

// cmdRekeyMailSSO recovers webmail SSO for mailboxes whose encrypted_pass a
// transfer could not re-key and therefore PARKED in legacy_encrypted_pass
// (v3.1.176+). Give it the JWT_SECRET of the server those blobs were sealed
// under — the OLD box's /opt/serverpanel/.env value, or a backup of it — and
// every parked blob that decrypts is re-sealed under this panel's key, so the
// "Open in Webmail" arrow starts working again.
//
// This is the alternative to resetting every migrated mailbox's password (and
// making all those users reconfigure their mail clients). Non-destructive:
// blobs that don't decrypt are left parked, so re-running with a different key
// costs nothing.
//
//	bzpanel rekey-mail-sso <OLD_JWT_SECRET>
//	bzpanel rekey-mail-sso --from-env /path/to/old.env
func cmdRekeyMailSSO(args []string) error {
	srcKey := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--from-env":
			if i+1 >= len(args) {
				return fmt.Errorf("--from-env needs a path to the old server's .env")
			}
			raw, rerr := os.ReadFile(args[i+1])
			if rerr != nil {
				return fmt.Errorf("read %s: %w", args[i+1], rerr)
			}
			for _, ln := range strings.Split(string(raw), "\n") {
				ln = strings.TrimSpace(ln)
				if strings.HasPrefix(ln, "JWT_SECRET=") {
					v := strings.TrimPrefix(ln, "JWT_SECRET=")
					v = strings.Trim(strings.TrimSpace(v), `"'`)
					srcKey = strings.TrimRight(v, "\r")
				}
			}
			if srcKey == "" {
				return fmt.Errorf("no JWT_SECRET= line found in %s", args[i+1])
			}
			i++
		default:
			if !strings.HasPrefix(args[i], "-") && srcKey == "" {
				srcKey = strings.TrimSpace(args[i])
			}
		}
	}
	if srcKey == "" {
		return fmt.Errorf("usage: bzpanel rekey-mail-sso <OLD_JWT_SECRET>   (or --from-env /path/to/old.env)")
	}

	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	svc := services.NewEmailService(db, cfg.JWTSecret)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rep, err := svc.RekeyLegacyMailboxes(ctx, srcKey)
	if err != nil {
		return fmt.Errorf("rekey sso: %w", err)
	}

	fmt.Println()
	fmt.Println("─── rekey-mail-sso summary ───")
	fmt.Printf("  parked blobs found             : %d\n", rep.Candidates)
	fmt.Printf("  recovered (SSO works again)    : %d\n", rep.Recovered)
	fmt.Printf("  failed to decrypt              : %d\n", rep.Failed)
	if len(rep.FailedTo) > 0 {
		fmt.Println("  failed addresses (first 10):")
		for _, e := range rep.FailedTo {
			fmt.Printf("    - %s\n", e)
		}
	}
	switch {
	case rep.Candidates == 0:
		fmt.Println("✓ nothing parked on this box — no mailbox is waiting on a legacy re-key.")
	case rep.Recovered > 0 && rep.Failed == 0:
		fmt.Println("✓ every parked mailbox recovered — the panel's 'Open in Webmail' arrow works again,")
		fmt.Println("  and NO password had to be reset.")
	case rep.Recovered > 0:
		fmt.Println("✓ partial recovery. The failures were sealed under a different key — re-run with")
		fmt.Println("  that key, or reset those mailboxes' passwords to re-arm SSO.")
	default:
		fmt.Println("✗ nothing decrypted under that key. Check you used the SOURCE server's JWT_SECRET")
		fmt.Println("  (from its /opt/serverpanel/.env). Parked blobs were left untouched — retrying is safe.")
	}
	return nil
}

// cmdRepairSSLLinks repairs a Let's Encrypt tree that a migration flattened,
// which silently kills certificate auto-renewal box-wide.
//
// Two failure modes, both produced by pre-v3.1.177 transfers:
//
//  1. live/<d>/{cert,chain,fullchain,privkey}.pem arrived as REGULAR FILES
//     instead of symlinks into archive/<d>/ (the export tar used
//     -h/--dereference). nginx serves them happily, so nothing looks wrong —
//     but `certbot renew` refuses each one with "expected
//     /etc/letsencrypt/live/<d>/cert.pem to be a symlink" and skips it. On the
//     box this was written for, 325 of 633 certs were in this state.
//  2. The renewal configs reference an ACME account id whose key never came
//     across (accounts/ wasn't in the tar), so certbot fails with
//     "Account ... does not exist" even after (1) is fixed.
//
// The repair is conservative: a live file is only replaced by a symlink to
// archive/<d>/<name><N>.pem when that archive file is BYTE-IDENTICAL to what
// is being served right now, so the certificate presented to visitors cannot
// change. Originals are backed up first. Renewal configs are only repointed
// when their account id is genuinely absent from disk.
//
// Idempotent — a healthy box reports "nothing to repair".
func cmdRepairSSLLinks() error {
	const liveRoot = "/etc/letsencrypt/live"
	const archRoot = "/etc/letsencrypt/archive"
	const renewRoot = "/etc/letsencrypt/renewal"
	const acctRoot = "/etc/letsencrypt/accounts/acme-v02.api.letsencrypt.org/directory"
	names := []string{"cert", "chain", "fullchain", "privkey"}

	backupDir := filepath.Join("/root", "le-live-backup-"+time.Now().Format("20060102-150405"))

	entries, err := os.ReadDir(liveRoot)
	if err != nil {
		return fmt.Errorf("read %s: %w", liveRoot, err)
	}

	relinked, healthy, skipped := 0, 0, 0
	var skipNotes []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		d := e.Name()
		certPath := filepath.Join(liveRoot, d, "cert.pem")
		fi, lerr := os.Lstat(certPath)
		if lerr != nil {
			continue // no cert.pem — stale/empty dir, not our problem
		}
		if fi.Mode()&os.ModeSymlink != 0 {
			healthy++
			continue
		}
		liveBytes, rerr := os.ReadFile(certPath)
		if rerr != nil {
			skipped++
			skipNotes = append(skipNotes, d+": unreadable live cert")
			continue
		}
		adEntries, aerr := os.ReadDir(filepath.Join(archRoot, d))
		if aerr != nil {
			skipped++
			skipNotes = append(skipNotes, d+": no archive dir")
			continue
		}
		// Pick the archive generation that matches the live bytes exactly.
		best := -1
		for _, ae := range adEntries {
			nm := ae.Name()
			if !strings.HasPrefix(nm, "cert") || !strings.HasSuffix(nm, ".pem") {
				continue
			}
			n, cerr := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(nm, "cert"), ".pem"))
			if cerr != nil || n <= best {
				continue
			}
			ab, berr := os.ReadFile(filepath.Join(archRoot, d, nm))
			if berr == nil && bytes.Equal(ab, liveBytes) {
				best = n
			}
		}
		if best < 0 {
			skipped++
			skipNotes = append(skipNotes, d+": no archive cert matches the live bytes")
			continue
		}
		complete := true
		for _, k := range names {
			if _, serr := os.Stat(filepath.Join(archRoot, d, fmt.Sprintf("%s%d.pem", k, best))); serr != nil {
				complete = false
			}
		}
		if !complete {
			skipped++
			skipNotes = append(skipNotes, fmt.Sprintf("%s: archive generation %d incomplete", d, best))
			continue
		}
		if err := os.MkdirAll(filepath.Join(backupDir, d), 0o700); err != nil {
			return fmt.Errorf("backup dir: %w", err)
		}
		failed := false
		for _, k := range names {
			p := filepath.Join(liveRoot, d, k+".pem")
			if st, serr := os.Lstat(p); serr == nil {
				if st.Mode()&os.ModeSymlink == 0 {
					if b, berr := os.ReadFile(p); berr == nil {
						_ = os.WriteFile(filepath.Join(backupDir, d, k+".pem"), b, 0o600)
					}
				}
				_ = os.Remove(p)
			}
			if serr := os.Symlink(fmt.Sprintf("../../archive/%s/%s%d.pem", d, k, best), p); serr != nil {
				failed = true
			}
		}
		if failed {
			skipped++
			skipNotes = append(skipNotes, d+": symlink creation failed")
			continue
		}
		relinked++
	}

	// ---- ACME account repair ----
	existing := map[string]bool{}
	if accts, aerr := os.ReadDir(acctRoot); aerr == nil {
		for _, a := range accts {
			if a.IsDir() {
				if _, serr := os.Stat(filepath.Join(acctRoot, a.Name(), "private_key.json")); serr == nil {
					existing[a.Name()] = true
				}
			}
		}
	}
	repointed, acctSkipped := 0, 0
	target := ""
	for id := range existing {
		target = id
		break
	}
	acctRe := regexp.MustCompile(`(?m)^account\s*=\s*(\S+)\s*$`)
	if target == "" {
		acctSkipped = -1 // signals "no usable account on disk"
	} else if confs, cerr := filepath.Glob(filepath.Join(renewRoot, "*.conf")); cerr == nil {
		for _, cf := range confs {
			raw, rerr := os.ReadFile(cf)
			if rerr != nil {
				continue
			}
			m := acctRe.FindSubmatch(raw)
			if m == nil {
				continue
			}
			if existing[string(m[1])] {
				continue // already points at a real account
			}
			out := acctRe.ReplaceAll(raw, []byte("account = "+target))
			if werr := os.WriteFile(cf, out, 0o644); werr == nil {
				repointed++
			} else {
				acctSkipped++
			}
		}
	}

	fmt.Println()
	fmt.Println("─── repair-ssl-links summary ───")
	fmt.Printf("  live dirs already healthy      : %d\n", healthy)
	fmt.Printf("  relinked to archive (repaired) : %d\n", relinked)
	fmt.Printf("  skipped                        : %d\n", skipped)
	for i, n := range skipNotes {
		if i >= 10 {
			fmt.Printf("    ... and %d more\n", len(skipNotes)-10)
			break
		}
		fmt.Printf("    - %s\n", n)
	}
	if relinked > 0 {
		fmt.Printf("  originals backed up to         : %s\n", backupDir)
	}
	switch {
	case acctSkipped < 0:
		fmt.Println("  ACME accounts                  : NONE on disk — renewal cannot work until an")
		fmt.Println("                                   account key is restored or `certbot register` is run")
	default:
		fmt.Printf("  renewal configs repointed      : %d (to account %s)\n", repointed, target)
	}
	if relinked == 0 && repointed == 0 {
		fmt.Println("✓ nothing to repair — every live cert is a proper symlink and every renewal")
		fmt.Println("  config references an account that exists.")
	} else {
		fmt.Println("✓ repaired. Verify with:  certbot renew --dry-run")
		fmt.Println("  (expect '0 parse failure(s)'), then reload nginx.")
	}
	return nil
}

// cmdHealAfterTransfer — runs every Rebuild*FromMongo (mailboxes,
// forwarders, ssh_keys, dns, mysql access, ftp, wp configs) in
// sequence on the LOCAL box. Same code path the v3.1.48 transfer
// panel-records sync calls automatically + the WHM
// POST /transfer/rehydrate-all endpoint exposes.
//
// Used when an operator notices "transferred rows in panel UI but
// underlying feature dead" — DNS NXDOMAIN, SSH 'permission denied',
// MySQL 'access denied', FTP 'auth failed', WordPress 'DB connection
// error'. Idempotent — safe to re-run.
func cmdHealAfterTransfer() error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	// Build a TransferService with every rehydrate-needed service
	// wired. The 5 services we need are all single-arg constructors
	// (db only) — DomainService isn't wired because its FTP rebuild
	// is a standalone function that the orchestrator calls
	// directly via the db handle. Same db, different code path.
	transferSvc := services.NewTransferService(db, cfg.ServerIP, cfg.Domain)
	transferSvc.SetEmailService(services.NewEmailService(db, cfg.JWTSecret))
	transferSvc.SetSSHKeyService(services.NewSSHKeyService(db))
	transferSvc.SetDNSService(services.NewDNSService(db))
	transferSvc.SetDatabaseService(services.NewDatabaseService(db))
	transferSvc.SetWordPressService(services.NewWordPressService(db))
	// Wire ProjectService too so the SSH-only recovery path also rebuilds
	// static-frontend project vhosts (a transfer leaves those serving the
	// generic public_html "Welcome" page instead of the built SPA). encKey is
	// best-effort (the vhost reconcile never decrypts PATs); 1 deploy worker is
	// plenty for this short-lived command.
	pEncKey, _ := crypto.LoadKey(cfg.AppEncryptionKey)
	transferSvc.SetProjectService(services.NewProjectService(db, pEncKey, cfg.PublicWebhookBaseURL, "admin@"+cfg.Domain, cfg.ServerIP, 1))

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	res := transferSvc.RunAllRehydrates(ctx)

	fmt.Println()
	fmt.Println("─── heal-after-transfer summary ───")
	if res.Mailboxes != nil {
		fmt.Printf("  mailboxes:    healed=%-4d failed=%-4d %s\n", res.Mailboxes.Healed, res.Mailboxes.Failed, res.Mailboxes.Note)
	}
	if res.Forwarders != nil {
		fmt.Printf("  forwarders:   healed=%-4d failed=%-4d %s\n", res.Forwarders.Healed, res.Forwarders.Failed, res.Forwarders.Note)
	}
	if res.SSHKeys != nil {
		fmt.Printf("  ssh_keys:     healed=%-4d failed=%-4d %s\n", res.SSHKeys.Healed, res.SSHKeys.Failed, res.SSHKeys.Note)
	}
	if res.DNS != nil {
		fmt.Printf("  dns:          healed=%-4d failed=%-4d %s\n", res.DNS.Healed, res.DNS.Failed, res.DNS.Note)
	}
	if res.MySQL != nil {
		fmt.Printf("  mysql:        healed=%-4d failed=%-4d %s\n", res.MySQL.Healed, res.MySQL.Failed, res.MySQL.Note)
	}
	if res.FTP != nil {
		fmt.Printf("  ftp_accounts: healed=%-4d failed=%-4d skipped=%-4d %s\n", res.FTP.Healed, res.FTP.Failed, res.FTP.Skipped, res.FTP.Note)
	}
	if res.WordPress != nil {
		fmt.Printf("  wordpress:    healed=%-4d failed=%-4d skipped=%-4d %s\n", res.WordPress.Healed, res.WordPress.Failed, res.WordPress.Skipped, res.WordPress.Note)
	}
	if res.Projects != nil {
		fmt.Printf("  project vhosts: rebuilt=%-4d failed=%-4d %s\n", res.Projects.Healed, res.Projects.Failed, res.Projects.Note)
	}
	if len(res.Skipped) > 0 {
		fmt.Println()
		fmt.Println("  Skipped (service not wired):")
		for _, s := range res.Skipped {
			fmt.Printf("    - %s\n", s)
		}
	}
	fmt.Println()
	fmt.Println("✓ post-transfer heal complete — every Mongo-listed mailbox / forwarder / SSH key /")
	fmt.Println("  DNS zone / MySQL user / FTP account / WordPress install should now have its")
	fmt.Println("  destination filesystem / service state in sync.")
	return nil
}

// cmdBackupRun executes a scheduled backup by ID. Invoked from the cron line
// CreateSchedule installs (`bzpanel backup-run <id>`), replacing the dead
// /opt/serverpanel/backend/scripts/backup.sh the scheduler used to call. Runs
// the backup, then enforces the schedule's RetentionCount.
func cmdBackupRun(args []string) error {
	if len(args) < 1 || strings.TrimSpace(args[0]) == "" {
		return fmt.Errorf("usage: bzpanel backup-run <schedule-id>")
	}
	scheduleID := strings.TrimSpace(args[0])

	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()

	if err := services.NewBackupService(db).RunScheduled(ctx, scheduleID); err != nil {
		return fmt.Errorf("backup-run %s: %w", scheduleID, err)
	}
	fmt.Printf("✓ scheduled backup %s completed\n", scheduleID)
	return nil
}

// cmdReassignIP — rewrites every panel-tracked record that embeds the
// OLD server IP to use the NEW one. Same code path the WHM
// POST /api/v1/whm/config/reassign-ip endpoint exposes + the
// transfer pipeline auto-runs at end of every transfer (full-wizard
// AND panel-records-only paths post-3.1.49).
//
// Used as the post-transfer last-mile fix when the operator notices
// "DNS still resolves to old IP" or "SPF still authorises old IP" on
// the destination box. Idempotent.
func cmdReassignIP(args []string) error {
	var oldIP, newIP string
	switch len(args) {
	case 1:
		newIP = strings.TrimSpace(args[0])
	case 2:
		oldIP = strings.TrimSpace(args[0])
		newIP = strings.TrimSpace(args[1])
	default:
		return fmt.Errorf("usage: bzpanel reassign-ip [<old-ip>] <new-ip>")
	}
	if newIP == "" {
		return fmt.Errorf("new IP is required")
	}

	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	configSvc := services.NewConfigService(db, cfg.JWTSecret)
	// Wire Cloudflare so an IP reassignment run FROM THE CLI (used by DR restore
	// and manual `bzpanel reassign-ip`) also repoints Cloudflare-managed web
	// A/AAAA records old→new — not just PowerDNS/Mongo. The server process wires
	// this in cmd/server (SetCloudflareService); without the same wiring here a
	// restored/migrated box left EVERY Cloudflare zone still pointing at the old
	// server IP (the reported "Cloudflare IP not changed after migrate" bug).
	// Best-effort: a bad/absent APP_ENCRYPTION_KEY just skips the Cloudflare step
	// (no-op when Cloudflare is disabled anyway); the reassign still runs.
	if encKey, kerr := crypto.LoadKey(cfg.AppEncryptionKey); kerr == nil {
		cfSvc := services.NewCloudflareService(db, encKey)
		cfSvc.SetAPIBase(cfg.CloudflareAPIBase)
		configSvc.SetCloudflareService(cfSvc)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	sum, err := configSvc.ReassignServerIP(ctx, oldIP, newIP)
	if err != nil {
		return fmt.Errorf("reassign-ip: %w", err)
	}

	fmt.Println()
	fmt.Println("─── reassign-ip summary ───")
	fmt.Printf("  old IP:        %v\n", sum["old_ip"])
	fmt.Printf("  new IP:        %v\n", sum["new_ip"])
	fmt.Printf("  A records:     %v\n", sum["a_records"])
	if v, ok := sum["aaaa_records"]; ok {
		fmt.Printf("  AAAA records:  %v  (old6=%v new6=%v)\n", v, sum["old_ip6"], sum["new_ip6"])
	}
	fmt.Printf("  SPF TXT:       %v\n", sum["spf_txt"])
	fmt.Printf("  domains row:   %v\n", sum["domains"])
	fmt.Printf("  dns_zones row: %v\n", sum["dns_zones"])
	fmt.Printf("  NS re-stamped: %v\n", sum["ns_restamped"])
	fmt.Printf("  SOA re-stamp:  %v\n", sum["soa_restamped"])
	fmt.Printf("  .env patched:  %v\n", sum["env_patched"])
	fmt.Printf("  vhost patched: %v\n", sum["vhost_patched"])
	fmt.Printf("  ftp passiveIP: %v\n", sum["ftp_passive_ip_patched"])
	if note, ok := sum["note"].(string); ok && note != "" {
		fmt.Printf("  note:          %s\n", note)
	}
	fmt.Println()
	fmt.Println("✓ IP reassignment complete. Restart the panel for /opt/serverpanel/.env to take effect:")
	fmt.Println("    systemctl restart serverpanel")
	return nil
}

// cmdCFRelink re-connects local DNS zones to Cloudflare by pulling each zone's
// id straight from the operator's Cloudflare account (ReconnectZonesFromCloudflare).
//
// It repairs the "Cloudflare IP not changing after migrate" symptom on a box that
// was migrated BEFORE v3.1.222: that migration rebuilt every zone from PowerDNS,
// which dropped provider="cloudflare" + cf_zone_id, so the CF side of Reassign IP
// filtered the zones out and never repointed their live origins. This restamps
// those fields so a subsequent `bzpanel reassign-ip <old> <new>` (or the IP Migrate
// button) can finally move the Cloudflare origins.
//
// Safe to run anytime: it is a metadata-only backfill (never creates/deletes/
// repoints a DNS record, never moves traffic) and is idempotent.
// cmdMailHost publishes the panel's SHARED mail hostname A record (-> server IP)
// in its own PowerDNS zone, so every domain's MX (which now points at this single
// shared host instead of a per-domain mail.<domain>) resolves. Reads the operator's
// configured hostname (Server Settings -> Mail Hostname; default mailmx.betazeninfotech.com).
// Idempotent + safe to run any time. No-op when the mail host's zone is hosted
// off this server (the operator publishes the A record at their registrar).
func cmdMailHost(_ []string) error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	dnsSvc := services.NewDNSService(db)
	cfgSvc := services.NewConfigService(db)
	dnsSvc.SetMailHostnameResolver(func() string { return cfgSvc.GetMailHostname(context.Background()) })

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	host := dnsSvc.EnsureMailHost(ctx, cfg.ServerIP)

	fmt.Println()
	fmt.Println("─── mail-host summary ───")
	fmt.Printf("  shared mail host:  %s\n", host)
	fmt.Printf("  server IP:         %s\n", cfg.ServerIP)
	out, _ := agent.RunCommand(ctx, "bash", "-c",
		fmt.Sprintf("dig +short @127.0.0.1 %s A 2>/dev/null", host))
	resolved := ""
	if out != nil {
		resolved = strings.TrimSpace(out.Output)
	}
	if resolved != "" {
		fmt.Printf("  resolves (local):  %s\n", strings.ReplaceAll(resolved, "\n", " "))
		fmt.Println("✓ shared mail host is published — every domain's MX now resolves to this server")
	} else {
		fmt.Println("  resolves (local):  (not found)")
		fmt.Printf("  ! %s is not in a locally-managed zone — publish an A record\n", host)
		fmt.Printf("    %s -> %s at the registrar/DNS host that manages that zone.\n", host, cfg.ServerIP)
	}
	return nil
}

// cmdMailHostSSL makes the shared mail host (mailHostFQDN, e.g.
// mailmx.betazeninfotech.com) the DEFAULT IMAP/POP3/SMTP certificate: it ensures
// the host's A record, issues a Let's Encrypt cert for it if missing, points
// Postfix (smtpd_tls_cert_file) and Dovecot (base ssl_cert) at that cert, and
// installs a renewal deploy hook that reloads mail on renewal.
//
// This is the shared-MX model's mail-SSL setup: every mailbox connects to the
// ONE shared host, so one cert on that host (as the default) covers them all —
// no per-domain mail.<domain> cert / SNI needed. Idempotent; safe to re-run and
// to run post-migration (the destination's Postfix/Dovecot default is otherwise
// the snakeoil/self-signed cert, which strict clients reject).
func cmdMailHostSSL(_ []string) error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	cfgSvc := services.NewConfigService(db)
	host := strings.TrimSuffix(strings.TrimSpace(cfgSvc.GetMailHostname(context.Background())), ".")
	if host == "" {
		return errors.New("no shared mail hostname configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	cert := "/etc/letsencrypt/live/" + host + "/fullchain.pem"
	key := "/etc/letsencrypt/live/" + host + "/privkey.pem"

	// 1. Ensure the shared mail host's A record is published.
	dnsSvc := services.NewDNSService(db)
	dnsSvc.SetMailHostnameResolver(func() string { return host })
	dnsSvc.EnsureMailHost(ctx, cfg.ServerIP)

	// 2. Issue the cert if it isn't already on disk.
	if fi, statErr := os.Stat(cert); statErr != nil || fi.Size() == 0 {
		email := ""
		if owner, e := findSuperAdmin(cfg); e == nil {
			email = owner.email
		}
		if email == "" {
			email = "admin@" + host
		}
		fmt.Printf("→ issuing Let's Encrypt cert for %s\n", host)
		if err := agent.IssueLetsEncrypt(ctx, host, email, nil, false); err != nil {
			return fmt.Errorf("issue cert for %s: %w", host, err)
		}
	} else {
		fmt.Printf("→ cert already present for %s\n", host)
	}

	// 3. Back up, then point Postfix + Dovecot at the shared-host cert as default.
	_, _ = agent.RunCommand(ctx, "cp", "-n", "/etc/dovecot/conf.d/10-ssl.conf", "/etc/dovecot/conf.d/10-ssl.conf.bak-mailhost")
	_, _ = agent.RunCommand(ctx, "postconf", "-e", "smtpd_tls_cert_file="+cert, "smtpd_tls_key_file="+key)
	_, _ = agent.RunCommand(ctx, "sed", "-i", "s|^ssl_cert = .*|ssl_cert = <"+cert+"|", "/etc/dovecot/conf.d/10-ssl.conf")
	_, _ = agent.RunCommand(ctx, "sed", "-i", "s|^ssl_key = .*|ssl_key = <"+key+"|", "/etc/dovecot/conf.d/10-ssl.conf")

	// 4. Validate before reload; restore on failure so mail TLS never breaks.
	if _, verr := agent.RunCommand(ctx, "doveconf", "-n"); verr != nil {
		_, _ = agent.RunCommand(ctx, "cp", "/etc/dovecot/conf.d/10-ssl.conf.bak-mailhost", "/etc/dovecot/conf.d/10-ssl.conf")
		return fmt.Errorf("dovecot config invalid after wiring (restored backup): %w", verr)
	}
	_, _ = agent.RunCommand(ctx, "systemctl", "reload", "postfix")
	_, _ = agent.RunCommand(ctx, "systemctl", "reload", "dovecot")

	// 5. Renewal deploy hook — reload mail when the shared-host cert renews.
	_ = os.MkdirAll("/etc/letsencrypt/renewal-hooks/deploy", 0o755)
	hook := "#!/bin/bash\ncase \"$RENEWED_LINEAGE\" in\n  *" + host + "*) systemctl reload postfix 2>/dev/null; systemctl reload dovecot 2>/dev/null;;\nesac\n"
	_ = os.WriteFile("/etc/letsencrypt/renewal-hooks/deploy/reload-mail.sh", []byte(hook), 0o755)

	fmt.Printf("✓ %s is now the default IMAP/POP3/SMTP certificate (993/995/465/587)\n", host)
	return nil
}

func cmdCFRelink(_ []string) error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	encKey, kerr := crypto.LoadKey(cfg.AppEncryptionKey)
	if kerr != nil {
		return fmt.Errorf("cf-relink: cannot load APP_ENCRYPTION_KEY (needed to read the stored Cloudflare token): %w", kerr)
	}
	cfSvc := services.NewCloudflareService(db, encKey)
	cfSvc.SetAPIBase(cfg.CloudflareAPIBase)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	sum, err := cfSvc.ReconnectZonesFromCloudflare(ctx)
	if err != nil {
		return fmt.Errorf("cf-relink: %w (enable Cloudflare + enter the account token on Settings → Cloudflare first)", err)
	}

	fmt.Println()
	fmt.Println("─── cf-relink summary ───")
	fmt.Printf("  zones checked:       %d\n", sum["zones_checked"])
	fmt.Printf("  zones reconnected:   %d\n", sum["zones_reconnected"])
	fmt.Printf("  already connected:   %d\n", sum["already_connected"])
	fmt.Printf("  not on Cloudflare:   %d\n", sum["zones_not_on_cf"])
	fmt.Printf("  records re-linked:   %d\n", sum["records_linked"])
	fmt.Println()
	fmt.Println("✓ Cloudflare zone re-link complete. To repoint the live Cloudflare")
	fmt.Println("  origins from the old server IP to the new one, now run:")
	fmt.Println("    bzpanel reassign-ip <old-ip> <new-ip>")
	return nil
}

// cmdReconcileProviders corrects dns_zones.provider across every zone so it
// matches where each domain's registrar nameservers ACTUALLY point now. This is
// the migration-safe repair for "switching Cloudflare→PowerDNS does nothing":
// the stored provider is otherwise only a copy of source-Mongo state, so a
// migrated PowerDNS domain (or one repointed at the registrar directly) stays
// mislabelled "cloudflare" and the panel keeps treating it as Cloudflare.
//
// Classification is conservative — a zone is flipped to PowerDNS only when a
// panel nameserver is live in its NS set and no Cloudflare nameserver is; to
// Cloudflare only when a Cloudflare nameserver is live; an unresolved or
// third-party delegation is left untouched. Idempotent. The same reconcile runs
// automatically at the end of every Sync Panel Records pass.
func cmdReconcileProviders() error {
	cfg := config.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	dnsSvc := services.NewDNSService(db)
	cfgSvc := services.NewConfigService(db, cfg.JWTSecret)
	dnsSvc.SetNameserverResolver(func() []string { return cfgSvc.GetNameservers(context.Background()) })

	fmt.Println("→ reconciling dns_zones.provider from live nameserver delegation…")
	rep, err := dnsSvc.ReconcileProvidersFromReality(ctx)
	if err != nil {
		return fmt.Errorf("reconcile providers: %w", err)
	}
	fmt.Printf("  checked=%d corrected=%d (→powerdns=%d, →cloudflare=%d) skipped=%d\n",
		rep.Checked, rep.Changed, rep.ToPowerDNS, rep.ToCF, rep.Skipped)
	for _, c := range rep.Changes {
		fmt.Printf("    %-34s %s → %s\n", c.Domain, c.From, c.To)
	}
	if rep.Changed == 0 {
		fmt.Println("✓ all zones already match live delegation — nothing to correct")
	} else {
		fmt.Printf("✓ corrected %d zone(s)\n", rep.Changed)
	}

	fmt.Println("→ reconciling legacy per-domain MX onto the shared Betazen mail host…")
	mr, mErr := dnsSvc.ReconcileMailMX(ctx)
	if mErr != nil {
		return fmt.Errorf("reconcile mail MX: %w", mErr)
	}
	fmt.Printf("  mx checked=%d repointed=%d dead-mail-A-removed=%d\n", mr.MXChecked, mr.MXRepointed, mr.MailARemoved)
	for _, c := range mr.Changes {
		label := c.Domain
		if c.Name != "@" {
			label = c.Name + "." + c.Domain
		}
		fmt.Printf("    %-34s %s → %s\n", label, c.From, c.To)
	}
	if mr.MXRepointed == 0 {
		fmt.Println("✓ all MX already point at the shared mail host (or are custom) — nothing to repoint")
	} else {
		fmt.Printf("✓ repointed %d MX record(s) to %s\n", mr.MXRepointed, dnsSvc.MailHost())
	}
	fmt.Printf("  spf checked=%d rewritten=%d (stale ip4:<old-panel-IP> → a:%s)\n", mr.SPFChecked, mr.SPFRewritten, dnsSvc.MailHost())
	for _, c := range mr.Changes {
		if strings.HasPrefix(c.To, "v=spf1") {
			label := c.Domain
			if c.Name != "@" {
				label = c.Name + "." + c.Domain
			}
			fmt.Printf("    SPF %-30s %s → %s\n", label, c.From, c.To)
		}
	}
	if mr.SPFRewritten > 0 {
		fmt.Printf("✓ rewrote %d SPF record(s) to the IP-change-proof a:%s form\n", mr.SPFRewritten, dnsSvc.MailHost())
	}
	// CF-managed zones: the Mongo + PowerDNS sides are reconciled above, but
	// pushing the change to Cloudflare needs the long-lived server process (its
	// sync jobs would be killed when this CLI exits). Nudge the operator to run
	// Sync Panel Records / let the auto-reconcile on the server carry it to CF.
	fmt.Println("ℹ Cloudflare-managed zones: run \"Sync Panel Records\" in WHM (or it auto-runs post-transfer) to push these mail-record fixes to Cloudflare.")
	return nil
}

func cmdRenewRepair() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	fmt.Println("Checking certificates that run out within 30 days (this can take some minutes)…")
	fixed, failed := services.NewSSLService(nil).RepairBlockedRenewals(ctx)
	fmt.Printf("✓ renewed %d certificate(s), %d failed\n", fixed, failed)
	return nil
}

// cmdStaleIPs lists, and with --apply fixes, the A records Cloudflare still has for
// an old server. See CloudflareService.StaleServerIPRecords.
func cmdStaleIPs(args []string) error {
	apply := false
	var named []string
	for _, a := range args {
		if a == "--apply" {
			apply = true
			continue
		}
		ip := net.ParseIP(a)
		if ip == nil || ip.To4() == nil {
			return fmt.Errorf("%q is not an IPv4 address — usage: bzpanel stale-ips [--apply] [<old-ip>...]", a)
		}
		named = append(named, ip.String())
	}
	cfg := config.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()
	encKey, err := crypto.LoadKey(cfg.AppEncryptionKey)
	if err != nil {
		return fmt.Errorf("APP_ENCRYPTION_KEY: %w", err)
	}
	cfSvc := services.NewCloudflareService(db, encKey)
	cfSvc.SetAPIBase(cfg.CloudflareAPIBase)

	current, old := services.PanelServerIPs(ctx, db)
	if issues, err := services.CheckRegistryNameservers(ctx, db, true); err != nil {
		fmt.Printf("  ! could not check the registry: %v\n", err)
	} else if msg := services.RegistryNSMessage(issues); msg != "" {
		fmt.Printf("\n  !! %s\n\n", msg)
	}
	if current == "" {
		return fmt.Errorf("this panel's own IP is not recorded yet; start the panel once first")
	}
	for _, ip := range named {
		if ip == current {
			return fmt.Errorf("%s is this server's current IP", ip)
		}
		old[ip] = true
	}
	if len(old) == 0 {
		return fmt.Errorf("no former IP is known; name one: bzpanel stale-ips <old-ip>")
	}
	list, zoneErrs, err := cfSvc.StaleServerIPRecords(ctx, old, current)
	if err != nil {
		return err
	}
	dups := 0
	for _, r := range list {
		what := "only this old IP — change it yourself if the site is on this server"
		if r.Fixable() {
			dups++
			what = "old duplicate (the name also has " + current + ")"
			if !r.Duplicate {
				what = "mail host — will be changed to " + current
			}
		}
		fmt.Printf("  %-44s %-16s %s\n", r.Name, r.IP, what)
	}
	for _, e := range zoneErrs {
		fmt.Printf("  ! could not check %v\n", e)
	}
	fmt.Printf("\n%d record(s) on an old IP, %d of them can be fixed\n", len(list), dups)
	if dups == 0 {
		return nil
	}
	if !apply {
		fmt.Println("Nothing was changed. Run again with --apply to fix them.")
		return nil
	}
	blob, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	backup := fmt.Sprintf("/root/bzpanel-stale-ips-%d.json", time.Now().Unix())
	if err := os.WriteFile(backup, blob, 0o600); err != nil {
		return fmt.Errorf("could not save a copy first, so nothing was changed: %w", err)
	}
	removed, err := cfSvc.FixStaleIPRecords(ctx, list, current)
	fmt.Printf("✓ fixed %d record(s); copy saved in %s\n", len(removed), backup)
	if err != nil {
		return err
	}
	if _, err := services.RememberFormerServerIPs(ctx, db, named, "stale-ips"); err != nil {
		return fmt.Errorf("records fixed, but the old IP could not be remembered: %w", err)
	}
	return nil
}

// cmdMailCleanup lists, and with --apply removes, the mail records the panel once
// generated for subdomains that have no mail. Listing is the default because the
// SPF also covers mail an app sends as @subdomain, which the panel cannot see.
func cmdMailCleanup(args []string) error {
	apply := false
	for _, a := range args {
		if a != "--apply" {
			return fmt.Errorf("unknown argument %q — usage: bzpanel mail-cleanup [--apply]", a)
		}
		apply = true
	}
	cfg := config.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()
	dnsSvc := services.NewDNSService(db)
	cfgSvc := services.NewConfigService(db, cfg.JWTSecret)
	dnsSvc.SetMailHostnameResolver(func() string { return cfgSvc.GetMailHostname(context.Background()) })
	dnsSvc.SetServerIPResolver(func() string { return cfg.ServerIP })

	list, err := dnsSvc.UnusedSubdomainMail(ctx)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		fmt.Println("✓ no unused mail records")
		return nil
	}
	for _, u := range list {
		fmt.Printf("  %-28s %-4s %-32s %s\n", u.Zone, u.Record.Type, u.Record.Name, u.Record.Value)
	}
	fmt.Printf("\n%d unused mail record(s)\n", len(list))
	if !apply {
		fmt.Println("Nothing was changed. If an app sends mail as @<one of these names>, turn on mail for")
		fmt.Println("that subdomain first (Domains → Enable Mail). Then run: bzpanel mail-cleanup --apply")
		return nil
	}
	blob, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}
	backup := fmt.Sprintf("/root/bzpanel-mail-cleanup-%d.json", time.Now().Unix())
	if err := os.WriteFile(backup, blob, 0o600); err != nil {
		return fmt.Errorf("could not save a copy first, so nothing was removed: %w", err)
	}
	n, err := dnsSvc.RemoveUnusedMailRecords(ctx, list)
	fmt.Printf("✓ removed %d record(s); copy saved in %s\n", n, backup)
	fmt.Println("ℹ Copies already at Cloudflare stay there; delete those in the Cloudflare dashboard.")
	return err
}

// cmdHealUnitLimits writes a systemd drop-in raising LimitNOFILE/TasksMax for
// every panel-managed app unit (sp-proj-*, sp-app-*), reloads systemd, and
// restarts the units that are currently running so the new limits take effect,
// and ensures nginx.conf carries worker_rlimit_nofile. Logic lives in
// agent.EnsureUnitLimits / agent.EnsureNginxFDLimit (shared with the
// post-transfer rehydrate). Unit files are never rewritten. Idempotent.
func cmdHealUnitLimits(args []string) error {
	ctx := context.Background()
	restart := false
	for _, a := range args {
		if a == "--restart" {
			restart = true
		}
	}
	fmt.Println("→ raising LimitNOFILE/TasksMax on sp-proj-*/sp-app-* units (systemd drop-in)…")
	r, err := agent.EnsureUnitLimits(ctx, restart)
	if r != nil {
		for _, m := range r.Messages {
			fmt.Printf("  ! %s\n", m)
		}
		fmt.Println("─── heal-unit-limits summary ───")
		fmt.Printf("  drop-ins written: %d\n  restarted: %d\n  skipped (already fixed / not running / failed): %d\n  failed: %d\n",
			r.Healed, r.Restarted, r.Skipped, r.Failed)
		if restart {
			fmt.Println("  --restart: running units still below target were restarted (apps were briefly interrupted).")
		} else {
			fmt.Println("  No app was restarted: the limits apply on each app's next redeploy/restart.")
			fmt.Println("  Run with --restart to apply now (interrupts running apps).")
		}
	}
	if err != nil {
		fmt.Printf("  ! unit limits: %v\n", err)
	}
	fmt.Println("→ ensuring nginx worker_rlimit_nofile (nginx -t guarded)…")
	changed, nerr := agent.EnsureNginxFDLimit(ctx)
	switch {
	case nerr != nil:
		fmt.Printf("  ! nginx: %v\n", nerr)
	case changed:
		fmt.Println("  ✓ nginx.conf updated (backup kept) + nginx reloaded")
	default:
		fmt.Println("  ✓ nginx.conf already has worker_rlimit_nofile")
	}
	if err != nil {
		return err
	}
	return nerr
}

// cmdDefaultPages (re)installs the branded default pages fleet-wide and
// retrofits EXISTING sites: it writes the error-page set + nginx snippets,
// adds the error-page include to every already-created site vhost (safe,
// nginx-validated, rolled back on any failure), and upgrades old default
// "Welcome" placeholders to the branded welcome page (real customer content
// left untouched). Run from the deploy + usable ad-hoc over SSH. Picks up the
// welcome logo configured in the CMS (branding.welcome_logo_data_url).
func cmdDefaultPages() error {
	cfg := config.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	welcomeLogo := ""
	if b, berr := services.NewBrandingService(db).Get(ctx); berr == nil && b != nil {
		welcomeLogo = b.WelcomeLogoDataURL
	}

	fmt.Println("→ writing branded error pages + welcome logo + nginx snippets…")
	if err := agent.EnsureDefaultWebAssets(ctx, welcomeLogo); err != nil {
		return fmt.Errorf("ensure default web assets: %w", err)
	}
	fmt.Printf("✓ error pages in %s + snippets installed\n", agent.ErrorPagesDir)

	fmt.Println("→ retrofitting existing site vhosts with the error-page include…")
	up, sk, err := agent.ApplyErrorPagesToExistingVhosts(ctx, welcomeLogo)
	if err != nil {
		return fmt.Errorf("apply error pages to vhosts: %w", err)
	}
	fmt.Printf("✓ vhosts updated=%d skipped=%d\n", up, sk)

	fmt.Println("→ retrofitting existing :443 vhosts with the TLS-hardening include…")
	sup, ssk, err := agent.ApplySSLHardeningToExistingVhosts(ctx)
	if err != nil {
		return fmt.Errorf("apply ssl hardening to vhosts: %w", err)
	}
	fmt.Printf("✓ TLS-hardened vhosts updated=%d skipped=%d\n", sup, ssk)

	fmt.Println("→ upgrading old default welcome pages on existing domains…")
	wup, wsc, err := agent.UpgradeDefaultWelcomePages(ctx)
	if err != nil {
		return fmt.Errorf("upgrade welcome pages: %w", err)
	}
	fmt.Printf("✓ welcome pages upgraded=%d (scanned=%d)\n", wup, wsc)
	return nil
}

// cmdHealTenants repairs tenant_id integrity on the LOCAL panel db
// (TransferService.HealTenantIntegrity): it enforces the invariant that a tenant
// root (vendor_owner/vendor_admin) carries tenant_id == its own _id, and re-points
// every child row (projects, domains, project_services, databases, apps,
// wordpress) whose tenant_id no longer resolves to its owner's tenant.
//
// Fixes the "projects/domains missing from a vendor's view after migration"
// symptom, which happens when a migration (especially onto a re-seeded box, or a
// box migrated repeatedly) leaves tenant roots pointing at a stale previous-install
// id and every child inheriting it. Source-independent, idempotent, conservative
// (never touches a tenant that already resolves). Runs automatically at the end of
// every Sync Panel Records pass; this is the manual/standalone entry point.
func cmdHealTenants(_ []string) error {
	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	transferSvc := services.NewTransferService(db, cfg.ServerIP, cfg.Domain)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	sum, err := transferSvc.HealTenantIntegrity(ctx)
	if err != nil {
		return fmt.Errorf("heal-tenants: %w", err)
	}

	fmt.Println()
	fmt.Println("─── heal-tenants summary ───")
	total := 0
	for k, v := range sum {
		fmt.Printf("  %-28s %d\n", k+":", v)
		total += v
	}
	if total == 0 {
		fmt.Println("  nothing to fix — every tenant reference already resolves.")
	}
	fmt.Printf("\n✓ Tenant integrity heal complete (%d reference(s) corrected).\n", total)
	return nil
}

// cmdResyncUsers re-mirrors the SOURCE panel's user roster onto this destination
// and heals tenant integrity (TransferService.ResyncUsersFromSource). It recovers
// accounts an older, buggy migration dropped — e.g. the pre-v3.1.224 deletion of
// "<username>@localhost" hosting-account customers — WITHOUT re-copying files,
// touching DNS, or cutting over the IP. Upsert-by-email, never deletes a
// destination account, idempotent.
//
// The SOURCE root password is read from the BZ_SRC_PASS environment variable so
// it never lands on the command line / in `ps`.
func cmdResyncUsers(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: BZ_SRC_PASS=<source-root-pass> bzpanel resync-users <source-ip> [ssh-port]")
	}
	host := strings.TrimSpace(args[0])
	port := 22
	if len(args) > 1 {
		if p, e := strconv.Atoi(strings.TrimSpace(args[1])); e == nil && p > 0 {
			port = p
		}
	}
	pass := os.Getenv("BZ_SRC_PASS")
	if strings.TrimSpace(pass) == "" {
		return fmt.Errorf("set the source root password in the BZ_SRC_PASS environment variable (kept off the command line)")
	}

	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	transferSvc := services.NewTransferService(db, cfg.ServerIP, cfg.Domain)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()

	fmt.Printf("Re-mirroring users from source %s:%d …\n", host, port)
	sum, err := transferSvc.ResyncUsersFromSource(ctx, host, port, "root", pass)
	if err != nil {
		return fmt.Errorf("resync-users: %w", err)
	}

	fmt.Println()
	fmt.Println("─── resync-users summary ───")
	fmt.Printf("  accounts mirrored:   %v\n", sum["accounts_mirrored"])
	fmt.Printf("  tenant refs healed:  %v\n", sum["tenant_refs_healed"])
	if emails, ok := sum["emails"].([]string); ok {
		fmt.Printf("  roster (%d): %s\n", len(emails), strings.Join(emails, ", "))
	}
	fmt.Printf("  job id:              %v\n", sum["job_id"])
	fmt.Println()
	fmt.Println("✓ User roster re-mirrored + tenant integrity healed. No files copied,")
	fmt.Println("  no DNS changed, no IP cutover — safe to re-run.")
	return nil
}

// cmdDiagMailLogin — pinpoint exactly which link in the IMAP-login
// chain is broken for a specific mailbox. Built for the post-transfer
// "I can't log into email/webmail" diagnostic. Pure read-only.
//
// Output is a checklist; every PASS/FAIL line maps to one of the
// system files / services dovecot needs in order to authenticate the
// mailbox. The first FAIL is almost always the root cause:
//
//   * Mongo row missing            → mailbox dropped during transfer
//                                    (re-run after deploying v3.1.50+)
//   * Password hash empty / no scheme prefix → dovecot will skip the
//                                    passdb line (mailbox unauthenticatable)
//   * /etc/dovecot/users line missing → RebuildMailboxMaps didn't run
//                                    or the mailbox row was added
//                                    AFTER the rebuild ran
//   * /etc/postfix/virtual_mailbox_maps line missing → inbound mail
//                                    bounces "user unknown" even
//                                    if IMAP login works
//   * /etc/postfix/virtual_mailbox_domains missing the domain →
//                                    postfix won't accept ANY mail
//                                    for the domain
//   * maildir directory missing    → dovecot may auto-create on
//                                    first auth (default) or refuse
//                                    access (depending on conf)
//   * vmail uid mismatch           → dovecot drops privs to the
//                                    hardcoded uid 5000 in
//                                    /etc/dovecot/users; if dest's
//                                    vmail has a different uid,
//                                    file ops fail post-auth
//   * dovecot service inactive     → IMAP "connection refused"
func cmdDiagMailLogin(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: bzpanel diag-mail-login <email>")
	}
	email := strings.TrimSpace(strings.ToLower(args[0]))
	if !strings.Contains(email, "@") {
		return fmt.Errorf("invalid email: %q", email)
	}
	parts := strings.SplitN(email, "@", 2)
	localPart, domain := parts[0], parts[1]

	cfg := config.Load()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("connect mongo: %w", err)
	}
	defer func() { _ = db.Client().Disconnect(context.Background()) }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	fmt.Println()
	fmt.Printf("─── mail-login diagnostics for %s ───\n", email)
	fmt.Println()

	pass := func(label, detail string) { fmt.Printf("  [PASS] %-44s %s\n", label, detail) }
	fail := func(label, detail string) { fmt.Printf("  [FAIL] %-44s %s\n", label, detail) }
	warn := func(label, detail string) { fmt.Printf("  [WARN] %-44s %s\n", label, detail) }
	failures := 0
	check := func(ok bool, label, okDetail, failDetail string) {
		if ok {
			pass(label, okDetail)
		} else {
			fail(label, failDetail)
			failures++
		}
	}

	// 1. Mongo mailbox row
	var mb bson.M
	mbErr := db.Collection("mailboxes").FindOne(ctx, bson.M{"email": email}).Decode(&mb)
	check(mbErr == nil, "mongo: mailbox row exists",
		fmt.Sprintf("found _id=%v", mb["_id"]),
		"no row in mailboxes collection — transfer dropped this mailbox; re-run after deploying v3.1.50+")
	if mbErr != nil {
		fmt.Println()
		fmt.Printf("  Cannot continue diagnostics without a Mongo row. Failures: %d\n", failures)
		return nil
	}

	// 2. Password hash field
	hash, _ := mb["password"].(string)
	hash = strings.TrimSpace(hash)
	check(hash != "", "mongo: password hash present",
		fmt.Sprintf("len=%d", len(hash)),
		"password field is empty — RebuildMailboxMaps will SKIP this mailbox; reset the password in the panel UI")

	// 2b. Hash scheme prefix (doveadm pw output starts with {SCHEME})
	if hash != "" {
		hasScheme := strings.HasPrefix(hash, "{") && strings.Contains(hash, "}")
		if hasScheme {
			pass("mongo: password has {SCHEME} prefix",
				hash[:strings.Index(hash, "}")+1])
		} else {
			warn("mongo: password has {SCHEME} prefix",
				"missing — dovecot will use default_pass_scheme; verify it matches the stored hash format")
		}
	}

	// 3. Domain row + dom.User (drives maildir path)
	var dom bson.M
	domErr := db.Collection("domains").FindOne(ctx, bson.M{"domain": domain}).Decode(&dom)
	check(domErr == nil, "mongo: domain row exists",
		fmt.Sprintf("user=%v", dom["user"]),
		fmt.Sprintf("no row for domain %q in domains collection — postfix virtual_mailbox_domains will lack this domain", domain))

	// 4. Compute expected maildir path
	domUser, _ := dom["user"].(string)
	var maildir string
	if domUser != "" {
		maildir = fmt.Sprintf("/home/%s/mail/%s/%s", domUser, domain, localPart)
	} else {
		maildir = fmt.Sprintf("/var/vmail/%s/%s", domain, localPart)
	}
	fmt.Printf("  [INFO] expected maildir path                  %s\n", maildir)

	// 5. /etc/dovecot/users line
	out, _ := exec.Command("grep", "-F", email+":", "/etc/dovecot/users").Output()
	dvLine := strings.TrimSpace(string(out))
	check(dvLine != "", "/etc/dovecot/users: line for this email",
		fmt.Sprintf("len=%d", len(dvLine)),
		"line missing — run `bzpanel heal-mailboxes` to rebuild from Mongo")

	// 6. /etc/postfix/virtual_mailbox_maps line
	out, _ = exec.Command("grep", "-F", email, "/etc/postfix/virtual_mailbox_maps").Output()
	pfLine := strings.TrimSpace(string(out))
	check(pfLine != "", "/etc/postfix/virtual_mailbox_maps: line",
		pfLine,
		"line missing — inbound mail will bounce 'user unknown'; run `bzpanel heal-mailboxes`")

	// 7. /etc/postfix/virtual_mailbox_domains
	out, _ = exec.Command("grep", "-E", "^"+regexp.QuoteMeta(domain)+"\\b", "/etc/postfix/virtual_mailbox_domains").Output()
	dnLine := strings.TrimSpace(string(out))
	check(dnLine != "", "/etc/postfix/virtual_mailbox_domains: domain",
		dnLine,
		"domain not declared — postfix will refuse all mail for the domain; run `bzpanel heal-mailboxes`")

	// 8. Maildir directory exists?
	mdInfo, mdErr := os.Stat(maildir)
	check(mdErr == nil, "filesystem: maildir directory exists",
		maildir,
		fmt.Sprintf("missing: %s — old mail did not transfer (deploy v3.1.51+) or RestoreEmail did not run", maildir))

	// 8b. Ownership via `stat` (works on Linux without syscall.Stat_t,
	// keeps this CLI cross-compilable on Windows dev boxes).
	if mdErr == nil && mdInfo.IsDir() {
		if out, err := exec.Command("stat", "-c", "%u:%g", maildir).Output(); err == nil {
			ownership := strings.TrimSpace(string(out))
			fmt.Printf("  [INFO] maildir uid:gid                        %s\n", ownership)
			if ownership != "5000:5000" {
				warn("maildir owned by vmail (uid:gid 5000)",
					"hardcoded line in /etc/dovecot/users uses 5000:5000; mismatch will cause post-auth file-access failures")
			} else {
				pass("filesystem: maildir owned by vmail",
					"uid:gid 5000")
			}
		}
		for _, sub := range []string{"cur", "new", "tmp"} {
			if _, e := os.Stat(maildir + "/" + sub); e == nil {
				pass("maildir: "+sub+"/ exists", "")
			} else {
				warn("maildir: "+sub+"/ exists",
					"missing — dovecot may auto-create on first auth")
			}
		}
	}

	// 9. Dovecot service state
	if out, err := exec.Command("systemctl", "is-active", "dovecot").Output(); err == nil {
		state := strings.TrimSpace(string(out))
		check(state == "active", "service: dovecot is active", state, state)
	}

	// 10. Postfix service state
	if out, err := exec.Command("systemctl", "is-active", "postfix").Output(); err == nil {
		state := strings.TrimSpace(string(out))
		check(state == "active", "service: postfix is active", state, state)
	}

	// 11. doveadm-auth dry-run is intentionally NOT performed — we don't
	// have the plaintext password here, only the hash. The operator can
	// run `doveadm auth test <email> <plaintext>` separately if needed.

	fmt.Println()
	if failures == 0 {
		fmt.Println("✓ all checks passed — IMAP login should work. If client still fails:")
		fmt.Println("  - confirm client is using the correct plaintext password")
		fmt.Println("  - check `journalctl -u dovecot -f` while attempting login for the auth-failure reason")
		fmt.Println("  - try: doveadm auth test <email> <plaintext>")
	} else {
		fmt.Printf("✗ %d check(s) failed — fix the FIRST FAIL above (it usually triggers the others)\n", failures)
	}
	return nil
}

// ---------------------------------------------------------------------------
// mail-ssl — issue LE cert for mail.<domain> + wire SNI dispatch
// ---------------------------------------------------------------------------
//
// Why this exists: install.sh ships Postfix + Dovecot with the Ubuntu
// snake-oil cert (CN = system hostname, self-signed). Strict mail
// clients — Gmail's "Send mail as", Outlook 365, modern Thunderbird
// — abort BEFORE sending AUTH credentials when the TLS cert
// hostname doesn't match the connection target AND the chain is
// untrusted. Result: "Authentication error. Check your username and
// password" — even when the credentials are correct. Roundcube
// auto-login keeps working because it talks to localhost:143 with
// TLS verification disabled, so the cert is never validated.
//
// Fix: issue a real Let's Encrypt cert covering mail.<domain> via
// the existing webroot challenge, then wire Postfix's
// tls_server_sni_maps + Dovecot's local_name SNI dispatch so the
// right cert is served per connection target. Multi-tenant safe —
// each domain gets its own entry, no cross-tenant cert leakage.
//
// Idempotent — re-running on an already-configured domain refreshes
// the cert (certbot is itself idempotent) and re-asserts the SNI
// entries (which are dedup-checked before append).
//
// Pre-flight checks:
//   - mail.<domain> A record points at this server's public IP
//     (otherwise the HTTP-01 challenge times out and certbot fails)
//   - port 80 is open (already true on every install.sh-provisioned
//     box; the panel's nginx already serves /.well-known)

func cmdMailSSL(args []string) error {
	if len(args) < 1 {
		return errors.New("usage: bzpanel mail-ssl <domain>  (issues LE cert for mail.<domain> and wires Postfix/Dovecot SNI)")
	}
	domain := strings.TrimSpace(args[0])
	domain = strings.TrimSuffix(strings.TrimPrefix(domain, "mail."), ".")
	if !validDomain(domain) {
		return fmt.Errorf("invalid domain: %q", domain)
	}
	mailHost := "mail." + domain
	fmt.Printf("→ wiring mail SSL for %s\n", mailHost)

	cfg := config.Load()
	email := ""
	if owner, err := findSuperAdmin(cfg); err == nil {
		email = owner.email
	}
	if email == "" {
		email = "admin@" + domain
	}

	// Fast path: cert already on disk (e.g. transferred from a previous
	// server, or hand-issued out-of-band). Skip the DNS pre-flight,
	// nginx helper-vhost write, and certbot call — jump straight to
	// the postfix/dovecot SNI wire-up. This makes mail-ssl idempotent
	// in the post-transfer scenario where DNS still points at the
	// SOURCE server but the cert files have already been copied to
	// this box. Operator (or the transfer pipeline) just needs the
	// SNI map + dovecot config + renewal hook in place.
	certPath := fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", mailHost)
	keyPath := fmt.Sprintf("/etc/letsencrypt/live/%s/privkey.pem", mailHost)
	if fi, err := os.Stat(certPath); err == nil && fi.Size() > 0 {
		fmt.Printf("→ existing cert found at %s — skipping DNS check + certbot, just wiring SNI\n", certPath)
		if err := postfixSNIUpsert(mailHost, certPath, keyPath); err != nil {
			return fmt.Errorf("postfix sni: %w", err)
		}
		if err := dovecotSNIUpsert(mailHost, certPath, keyPath); err != nil {
			return fmt.Errorf("dovecot sni: %w", err)
		}
		fmt.Println("→ reloading postfix")
		if err := run("postmap", "-F", "hash:/etc/postfix/sni-map"); err != nil {
			return fmt.Errorf("postmap -F: %w", err)
		}
		_ = run("systemctl", "reload", "postfix")
		fmt.Println("→ reloading dovecot")
		_ = run("systemctl", "reload", "dovecot")
		_ = writeMailSSLRenewHook()
		fmt.Println()
		fmt.Println("✓ mail SSL re-wired for", mailHost, "(cert already present)")
		return nil
	}

	// Pre-flight: resolve mail.<domain> against PUBLIC DNS (1.1.1.1)
	// and compare to this server's public IP. The HTTP-01 challenge
	// the certbot run below performs is initiated by Let's Encrypt
	// — it resolves the hostname publicly and tries to fetch the
	// challenge file from THAT IP. If mail.<domain> is parked on a
	// different host, certbot fails after a 30+ second wait with a
	// generic "unauthorized 404" that doesn't make the cause
	// obvious. Catching this up-front saves the operator a retry
	// cycle and produces a clearly-actionable error.
	publicIP := strings.TrimSpace(cfg.ServerIP)
	if publicIP != "" {
		out, err := exec.Command("dig", "+short", "+time=3", "+tries=1", "@1.1.1.1", "A", mailHost).Output()
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			resolved := []string{}
			for _, l := range lines {
				l = strings.TrimSpace(l)
				if l != "" {
					resolved = append(resolved, l)
				}
			}
			if len(resolved) == 0 {
				return fmt.Errorf("public DNS resolution for %s returned no A records — set an A record pointing at %s before re-running",
					mailHost, publicIP)
			}
			matched := false
			for _, r := range resolved {
				if r == publicIP {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf("public DNS for %s resolves to %v but this server's IP is %s — the LE HTTP-01 challenge would land on the wrong host. Update the A record at your DNS provider, wait for propagation, then re-run",
					mailHost, resolved, publicIP)
			}
			fmt.Printf("→ DNS check ok: %s → %s\n", mailHost, publicIP)
		}
		// If `dig` is unavailable we just skip the pre-flight. certbot
		// will still produce its own (less-friendly) error.
	}

	// 1. Ensure the webroot dir certbot uses for HTTP-01 exists.
	if err := os.MkdirAll("/var/www/certbot/.well-known/acme-challenge", 0o755); err != nil {
		return fmt.Errorf("prepare webroot: %w", err)
	}

	// 1b. Write an nginx helper vhost for `mail.<domain>` on port 80 so
	//     Let's Encrypt's HTTP-01 challenge finds the token. Without
	//     this, nginx has no `server_name mail.<domain>` block — the
	//     panel vhost rejects unmatched Host: headers with 404, and
	//     customer-domain vhosts only know <domain> + www.<domain>.
	//     LE's GET hits "Invalid response: 404" and certbot exits.
	//
	//     The helper vhost stays in place after issuance — it serves
	//     ACME renewals on the same path (no manual step on each
	//     renewal) and 301-redirects everything else to https://, so
	//     visitors who type http://mail.<domain> in a browser land on
	//     a sane HTTPS endpoint instead of a 404.
	if err := writeMailHelperVhost(mailHost); err != nil {
		return fmt.Errorf("write mail.<domain> helper vhost: %w", err)
	}
	if err := run("nginx", "-t"); err != nil {
		return fmt.Errorf("nginx -t failed after writing mail-helper vhost: %w", err)
	}
	if err := run("systemctl", "reload", "nginx"); err != nil {
		return fmt.Errorf("nginx reload: %w", err)
	}

	// 2. Issue (or renew) the cert. --cert-name pins the cert lineage
	//    to mail.<domain> so renewals stay isolated from the website
	//    cert. Certbot is idempotent — already-fresh certs are a no-op.
	fmt.Printf("→ certbot certonly --webroot -d %s\n", mailHost)
	if err := run("certbot", "certonly", "--webroot",
		"-w", "/var/www/certbot",
		"--cert-name", mailHost,
		"-d", mailHost,
		"--non-interactive", "--agree-tos",
		"-m", email,
	); err != nil {
		return fmt.Errorf("certbot failed for %s — verify the A record for %s points at this server and port 80 is reachable: %w", mailHost, mailHost, err)
	}
	// certPath / keyPath already declared at the top of this function
	// (fast-path early-return uses the same paths). Reuse them here.

	// 3. Postfix SNI dispatch. tls_server_sni_maps reads a hash:map
	//    keyed on the SNI hostname; value is `<cert>,<key>`.
	if err := postfixSNIUpsert(mailHost, certPath, keyPath); err != nil {
		return fmt.Errorf("postfix sni: %w", err)
	}

	// 4. Dovecot SNI dispatch. local_name { <host> { ssl_cert ssl_key } }
	//    blocks select the per-host cert at TLS handshake time. We
	//    accumulate them in a single file (99-panel-mail-sni.conf)
	//    so re-issues stay confined to one append point.
	if err := dovecotSNIUpsert(mailHost, certPath, keyPath); err != nil {
		return fmt.Errorf("dovecot sni: %w", err)
	}

	// 5. Reload — both daemons pick up the new map / config without
	//    a full restart.
	//
	//    CRITICAL: postmap -F. The `-F` (file-content) flag tells
	//    postmap that the map's value column is a comma-separated
	//    list of file paths whose contents should be read in and
	//    embedded base64-encoded into the .db. This is the format
	//    `tls_server_sni_maps` actually expects — without -F, Postfix
	//    treats the literal "/etc/letsencrypt/live/.../fullchain.pem,
	//    .../privkey.pem" as base64-encoded data and fails with
	//    "malformed BASE64 value".
	fmt.Println("→ reloading postfix")
	if err := run("postmap", "-F", "hash:/etc/postfix/sni-map"); err != nil {
		return fmt.Errorf("postmap -F: %w", err)
	}
	if err := run("systemctl", "reload", "postfix"); err != nil {
		return fmt.Errorf("postfix reload: %w", err)
	}
	fmt.Println("→ reloading dovecot")
	if err := run("systemctl", "reload", "dovecot"); err != nil {
		return fmt.Errorf("dovecot reload: %w", err)
	}

	// 6. Renewal hook. certbot auto-renews the cert via its system
	//    timer, but the renewed PEM has to be re-embedded into the
	//    Postfix SNI map (base64 contents change) and Dovecot needs
	//    a reload to pick up new key material. Drop a deploy hook
	//    that runs both — certbot's renewal-hooks/deploy/* scripts
	//    are invoked AFTER a successful renewal.
	if err := writeMailSSLRenewHook(); err != nil {
		// Non-fatal: cert is issued and live. The hook is for
		// future renewals; if we can't write it, the operator just
		// needs to re-run `bzpanel mail-ssl` after renewals.
		fmt.Printf("  ! couldn't install renewal hook (%v); re-run bzpanel mail-ssl after each renewal\n", err)
	}

	fmt.Println()
	fmt.Println("✓ mail SSL configured for", mailHost)
	fmt.Println("  Postfix + Dovecot will now serve a Let's Encrypt cert when clients")
	fmt.Println("  connect with SNI=" + mailHost + ". Strict clients (Gmail / Outlook 365)")
	fmt.Println("  should now accept credentials and authenticate normally.")
	fmt.Println("  Username for IMAP/SMTP: the FULL email address (e.g., user@" + domain + ").")
	return nil
}

// postfixSNIUpsert appends or refreshes a `tls_server_sni_maps` entry
// for `host` and ensures the postconf wiring is in place.
//
// CRITICAL value-column order: PRIVATE KEY first, then certificate
// chain. Postfix's SNI loader requires this; with cert-first it
// rejects the row at handshake time with
//     warning: error loading chain from SNI data for <host>: key not first
//     warning: aborting TLS handshake
// — silently dropping the connection. The format is:
//
//	mail.example.com /etc/letsencrypt/live/mail.example.com/privkey.pem,/etc/letsencrypt/live/mail.example.com/fullchain.pem
//
// One line per host. Postfix's hash table holds thousands of these
// without measurable lookup cost, so the file just grows additively.
func postfixSNIUpsert(host, cert, key string) error {
	const sniFile = "/etc/postfix/sni-map"
	// Key path first, then full-chain path. Reversed in v3.0.38 from
	// the v3.0.34 "cert,key" order which Postfix rejected.
	value := key + "," + cert
	line := host + " " + value

	// Read existing file (best-effort — empty file is fine).
	b, _ := os.ReadFile(sniFile)
	src := string(b)

	out := []string{}
	replaced := false
	for _, ln := range strings.Split(src, "\n") {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) > 0 && fields[0] == host {
			// Replace the existing entry so renewed paths stay accurate.
			out = append(out, line)
			replaced = true
			continue
		}
		out = append(out, ln)
	}
	if !replaced {
		out = append(out, line)
	}
	body := strings.Join(out, "\n") + "\n"
	if err := os.WriteFile(sniFile, []byte(body), 0o644); err != nil {
		return err
	}

	// Ensure Postfix is told to read the map. postconf is idempotent
	// — re-setting an already-correct value is a no-op.
	if err := run("postconf", "-e",
		"tls_server_sni_maps=hash:"+sniFile,
		"smtpd_tls_chain_files=", // empty so per-SNI cert wins
	); err != nil {
		return err
	}
	return nil
}

// dovecotSNIUpsert maintains a single conf.d/99-panel-mail-sni.conf
// file with one `local_name { <host> { ... } }` block per provisioned
// mail domain. Idempotent — replacing an existing block instead of
// appending duplicates.
func dovecotSNIUpsert(host, cert, key string) error {
	const sniConf = "/etc/dovecot/conf.d/99-panel-mail-sni.conf"
	header := "# Managed by Betazen Server Panel — do not hand-edit.\n# One local_name block per mail.<domain> with its own LE cert.\n# Updated by `bzpanel mail-ssl <domain>`.\n\n"

	b, _ := os.ReadFile(sniConf)
	src := string(b)
	if !strings.HasPrefix(src, "# Managed by Betazen Server Panel") {
		// Fresh file — start with our header.
		src = header
	}

	// Parse out any existing block for this host. local_name blocks
	// are line-delimited with brace nesting; a regex-free split on the
	// `local_name <host> {` opener is enough for our shape.
	openTag := "local_name " + host + " {"
	if idx := strings.Index(src, openTag); idx >= 0 {
		// Find matching closing brace by walking the rest of the
		// string. Our blocks are always shallow (one level of
		// nesting under local_name), so a simple counter works.
		rest := src[idx:]
		depth := 0
		end := -1
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case '{':
				depth++
			case '}':
				depth--
				if depth == 0 {
					end = i
					break
				}
			}
			if end >= 0 {
				break
			}
		}
		if end > 0 {
			src = src[:idx] + src[idx+end+1:]
			src = strings.TrimRight(src, "\n") + "\n\n"
		}
	}

	block := fmt.Sprintf(`local_name %s {
  ssl_cert = <%s
  ssl_key  = <%s
}
`, host, cert, key)

	out := strings.TrimRight(src, "\n") + "\n\n" + block
	return os.WriteFile(sniConf, []byte(out), 0o644)
}

// writeMailHelperVhost lays down an nginx server block on port 80 for
// `mail.<domain>`. Two responsibilities:
//
//  1. Serve `/.well-known/acme-challenge/*` from `/var/www/certbot`
//     so Let's Encrypt's HTTP-01 challenge succeeds (now and on every
//     renewal — certbot's renewal cron hits the same path).
//  2. 301 everything else to `https://mail.<domain>` so a human typing
//     `http://mail.<domain>` in a browser lands somewhere sane instead
//     of a 404.
//
// Idempotent: re-running on an already-configured host overwrites the
// file with the same content, so cert renewals don't accumulate cruft.
// File path is `/etc/nginx/sites-available/mail-<domain>`, symlinked
// into `sites-enabled` so Debian/Ubuntu's stock include picks it up.
func writeMailHelperVhost(mailHost string) error {
	body := fmt.Sprintf(`# Managed by bzpanel — do not hand-edit; run `+"`"+`bzpanel mail-ssl <domain>`+"`"+`.
# Lets Encrypt HTTP-01 + 301-to-HTTPS for %s.
server {
    listen 80;
    listen [::]:80;
    server_name %s;

    location ^~ /.well-known/acme-challenge/ {
        root /var/www/certbot;
        default_type "text/plain";
        allow all;
    }

    location / {
        return 301 https://$host$request_uri;
    }
}
`, mailHost, mailHost)

	available := "/etc/nginx/sites-available/mail-" + mailHost
	enabled := "/etc/nginx/sites-enabled/mail-" + mailHost

	if err := os.WriteFile(available, []byte(body), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", available, err)
	}
	// Idempotent symlink — Lstat guards against re-creating an
	// existing valid symlink and against accidentally pointing the
	// symlink at a different target if one of the paths changes
	// later.
	if _, err := os.Lstat(enabled); os.IsNotExist(err) {
		if err := os.Symlink(available, enabled); err != nil {
			return fmt.Errorf("symlink %s -> %s: %w", enabled, available, err)
		}
	}
	return nil
}

// cmdMailSSLSweep walks every panel-tracked domain and runs mail-ssl
// for each. Designed to be cron-safe: idempotent (already-wired
// domains hit the fast-path early-return), skips domains whose
// public DNS for mail.<domain> doesn't resolve to this server (the
// pre-flight check inside cmdMailSSL handles that with a clear
// error), and never blocks for long because cmdMailSSL itself is
// fast on the steady-state path.
//
// Why a sweep is necessary: when an operator adds a new domain in
// the panel, the panel writes mail.<domain> A record into pdns
// immediately, but PUBLIC resolvers haven't seen it yet — the SOA
// TTL controls propagation, typically 1 hour. So a synchronous
// mail-ssl call right after domain create would fail the DNS
// pre-flight on a cold cache. The sweep catches up over time:
// cron runs it hourly; whenever public DNS lights up for a
// domain, the next sweep pass wires mail-ssl for it. Operator
// intervention is no longer needed.
//
// Reports a summary count at the end. Per-domain failures don't
// abort the sweep — every domain gets its own attempt.
func cmdMailSSLSweep() error {
	cfg := config.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	db, err := database.Connect(cfg)
	if err != nil {
		return fmt.Errorf("mongo connect: %w", err)
	}
	defer database.Disconnect()

	cur, err := db.Collection("domains").Find(ctx, bson.M{})
	if err != nil {
		return fmt.Errorf("list domains: %w", err)
	}
	defer cur.Close(ctx)

	var domains []string
	for cur.Next(ctx) {
		var d struct {
			Domain string `bson:"domain"`
		}
		if cur.Decode(&d) == nil && d.Domain != "" {
			domains = append(domains, d.Domain)
		}
	}
	fmt.Printf("→ %d domains to scan\n", len(domains))

	var (
		alreadyWired int
		newlyWired   int
		dnsNotReady  int
		failed       int
	)
	for _, domain := range domains {
		// Skip apex domains where mail. would be silly (e.g. itself
		// has 'mail.' prefix). The cleanest filter: skip any domain
		// that already starts with 'mail.' OR is itself a label
		// pattern that doesn't make sense for mail-SSL. For now
		// just skip mail.* domains; everything else gets a try.
		if strings.HasPrefix(domain, "mail.") {
			continue
		}
		mailHost := "mail." + domain
		certPath := fmt.Sprintf("/etc/letsencrypt/live/%s/fullchain.pem", mailHost)
		// If cert already exists, the fast-path inside cmdMailSSL
		// will just re-assert the SNI wiring (cheap; no network).
		if fi, statErr := os.Stat(certPath); statErr == nil && fi.Size() > 0 {
			if err := cmdMailSSL([]string{domain}); err == nil {
				alreadyWired++
			} else {
				failed++
				fmt.Printf("  ! %s: re-wire failed: %v\n", domain, err)
			}
			continue
		}
		// No cert yet — try the full path. cmdMailSSL's DNS
		// pre-flight will refuse if public DNS isn't ready; we
		// classify that as "not yet ready" rather than a failure.
		err := cmdMailSSL([]string{domain})
		if err == nil {
			newlyWired++
			fmt.Printf("  + wired mail SSL for %s\n", domain)
		} else if strings.Contains(err.Error(), "public DNS") {
			dnsNotReady++
		} else {
			failed++
			fmt.Printf("  ! %s: %v\n", domain, err)
		}
	}

	fmt.Println()
	fmt.Println("─── mail-ssl sweep summary ───")
	fmt.Printf("  already-wired (re-asserted) : %d\n", alreadyWired)
	fmt.Printf("  newly wired                 : %d\n", newlyWired)
	fmt.Printf("  skipped (DNS not ready yet) : %d\n", dnsNotReady)
	fmt.Printf("  failures                    : %d\n", failed)
	return nil
}

// writeMailSSLRenewHook drops a script into certbot's deploy-hooks
// directory so that every successful cert renewal automatically:
//
//   1. re-runs `postmap -F hash:/etc/postfix/sni-map` — the SNI map
//      embeds the PEM contents base64-encoded; renewed certs have new
//      bytes, so the .db has to be rebuilt. Without this, Postfix
//      keeps serving the OLD (now-expired) cert until someone
//      manually re-runs `bzpanel mail-ssl <domain>`.
//   2. reloads postfix + dovecot so both daemons pick up the new
//      key material.
//
// certbot runs every renewal-hooks/deploy/* script after a successful
// renewal of ANY cert. We don't gate on which cert renewed because the
// postmap rebuild + reloads are cheap — running them on every renewal
// (web, mail, panel) is harmless and keeps the logic trivial.
//
// Idempotent: re-writes the file with identical content on every
// invocation. Path: /etc/letsencrypt/renewal-hooks/deploy/bzpanel-mail-sni.sh.
func writeMailSSLRenewHook() error {
	const hookDir = "/etc/letsencrypt/renewal-hooks/deploy"
	const hookPath = hookDir + "/bzpanel-mail-sni.sh"
	if err := os.MkdirAll(hookDir, 0o755); err != nil {
		return err
	}
	body := `#!/bin/sh
# Managed by bzpanel — do not hand-edit. Runs after every certbot deploy
# (renewal or first issuance). Rebuilds the Postfix SNI map and reloads
# Postfix + Dovecot so the renewed cert is served on the next connection.
set -e
if [ -f /etc/postfix/sni-map ]; then
    postmap -F hash:/etc/postfix/sni-map || true
    systemctl reload postfix || true
fi
if [ -f /etc/dovecot/conf.d/99-panel-mail-sni.conf ]; then
    systemctl reload dovecot || true
fi
`
	return os.WriteFile(hookPath, []byte(body), 0o755)
}

// dedupePasswdFile rewrites `path` so only the LAST line for each key
// survives (most recent write wins, which matches the intent — the
// operator's most recent password rotation should be authoritative).
// `sep` is the field separator used to extract the key:
//
//   - ":" for /etc/dovecot/users (passwd-style)
//   - ""  for whitespace-separated files (postfix virtual_mailbox_maps)
//
// Empty / comment lines pass through unchanged. Atomic write via
// rename so a crash mid-write doesn't leave the file half-rewritten.
// Permissions on the written file mirror the source (best-effort —
// we don't lose the dovecot:dovecot 0640 ownership the panel cares
// about).
func dedupePasswdFile(path, sep string) (int, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	srcLines := strings.Split(string(b), "\n")

	// First pass — record the LAST line index for each key.
	lastIdx := make(map[string]int)
	keyAt := make([]string, len(srcLines))
	for i, ln := range srcLines {
		t := strings.TrimSpace(ln)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		var key string
		if sep == "" {
			fields := strings.Fields(t)
			if len(fields) == 0 {
				continue
			}
			key = fields[0]
		} else {
			idx := strings.Index(t, sep)
			if idx < 0 {
				continue
			}
			key = t[:idx]
		}
		keyAt[i] = key
		lastIdx[key] = i
	}

	// Second pass — keep a line if it has no key, OR its key's last
	// occurrence IS this line. Anything earlier is a stale duplicate.
	out := make([]string, 0, len(srcLines))
	dupes := 0
	for i, ln := range srcLines {
		key := keyAt[i]
		if key == "" {
			out = append(out, ln)
			continue
		}
		if lastIdx[key] == i {
			out = append(out, ln)
		} else {
			dupes++
		}
	}
	if dupes == 0 {
		return 0, nil
	}

	// Atomic write — preserve the file's mode + ownership so dovecot's
	// 0640 user:dovecot:dovecot doesn't get reset to root:root 0644.
	stat, statErr := os.Stat(path)
	tmp := path + ".bzpanel-heal.tmp"
	if err := os.WriteFile(tmp, []byte(strings.Join(out, "\n")), 0600); err != nil {
		return 0, err
	}
	if statErr == nil {
		_ = os.Chmod(tmp, stat.Mode())
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return 0, err
	}
	// Preserve owner via shell `chown --reference=...` against the
	// pre-existing file. We can't use syscall.Stat_t for the uid/gid
	// because Windows builds (dev) lack the type, and we want bzpanel
	// to cross-compile cleanly. Linux has /etc/dovecot/users owned by
	// dovecot:dovecot 0640 — losing that ownership means dovecot's
	// daemon can no longer read its own passwd file, which would be a
	// worse bug than the one we're fixing. The shell-out runs only on
	// the production Linux target via run() (cross-compile is fine; the
	// command is just never invoked on a Windows dev box).
	if statErr == nil {
		// chown by name, hard-coded to the canonical owner for each
		// known path. This matches what install.sh sets and what
		// EmailService maintains via its `touch && chgrp dovecot`
		// helper. Other paths that pass through this helper would
		// need their own case branch, but today only dovecot users +
		// postfix maps go through here.
		switch path {
		case "/etc/dovecot/users":
			_ = exec.Command("chown", "dovecot:dovecot", path).Run()
			_ = exec.Command("chmod", "0640", path).Run()
		case "/etc/postfix/virtual_mailbox_maps":
			_ = exec.Command("chown", "root:root", path).Run()
			_ = exec.Command("chmod", "0644", path).Run()
		}
	}
	fmt.Printf("  - %s: removed %d duplicate row(s)\n", path, dupes)
	return dupes, nil
}

// readEnv parses a simple shell-style `.env` file (KEY=VALUE per line,
// optional surrounding quotes) into a map. No interpolation, no
// `export` prefix handling — matches what install.sh and config.Load
// expect.
func readEnv(path string) (map[string]string, error) {
	out := map[string]string{}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:eq])
		v := strings.TrimSpace(line[eq+1:])
		v = strings.Trim(v, `"'`)
		out[k] = v
	}
	return out, nil
}

// mongoUserFromURI extracts the username from a mongo URI. Returns ""
// when the URI lacks credentials (which is itself a misconfiguration
// for our use case).
func mongoUserFromURI(uri string) string {
	m := regexp.MustCompile(`^mongodb://([^:]+):[^@]+@`).FindStringSubmatch(uri)
	if len(m) < 2 {
		return ""
	}
	return m[1]
}

// mongoBindIsLocalhostOnly returns true when the mongod.conf binds
// only to 127.0.0.1 / localhost (the install.sh default). The
// bootstrap refuses to run on a wider bind because the auth-disabled
// window would briefly accept LAN connections.
func mongoBindIsLocalhostOnly(conf string) bool {
	for _, line := range strings.Split(conf, "\n") {
		t := strings.TrimSpace(line)
		if !strings.HasPrefix(t, "bindIp:") {
			continue
		}
		val := strings.TrimSpace(strings.TrimPrefix(t, "bindIp:"))
		// Accept 127.0.0.1, localhost, and the explicit ::1 / mixed
		// localhost-only forms. Reject anything containing 0.0.0.0 or
		// a non-loopback IP.
		val = strings.Trim(val, `"'`)
		if val == "" {
			return false
		}
		// Split on commas — bindIp accepts a list.
		for _, p := range strings.Split(val, ",") {
			p = strings.TrimSpace(p)
			if p != "127.0.0.1" && p != "localhost" && p != "::1" {
				return false
			}
		}
		return true
	}
	return false
}

// commentMongoAuthorization returns the mongod.conf content with any
// `authorization: enabled` line under `security:` commented out. We
// match a typical YAML shape but the regexp is forgiving on
// indentation. Idempotent on already-commented input.
func commentMongoAuthorization(conf string) string {
	re := regexp.MustCompile(`(?m)^([ \t]*)authorization:[ \t]*enabled[ \t]*$`)
	return re.ReplaceAllString(conf, `$1#authorization: enabled`)
}

// waitForMongo polls `mongosh --quiet --eval "db.adminCommand({ping:1})"`
// against an unauthenticated localhost session until it succeeds, or
// times out. Used after restart to make sure the next mongo command
// doesn't race with the daemon's startup.
func waitForMongo(deadline time.Duration) error {
	cutoff := time.Now().Add(deadline)
	for time.Now().Before(cutoff) {
		cmd := exec.Command("mongosh", "--quiet", "127.0.0.1:27017",
			"--eval", "db.adminCommand({ping:1}).ok")
		out, err := cmd.CombinedOutput()
		if err == nil && strings.Contains(string(out), "1") {
			return nil
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for mongod to accept connections")
}
