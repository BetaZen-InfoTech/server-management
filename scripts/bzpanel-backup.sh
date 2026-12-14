#!/usr/bin/env bash
#
# bzpanel-backup.sh — whole-server disaster-recovery backup for the
# Betazen Server Panel.
#
# Unlike the in-panel per-domain "Backups" feature (one website at a time),
# this captures EVERYTHING needed to rebuild a dead server on a fresh box:
#
#   * the panel's brain      — the `serverpanel` MongoDB database (whole DB)
#   * the panel's secrets    — /opt/serverpanel/.env (APP_ENCRYPTION_KEY etc.)
#   * hosted sites + mail    — /home (owned-domain maildirs live here too)
#   * MySQL/MariaDB          — every database incl. roundcube
#   * mail fallback + auth   — /var/mail/vhosts, /var/vmail, /etc/dovecot/users
#   * DKIM                   — /etc/opendkim (keys + signing/key tables)
#   * authoritative DNS      — /var/lib/powerdns/pdns.sqlite3 + pdns.conf
#   * TLS                    — the whole /etc/letsencrypt tree
#   * web/mail config        — nginx, php-fpm, postfix, roundcube, phpmyadmin,
#                              pure-ftpd (incl. its TLS cert)
#   * app runtime            — PM2 dump + sp-app-*.service units
#
# The bundle is optionally AES-256 encrypted (BACKUP_ENCRYPTION_KEY), shipped
# off-site (local dir + rclone remote + direct FTP), and pruned by retention.
# A manifest.json records the OLD server IP so the restore side can run
# `bzpanel reassign-ip <old> <new>` automatically.
#
# Usage:
#   bzpanel-backup.sh [--dry-run] [--no-encrypt] [--keep N]
#
# Configuration is read from (later wins):
#   1. /opt/serverpanel/.env         (MONGO_URI, SERVER_IP, BACKUP_ENCRYPTION_KEY)
#   2. /etc/bzpanel/backup.conf       (destinations + retention — see below)
#   3. environment / CLI flags
#
# /etc/bzpanel/backup.conf keys (all optional):
#   BZ_BACKUP_LOCAL_DIR=/var/backups/bzpanel
#   BZ_BACKUP_RCLONE_REMOTE=gdrive:bzpanel        # any rclone remote: drive/s3/b2/ftp/sftp
#   BZ_BACKUP_FTP_URL=ftp://host/path             # direct curl FTP (no rclone)
#   BZ_BACKUP_FTP_USER=...                         #   "
#   BZ_BACKUP_FTP_PASS=...                         #   "
#   BZ_BACKUP_RETENTION_COUNT=7                    # keep newest N (0 = unlimited)
#   BZ_BACKUP_RETENTION_DAYS=0                     # also delete older than N days (0 = off)
#   BZ_BACKUP_ENCRYPT=1                            # 0 to disable even when a key is set
#   BZ_BACKUP_SPACE_CHECK=1                        # 0 to skip the free-space pre-flight
#   BZ_BACKUP_SPACE_MARGIN_MB=2048                 # extra free MB required on top of the estimate
#   BZ_BACKUP_ESTIMATE_MB=0                        # force the bundle-size estimate (MB); 0 = auto
#
# Free-space pre-flight: before anything is built the script estimates the
# bundle size (newest completed bundle, i.e. one with a .sha256 sidecar; else a
# du of the sources) and refuses to start unless the work dir and local dir
# have room for staging + raw bundle + encrypted copy + margin. On shortage it
# exits non-zero (die) and leaves every existing backup untouched.
#
set -euo pipefail

# ----------------------------------------------------------------------------
# constants / defaults
# ----------------------------------------------------------------------------
ENV_FILE="${BZ_ENV_FILE:-/opt/serverpanel/.env}"
CONF_FILE="${BZ_BACKUP_CONF:-/etc/bzpanel/backup.conf}"
WORK_ROOT="${BZ_BACKUP_WORK_DIR:-/var/backups/bzpanel/work}"
LOCAL_DIR_DEFAULT="/var/backups/bzpanel"
LOG_TAG="bzpanel-backup"

# Prefer pigz (parallel gzip) for the heavy tars. A plain single-threaded gzip
# over a large /home pins ONE core for the whole run — on a migrated box that
# surfaced as a ~1h25m CPU spike at ~09:00 local time that froze an IST-facing
# fleet (the service is Nice=10 + best-effort IO prio 7, but one saturated core
# for over an hour + no swap still starved everything). pigz spreads the work
# across all cores so the spike is far SHORTER, and its output is standard gzip
# — restore (`tar xz`) is unchanged. Falls back to gzip when pigz is absent, in
# which case `--use-compress-program=gzip` is byte-for-byte the old `tar -czf`.
GZIP_PROG="$(command -v pigz 2>/dev/null || command -v gzip 2>/dev/null || echo gzip)"

# Junk that must never be re-archived into a DR bundle, even though it lives
# under /home: a leftover migration tarball (`/home/migration.tar` — often tens
# of GB of already-compressed data that doubled the bundle size and filled the
# disk mid-backup → "No space left on device"), any DR bundle a prior run or an
# operator dropped there, and the panel's soft-delete graveyard dirs.
HOME_TAR_EXCLUDES=(
  --exclude='home/migration.tar'
  --exclude='home/*/migration.tar'
  --exclude='*.tar.gz.enc'
  --exclude='*/.deleted-*'
)
# The same junk as du patterns (du --exclude matches base names), for the
# free-space estimate. Keep in step with HOME_TAR_EXCLUDES above.
HOME_DU_EXCLUDES=(
  --exclude='migration.tar'
  --exclude='*.tar.gz.enc'
  --exclude='.deleted-*'
)

DRY_RUN=0
ENCRYPT_OVERRIDE=""      # "" = use config, 0 = force off
KEEP_OVERRIDE=""

log()  { echo "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] $*"; logger -t "$LOG_TAG" -- "$*" 2>/dev/null || true; }
warn() { echo "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] WARN: $*" >&2; logger -t "$LOG_TAG" -p user.warning -- "$*" 2>/dev/null || true; }
die()  { echo "[$(date -u '+%Y-%m-%dT%H:%M:%SZ')] FATAL: $*" >&2; logger -t "$LOG_TAG" -p user.err -- "$*" 2>/dev/null || true; exit 1; }

# getenvval KEY FILE — read KEY=VALUE from a dotenv-style file without sourcing
# it (avoids executing arbitrary content). Strips surrounding quotes.
getenvval() {
  local key="$1" file="$2" line
  [ -f "$file" ] || return 0
  line="$(grep -E "^[[:space:]]*${key}=" "$file" 2>/dev/null | tail -n1 || true)"
  [ -n "$line" ] || return 0
  line="${line#*=}"
  line="${line%$'\r'}"                       # strip CR if the file is CRLF
  line="${line#\"}"; line="${line%\"}"
  line="${line#\'}"; line="${line%\'}"
  printf '%s' "$line"
}

# capture SRC DESTSUBDIR [tar|copy] — record a component into the stage. Missing
# sources warn and are skipped (a fresh-ish box may legitimately lack some).
have_any=0
capture_dir() {  # capture_dir <src-dir> <stage-subpath>
  local src="$1" sub="$2"
  if [ ! -e "$src" ]; then warn "skip (absent): $src"; return 0; fi
  mkdir -p "$STAGE/$(dirname "$sub")"
  if cp -a "$src" "$STAGE/$sub" 2>/dev/null; then
    have_any=1; log "captured $src"
  else
    warn "failed to capture $src"
  fi
}

# ----------------------------------------------------------------------------
# args
# ----------------------------------------------------------------------------
while [ $# -gt 0 ]; do
  case "$1" in
    --dry-run)    DRY_RUN=1 ;;
    --no-encrypt) ENCRYPT_OVERRIDE=0 ;;
    --keep)       KEEP_OVERRIDE="${2:-}"; shift ;;
    --keep=*)     KEEP_OVERRIDE="${1#*=}" ;;
    -h|--help)    sed -n '2,52p' "$0"; exit 0 ;;
    *)            die "unknown argument: $1" ;;
  esac
  shift
done

[ "$(id -u)" -eq 0 ] || die "must run as root (needs read access to /etc, /home, mysql socket)"

# ----------------------------------------------------------------------------
# load configuration
# ----------------------------------------------------------------------------
# shellcheck disable=SC1090
[ -f "$CONF_FILE" ] && . "$CONF_FILE"

MONGO_URI="$(getenvval MONGO_URI "$ENV_FILE")"
MONGO_DB="$(getenvval MONGO_DB_NAME "$ENV_FILE")"; MONGO_DB="${MONGO_DB:-serverpanel}"
SERVER_IP="$(getenvval SERVER_IP "$ENV_FILE")"
[ -n "$SERVER_IP" ] || SERVER_IP="$(hostname -I 2>/dev/null | awk '{print $1}')"
ENC_KEY="$(getenvval BACKUP_ENCRYPTION_KEY "$ENV_FILE")"

LOCAL_DIR="${BZ_BACKUP_LOCAL_DIR:-$LOCAL_DIR_DEFAULT}"
RCLONE_REMOTE="${BZ_BACKUP_RCLONE_REMOTE:-}"
FTP_URL="${BZ_BACKUP_FTP_URL:-}"
FTP_USER="${BZ_BACKUP_FTP_USER:-}"
FTP_PASS="${BZ_BACKUP_FTP_PASS:-}"
RETENTION_COUNT="${BZ_BACKUP_RETENTION_COUNT:-7}"
RETENTION_DAYS="${BZ_BACKUP_RETENTION_DAYS:-0}"
ENCRYPT="${BZ_BACKUP_ENCRYPT:-1}"
SPACE_CHECK="${BZ_BACKUP_SPACE_CHECK:-1}"
SPACE_MARGIN_MB="${BZ_BACKUP_SPACE_MARGIN_MB:-2048}"
ESTIMATE_OVERRIDE_MB="${BZ_BACKUP_ESTIMATE_MB:-0}"
[ -n "$KEEP_OVERRIDE" ] && RETENTION_COUNT="$KEEP_OVERRIDE"
[ "$ENCRYPT_OVERRIDE" = "0" ] && ENCRYPT=0

# A blank or placeholder key disables encryption rather than producing a
# bundle "encrypted" with a guessable secret.
case "$ENC_KEY" in
  ""|"change-me-to-a-random-encryption-key") [ "$ENCRYPT" = "1" ] && warn "BACKUP_ENCRYPTION_KEY unset/placeholder — writing UNENCRYPTED bundle"; ENCRYPT=0 ;;
esac
command -v openssl >/dev/null 2>&1 || { [ "$ENCRYPT" = "1" ] && warn "openssl missing — writing UNENCRYPTED bundle"; ENCRYPT=0; }

TS="$(date -u '+%Y%m%d-%H%M%S')"
HOSTNAME_FQDN="$(hostname -f 2>/dev/null || hostname)"
BUNDLE_BASE="bzpanel-dr-${HOSTNAME_FQDN}-${TS}"
STAGE="$WORK_ROOT/$BUNDLE_BASE"

# ----------------------------------------------------------------------------
# free-space pre-flight
# ----------------------------------------------------------------------------
# A run needs, at its peak: the staging tree + the raw bundle in WORK_ROOT, and
# the encrypted copy in LOCAL_DIR (staging is only removed on exit). Each of
# the three is about the size of the finished bundle, so estimate that once.
# Runs BEFORE anything is created or built and before retention, so a refusal
# leaves every existing backup exactly as it was.
# BEGIN-SPACE-PREFLIGHT
# nearest_existing PATH — PATH itself or its closest existing ancestor (the
# dirs may not be created yet, but df needs something that exists).
nearest_existing() {
  local p="$1"
  while [ -n "$p" ] && [ ! -e "$p" ] && [ "$p" != "/" ]; do p="$(dirname "$p")"; done
  printf '%s' "${p:-/}"
}
fs_avail_mb() { df -Pk -- "$1" 2>/dev/null | awk 'NR==2 && $4 ~ /^[0-9]+$/ {printf "%d", $4/1024}'; }
fs_mount()    { df -Pk -- "$1" 2>/dev/null | awk 'NR==2 {print $6}'; }

# newest_complete_bundle_mb — size (MB, rounded up) of the newest bundle in
# LOCAL_DIR that has its .sha256 sidecar. The sidecar is written last, so a
# bundle without one is a run that died and says nothing about a full size.
newest_complete_bundle_mb() {
  local f bytes
  while IFS= read -r f; do
    case "$f" in *.sha256|*.manifest.json) continue ;; esac
    [ -f "${f}.sha256" ] || continue
    bytes="$(stat -c %s -- "$f" 2>/dev/null || true)"
    case "$bytes" in ''|*[!0-9]*) continue ;; esac
    [ "$bytes" -gt 0 ] || continue
    echo $(( (bytes + 1048575) / 1048576 )); return 0
  done < <(ls -1t "$LOCAL_DIR"/bzpanel-dr-*.tar.gz* 2>/dev/null)
  return 1
}

# du_estimate_mb — upper bound from the sources, using the same excludes as the
# /home tar. Ignores compression on purpose (errs toward refusing).
du_estimate_mb() {
  local kb total=0 d
  kb="$(du -sk "${HOME_DU_EXCLUDES[@]}" -- /home 2>/dev/null | awk 'NR==1 {print $1}')"
  case "$kb" in ''|*[!0-9]*) kb=0 ;; esac
  total=$kb
  for d in /var/lib/mongodb /var/lib/mysql /var/vmail /var/mail/vhosts /etc/letsencrypt /opt/mail-suite; do
    [ -e "$d" ] || continue
    kb="$(du -sk -- "$d" 2>/dev/null | awk 'NR==1 {print $1}')"
    case "$kb" in ''|*[!0-9]*) continue ;; esac
    total=$(( total + kb ))
  done
  echo $(( (total + 1023) / 1024 ))
}

# preflight_space — die unless the filesystems hold the whole run.
preflight_space() {
  [ "$SPACE_CHECK" = "0" ] && { log "free-space pre-flight disabled (BZ_BACKUP_SPACE_CHECK=0)"; return 0; }
  local est src margin="$SPACE_MARGIN_MB" work_probe local_probe
  case "$margin" in ''|*[!0-9]*) margin=2048 ;; esac
  case "$ESTIMATE_OVERRIDE_MB" in ''|*[!0-9]*) ESTIMATE_OVERRIDE_MB=0 ;; esac
  if [ "$ESTIMATE_OVERRIDE_MB" -gt 0 ]; then
    est="$ESTIMATE_OVERRIDE_MB"; src="BZ_BACKUP_ESTIMATE_MB"
  elif est="$(newest_complete_bundle_mb)"; then
    src="newest completed bundle"
  else
    est="$(du_estimate_mb)"; src="du of sources (no completed bundle yet)"
  fi

  work_probe="$(nearest_existing "$WORK_ROOT")"
  local_probe="$(nearest_existing "$LOCAL_DIR")"
  local work_free local_free work_mnt local_mnt
  # `|| true`: under set -e + pipefail a failing df would otherwise end the
  # whole backup here without a single log line.
  work_free="$(fs_avail_mb "$work_probe" || true)";   work_mnt="$(fs_mount "$work_probe" || true)"
  local_free="$(fs_avail_mb "$local_probe" || true)"; local_mnt="$(fs_mount "$local_probe" || true)"
  if [ -z "$work_free" ] || [ -z "$local_free" ]; then
    warn "free-space pre-flight: could not read free space (df) — continuing unchecked"
    return 0
  fi

  # staging + raw bundle always land in WORK_ROOT; the final copy in LOCAL_DIR.
  # Unencrypted + same filesystem: the final step is a rename, no extra space.
  local work_need=$(( est * 2 )) local_need="$est" same=0
  [ -n "$work_mnt" ] && [ "$work_mnt" = "$local_mnt" ] && same=1
  if [ "$same" = "1" ]; then
    if [ "$ENCRYPT" = "1" ]; then work_need=$(( est * 3 )); else work_need=$(( est * 2 )); fi
    local_need=0
  fi
  local need=$(( work_need + margin )) same_note=""
  [ "$same" = "1" ] && [ "$ENCRYPT" = "1" ] && same_note=" + encrypted copy"
  log "space pre-flight: bundle ~${est} MB (${src}); work ${work_probe} (${work_mnt}) free ${work_free} MB need ${need} MB"
  if [ "$work_free" -lt "$need" ]; then
    die "not enough free space for the backup: ${work_probe} has ${work_free} MB free, needs ${need} MB (staging + raw bundle${same_note}, incl. ${margin} MB margin; estimate ${est} MB from ${src}). Existing backups untouched. Free space, or set BZ_BACKUP_ESTIMATE_MB / BZ_BACKUP_SPACE_MARGIN_MB / BZ_BACKUP_SPACE_CHECK=0 in ${CONF_FILE}."
  fi
  if [ "$same" != "1" ]; then
    need=$(( local_need + margin ))
    log "space pre-flight: local ${local_probe} (${local_mnt}) free ${local_free} MB need ${need} MB"
    if [ "$local_free" -lt "$need" ]; then
      die "not enough free space for the backup: ${local_probe} has ${local_free} MB free, needs ${need} MB (final bundle, incl. ${margin} MB margin; estimate ${est} MB from ${src}). Existing backups untouched. Free space, or set BZ_BACKUP_ESTIMATE_MB / BZ_BACKUP_SPACE_MARGIN_MB / BZ_BACKUP_SPACE_CHECK=0 in ${CONF_FILE}."
    fi
  fi
}
# END-SPACE-PREFLIGHT

log "=== Betazen DR backup start === host=$HOSTNAME_FQDN ip=${SERVER_IP:-unknown} encrypt=$ENCRYPT dry_run=$DRY_RUN"
preflight_space
mkdir -p "$STAGE" "$LOCAL_DIR"
# Clean up BOTH the staging dir and any raw bundle left in WORK_ROOT. Previously
# cleanup only removed $STAGE, so when a later step failed (e.g. encryption or
# the mv to LOCAL_DIR hit "No space left") the ~tens-of-GB $RAW_BUNDLE was
# orphaned in work/ where retention never looks — each failed run leaked another
# copy until the disk filled. RAW_BUNDLE is unset until the bundling step and is
# removed on success, so this only ever deletes a genuine leftover.
cleanup() {
  rm -rf "$STAGE" 2>/dev/null || true
  [ -n "${RAW_BUNDLE:-}" ] && rm -f "$RAW_BUNDLE" 2>/dev/null || true
}
trap cleanup EXIT

# ----------------------------------------------------------------------------
# 1. panel brain — the WHOLE serverpanel MongoDB database
# ----------------------------------------------------------------------------
mkdir -p "$STAGE/mongo"
if command -v mongodump >/dev/null 2>&1; then
  if [ -n "$MONGO_URI" ]; then
    if mongodump --uri="$MONGO_URI" --gzip --archive="$STAGE/mongo/${MONGO_DB}.archive.gz" >/dev/null 2>&1; then
      have_any=1; log "captured MongoDB ($MONGO_DB) via URI"
    else
      warn "mongodump via URI failed; retrying localhost"
      mongodump --db "$MONGO_DB" --gzip --archive="$STAGE/mongo/${MONGO_DB}.archive.gz" >/dev/null 2>&1 \
        && { have_any=1; log "captured MongoDB ($MONGO_DB) via localhost"; } \
        || warn "mongodump failed — panel DB NOT captured"
    fi
  else
    mongodump --db "$MONGO_DB" --gzip --archive="$STAGE/mongo/${MONGO_DB}.archive.gz" >/dev/null 2>&1 \
      && { have_any=1; log "captured MongoDB ($MONGO_DB) via localhost"; } \
      || warn "mongodump failed — panel DB NOT captured"
  fi
else
  warn "mongodump not installed — panel DB NOT captured"
fi

# ----------------------------------------------------------------------------
# 1b. application Mongo databases — every non-system DB besides the panel's own
#     The panel URI user only sees 'serverpanel'; enumerate + dump as the root
#     'admin' user (same password) so a restore on a new box carries app data
#     (DBs created through the WHM *or* directly via mongosh), not just the
#     panel brain. (v3.1.120)
# ----------------------------------------------------------------------------
if command -v mongosh >/dev/null 2>&1 && command -v mongodump >/dev/null 2>&1 && [ -n "$MONGO_URI" ]; then
  _mpass=$(printf '%s' "$MONGO_URI" | sed -E 's#^mongodb(\+srv)?://[^:]+:([^@]+)@.*#\2#')
  _mhost=$(printf '%s' "$MONGO_URI" | sed -E 's#^mongodb(\+srv)?://[^@]+@([^/?]+).*#\2#')
  _adminuri="mongodb://admin:${_mpass}@${_mhost}/?authSource=admin"
  _appdbs=$(mongosh "$_adminuri" --quiet --eval 'db.adminCommand({listDatabases:1}).databases.forEach(function(d){print(d.name)})' 2>/dev/null \
            | grep -vxE "admin|local|config|${MONGO_DB}" || true)
  for _adb in $_appdbs; do
    if mongodump --uri="$_adminuri" --db "$_adb" --gzip --archive="$STAGE/mongo/app__${_adb}.archive.gz" >/dev/null 2>&1; then
      have_any=1; log "captured app MongoDB: $_adb"
    else
      warn "mongodump app DB $_adb failed — not captured"
    fi
  done
fi

# ----------------------------------------------------------------------------
# 2. panel secrets — .env (APP_ENCRYPTION_KEY decrypts Mongo secrets at rest;
#    lose it and the restored DB's PATs/SMTP creds are permanently unreadable)
# ----------------------------------------------------------------------------
capture_dir "$ENV_FILE" "secrets/.env"

# ----------------------------------------------------------------------------
# 3. hosted sites + owned-domain mail (/home/<owner>/mail/... lives here)
# ----------------------------------------------------------------------------
mkdir -p "$STAGE/home"
if tar --use-compress-program="$GZIP_PROG" "${HOME_TAR_EXCLUDES[@]}" \
       -cf "$STAGE/home/home.tar.gz" -C / home 2>/dev/null; then
  have_any=1; log "captured /home"
else
  warn "tar /home reported errors (continuing — partial archive kept)"
fi

# ----------------------------------------------------------------------------
# 3b. panel-managed linux accounts — passwd/group/shadow lines for uid>=1000
#     /home users. The /home tar above preserves NUMERIC file ownership, but on
#     a fresh box those accounts don't exist, so a restored non-root systemd
#     unit (User=<vendor>, incl. port-only Deploy Software services) would fail
#     with "unknown user". Capture the account lines so restore can recreate
#     them with their ORIGINAL uid/gid — matching the restored /home ownership.
# ----------------------------------------------------------------------------
mkdir -p "$STAGE/system"
awk -F: '$3>=1000 && $6 ~ /^\/home\// {print}' /etc/passwd > "$STAGE/system/passwd.panel" 2>/dev/null || true
if [ -s "$STAGE/system/passwd.panel" ]; then
  have_any=1
  awk -F: '$3>=1000 && $6 ~ /^\/home\// {print $4}' /etc/passwd | sort -u | while read -r gid; do
    awk -F: -v g="$gid" '$3==g {print}' /etc/group
  done > "$STAGE/system/group.panel" 2>/dev/null || true
  if [ -r /etc/shadow ]; then
    awk -F: '$3>=1000 && $6 ~ /^\/home\// {print $1}' /etc/passwd | while read -r u; do
      grep "^$u:" /etc/shadow 2>/dev/null || true
    done > "$STAGE/system/shadow.panel" 2>/dev/null || true
    chmod 600 "$STAGE/system/shadow.panel" 2>/dev/null || true
  fi
  log "captured $(wc -l < "$STAGE/system/passwd.panel") panel linux account(s)"
fi

# ----------------------------------------------------------------------------
# 4. MySQL / MariaDB — every database (sites + roundcube)
# ----------------------------------------------------------------------------
mkdir -p "$STAGE/mysql"
if command -v mysqldump >/dev/null 2>&1; then
  if mysqldump --single-transaction --routines --triggers --events \
        --all-databases 2>/dev/null | gzip > "$STAGE/mysql/all-databases.sql.gz"; then
    if [ -s "$STAGE/mysql/all-databases.sql.gz" ]; then
      have_any=1; log "captured MySQL (all databases)"
    else
      warn "mysqldump produced an empty file — MySQL NOT captured"; rm -f "$STAGE/mysql/all-databases.sql.gz"
    fi
  else
    warn "mysqldump failed — MySQL NOT captured"
  fi
else
  warn "mysqldump not installed — skipping MySQL"
fi

# ----------------------------------------------------------------------------
# 5. mail fallback dirs + Dovecot auth (the SHA512 password file — without it
#    no mailbox can log in even though the maildirs restore fine)
# ----------------------------------------------------------------------------
capture_dir /var/mail/vhosts            "mail/vhosts"
capture_dir /var/vmail                  "mail/vmail"
capture_dir /etc/dovecot/users          "mail/dovecot-users"
capture_dir /etc/dovecot/conf.d/99-panel.conf "mail/99-panel.conf"

# ----------------------------------------------------------------------------
# 6. DKIM keys + tables (lose these → DKIM breaks for every domain)
# ----------------------------------------------------------------------------
capture_dir /etc/opendkim               "dkim/opendkim"

# ----------------------------------------------------------------------------
# 7. PowerDNS — authoritative zone store (SQLite) + config (holds API key)
# ----------------------------------------------------------------------------
mkdir -p "$STAGE/dns"
if [ -f /var/lib/powerdns/pdns.sqlite3 ]; then
  # snapshot the live DB consistently rather than copying a file mid-write
  if command -v sqlite3 >/dev/null 2>&1; then
    sqlite3 /var/lib/powerdns/pdns.sqlite3 ".backup '$STAGE/dns/pdns.sqlite3'" 2>/dev/null \
      && { have_any=1; log "captured PowerDNS sqlite (consistent snapshot)"; } \
      || capture_dir /var/lib/powerdns/pdns.sqlite3 "dns/pdns.sqlite3"
  else
    capture_dir /var/lib/powerdns/pdns.sqlite3 "dns/pdns.sqlite3"
  fi
fi
capture_dir /etc/powerdns/pdns.conf     "dns/pdns.conf"
capture_dir /etc/powerdns/pdns.d        "dns/pdns.d"

# ----------------------------------------------------------------------------
# 8. TLS — the whole Let's Encrypt tree (live + archive + renewal + account)
# ----------------------------------------------------------------------------
capture_dir /etc/letsencrypt            "ssl/letsencrypt"
capture_dir /etc/ssl/private/pure-ftpd.pem "ssl/pure-ftpd.pem"

# ----------------------------------------------------------------------------
# 9. web / mail / ftp configuration
# ----------------------------------------------------------------------------
capture_dir /etc/nginx/sites-available  "config/nginx/sites-available"
capture_dir /etc/nginx/snippets         "config/nginx/snippets"
capture_dir /etc/php                     "config/php"          # pool.d configs (and any ini overrides)
capture_dir /etc/postfix                "config/postfix"
capture_dir /etc/roundcube              "config/roundcube"
capture_dir /etc/phpmyadmin             "config/phpmyadmin"
capture_dir /etc/pure-ftpd              "config/pure-ftpd"

# ----------------------------------------------------------------------------
# 10. app runtime — PM2 dump + panel-managed app units
# ----------------------------------------------------------------------------
capture_dir /root/.pm2/dump.pm2         "apps/pm2-dump.pm2"
mkdir -p "$STAGE/apps/systemd"
# sp-app-*  : single-App deploys; sp-proj-* : Deploy Software project services
# (incl. port-only services that have NO nginx vhost, so a missing unit after
# restore is a SILENT dead service — capturing the unit is the only revival
# signal); sp-deploy-* : GitHub-deploy units. All three prefixes must ride along
# or the services come back dead after a whole-server DR restore.
for unit in /etc/systemd/system/sp-app-*.service \
            /etc/systemd/system/sp-proj-*.service \
            /etc/systemd/system/sp-deploy-*.service; do
  [ -e "$unit" ] || continue
  cp -a "$unit" "$STAGE/apps/systemd/" 2>/dev/null && have_any=1
done

# ----------------------------------------------------------------------------
# 11. mail-suite — the standalone Gmail/Zoho-style mail product (separate from
#     classic Roundcube mail). Its install dir holds the .env (JWT secret +
#     PANEL_SERVICE_TOKEN — lose it and existing webmail sessions break AND the
#     token stops matching the panel's registered deployment), plus the built
#     binary + webmail dist. The mail_suite Mongo DB is already captured by
#     section 1b (app DBs), the nginx vhost by section 9, and the
#     mail_suite_deployments registration lives in the panel DB from section 1;
#     the install dir + systemd unit are the remaining pieces. Absent on boxes
#     without mail-suite — capture_dir warns and skips, so this is a no-op there.
# ----------------------------------------------------------------------------
capture_dir /opt/mail-suite                        "mailsuite/opt-mail-suite"
capture_dir /etc/systemd/system/mail-suite.service "mailsuite/mail-suite.service"
capture_dir /etc/ssl/mail-suite                    "mailsuite/ssl-mail-suite"

[ "$have_any" -eq 1 ] || die "nothing was captured — refusing to write an empty backup"

# ----------------------------------------------------------------------------
# manifest — restore side reads server_ip to drive `bzpanel reassign-ip`
# ----------------------------------------------------------------------------
manifest_components() { ( cd "$STAGE" && find . -maxdepth 2 -mindepth 1 -type d -printf '"%P",' ) | sed 's/,$//'; }
cat > "$STAGE/manifest.json" <<JSON
{
  "schema": 1,
  "product": "Betazen Server Panel",
  "created_at": "$(date -u '+%Y-%m-%dT%H:%M:%SZ')",
  "hostname": "$HOSTNAME_FQDN",
  "server_ip": "${SERVER_IP:-}",
  "mongo_db": "$MONGO_DB",
  "encrypted": $( [ "$ENCRYPT" = "1" ] && echo true || echo false ),
  "components": [ $(manifest_components) ]
}
JSON
log "wrote manifest (server_ip=${SERVER_IP:-unknown})"

# ----------------------------------------------------------------------------
# bundle + optional encryption
# ----------------------------------------------------------------------------
RAW_BUNDLE="$WORK_ROOT/${BUNDLE_BASE}.tar.gz"
log "bundling → $(basename "$RAW_BUNDLE")"
# pigz (parallel) keeps this second pass — over the already-compressed staging
# tree — from pinning a single core too. Same gzip format, so restore is
# unchanged; gzip fallback == the old `tar -czf`.
tar --use-compress-program="$GZIP_PROG" -cf "$RAW_BUNDLE" -C "$WORK_ROOT" "$BUNDLE_BASE"

if [ "$ENCRYPT" = "1" ]; then
  FINAL="$LOCAL_DIR/${BUNDLE_BASE}.tar.gz.enc"
  # AES-256-CBC + PBKDF2 salted. Decrypt with the same key:
  #   openssl enc -d -aes-256-cbc -pbkdf2 -salt -in <file> -pass pass:$KEY | tar xz
  openssl enc -aes-256-cbc -pbkdf2 -salt -in "$RAW_BUNDLE" -out "$FINAL" -pass pass:"$ENC_KEY" \
    || die "encryption failed"
  rm -f "$RAW_BUNDLE"
else
  FINAL="$LOCAL_DIR/${BUNDLE_BASE}.tar.gz"
  mv "$RAW_BUNDLE" "$FINAL"
fi
chmod 600 "$FINAL"
SHA="$(sha256sum "$FINAL" | awk '{print $1}')"
SIZE="$(du -h "$FINAL" | awk '{print $1}')"
echo "$SHA  $(basename "$FINAL")" > "${FINAL}.sha256"
# Sidecar manifest alongside the bundle so operators can read server_ip
# without decrypting the whole archive.
cp "$STAGE/manifest.json" "${FINAL}.manifest.json"
log "bundle ready: $(basename "$FINAL") ($SIZE, sha256=${SHA:0:12}…)"

if [ "$DRY_RUN" = "1" ]; then
  log "--dry-run: kept local bundle, skipping off-site upload + retention"
  trap - EXIT; cleanup
  exit 0
fi

# ----------------------------------------------------------------------------
# off-site shipping
# ----------------------------------------------------------------------------
ship_ok=1
if [ -n "$RCLONE_REMOTE" ]; then
  if command -v rclone >/dev/null 2>&1; then
    log "uploading to rclone remote: $RCLONE_REMOTE"
    if rclone copy "$FINAL" "$RCLONE_REMOTE/" --no-traverse 2>&1 | logger -t "$LOG_TAG" 2>/dev/null; then
      rclone copy "${FINAL}.sha256" "$RCLONE_REMOTE/" --no-traverse >/dev/null 2>&1 || true
      rclone copy "${FINAL}.manifest.json" "$RCLONE_REMOTE/" --no-traverse >/dev/null 2>&1 || true
      log "rclone upload complete"
    else
      warn "rclone upload failed"; ship_ok=0
    fi
  else
    warn "BZ_BACKUP_RCLONE_REMOTE set but rclone is not installed (run: curl https://rclone.org/install.sh | bash)"; ship_ok=0
  fi
fi

if [ -n "$FTP_URL" ]; then
  log "uploading via FTP: $FTP_URL"
  if curl -fsS -T "$FINAL" --user "$FTP_USER:$FTP_PASS" --ftp-create-dirs --connect-timeout 30 "${FTP_URL%/}/$(basename "$FINAL")"; then
    log "FTP upload complete"
  else
    warn "FTP upload failed"; ship_ok=0
  fi
fi

# ----------------------------------------------------------------------------
# retention — local dir and rclone remote
# ----------------------------------------------------------------------------
prune_local() {
  [ "$RETENTION_COUNT" -gt 0 ] 2>/dev/null || return 0
  # newest-first; delete everything past N (and their sidecars)
  local n=0 f
  ls -1t "$LOCAL_DIR"/bzpanel-dr-*.tar.gz* 2>/dev/null | grep -vE '\.(sha256|manifest\.json)$' | while read -r f; do
    n=$((n+1))
    if [ "$n" -gt "$RETENTION_COUNT" ]; then
      rm -f "$f" "${f}.sha256" "${f}.manifest.json"
      log "retention: pruned local $(basename "$f")"
    fi
  done
  if [ "${RETENTION_DAYS:-0}" -gt 0 ] 2>/dev/null; then
    find "$LOCAL_DIR" -maxdepth 1 -name 'bzpanel-dr-*' -type f -mtime "+$RETENTION_DAYS" -print -delete \
      | sed 's/^/retention: pruned old /' | while read -r l; do log "$l"; done || true
  fi
}
prune_rclone() {
  [ -n "$RCLONE_REMOTE" ] || return 0
  command -v rclone >/dev/null 2>&1 || return 0
  [ "$RETENTION_COUNT" -gt 0 ] 2>/dev/null || return 0
  # keep newest N *.enc/.tar.gz bundles on the remote
  local keep="$RETENTION_COUNT" n=0 name
  rclone lsf "$RCLONE_REMOTE/" 2>/dev/null | grep -E '^bzpanel-dr-.*\.tar\.gz(\.enc)?$' | sort -r | while read -r name; do
    n=$((n+1))
    if [ "$n" -gt "$keep" ]; then
      rclone delete "$RCLONE_REMOTE/$name" >/dev/null 2>&1 || true
      rclone delete "$RCLONE_REMOTE/${name}.sha256" >/dev/null 2>&1 || true
      rclone delete "$RCLONE_REMOTE/${name}.manifest.json" >/dev/null 2>&1 || true
      log "retention: pruned remote $name"
    fi
  done
}
prune_local
prune_rclone

trap - EXIT; cleanup
if [ "$ship_ok" -eq 1 ]; then
  log "=== Betazen DR backup OK === $(basename "$FINAL")"
  exit 0
else
  die "backup written locally but one or more off-site uploads failed"
fi
