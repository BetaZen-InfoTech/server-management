# Server Resource Audit — srv1981916

**Host:** `srv1981916` · `187.127.150.159`
**Spec:** 8 vCPU · 31 GiB RAM · 387 GB disk (`/dev/sda1`)
**Snapshot:** 2026-10-06 · uptime 3d 17h · load avg 0.83
**Method:** live read-only audit (`free`, `df`, `ps`, `du`, `journalctl`, `/proc/meminfo`, `postconf`/pool configs)

---

## TL;DR

| Resource | State | Headline |
|---|---|---|
| **RAM** | ⚠️ spikes to 100% → OOM | ~13.5 GB free *at rest*, but **no swap** — a build spike filled RAM and the kernel killed **MongoDB** on Oct 5. |
| **Disk** | 🟡 62% used, but wasteful | **81 GB** is orphaned `.deleted-*` project folders + a **6.6 GB** un-rotated Mongo log. |
| **Backups** | 🔴 broken | `bzpanel-backup.service` **fails with "No space left on device"** — no working DR backup right now. |
| **Certs** | 🟡 noisy | `certbot.service` failed: **27 renewal failures** (mostly dead `mail.<domain>` certs). |

**One-line cause:** the box runs **hundreds of per-subdomain Node/Next apps** (easycrm4u's ~100-app platform dominates) with **no swap**, so memory spikes OOM; and the panel's **soft-delete never purges old project copies**, so disk fills with 81 GB of junk and the backup can no longer complete.

---

## 1. Memory (RAM)

### The numbers
- **Total:** 31 GiB (32,865,092 kB)
- **At the first snapshot (during a build):** 30 GiB used · **368 MiB free** · 1.3 GiB available
- **At rest (minutes later):** **9.1 GiB free · 13.5 GiB available** · 3.2 GiB reclaimable slab
- **Swap:** **0 B** — none configured
- **OOM kill:** `mongod` killed by the OOM-killer on **Oct 5 15:25** (`global_oom`), during the v3.1.253 deploy's `turbo build` spike.

> **Key nuance:** RAM is **not chronically full** — at rest ~19 GB is used and ~13.5 GB is available. The problem is **peak/spike memory** (builds, concurrent app restarts, deploys) briefly exceeding 31 GB, and with **no swap buffer** the kernel resorts to killing processes.

### RAM by process type
| Process | RAM | Count |
|---|---:|---:|
| `next-server` (Next.js apps) | **~16.0 GB** | 138 |
| `node` | **~10.3 GB** | 117 |
| `php-fpm8.2` | ~4.8 GB | up to 521 |
| `npm` (wrappers only) | ~3.0 GB | 139 |
| `mongod` | 0.95 GB | 1 |
| `nginx` / `spamd` | ~0.9 GB | — |

### RAM by project (app processes)
| Project | RAM | Processes |
|---|---:|---:|
| **easycrm4u** | **14.5 GB** | **398** |
| **bizenly** | **9.4 GB** | **160** |
| waapi | 1.6 GB | 51 |
| betazeninfotech | 1.2 GB | 36 |
| konsultkaro | 1.1 GB | 36 |
| all others | ~2.5 GB | — |

**easycrm4u + bizenly ≈ 24 GB of the ~30 GB peak.** easycrm4u runs ~100 per-subdomain Next.js apps, each a persistent `next-server` (~300 MB).

### RAM findings
1. **No swap.** 0 B swap → a spike has nowhere to spill → OOM-killer terminated the database. *Highest-impact fix.*
2. **php-fpm is `pm = dynamic`, not `ondemand`.** All **259 pools** keep `start_servers = 2` / `min_spare = 1` resident **even when idle** → ~518 idle workers ≈ **4.8 GB held for nothing**. (`max_children = 5` × 259 = **1,295** worst-case workers ≈ ~11 GB.)
3. **139 `npm` wrappers ≈ 3 GB wasted.** Every app is launched `npm exec next` → `sh -c "next start -p PORT"` → `next-server`. The `npm` + `sh` parents do nothing but hold the child. Launching `next start` directly removes ~139 `npm` + ~139 `sh` processes and ~3 GB.
4. **Kernel VM:** `swappiness = 60`, `overcommit_memory = 0` (heuristic) — defaults; fine once swap exists.
5. **Not a CPU problem:** load 0.83 on 8 cores, 0 zombies.

---

## 2. Disk

### The numbers
- **`/` = 387 GB · 239 GB used (62%) · 148 GB free** — not at risk.
- **`/home` ≈ 145 GB** (app projects: `node_modules` + `.next` builds)
- **`/var/log` = 7.8 GB** (one file dominates)
- System dirs normal: `/usr` 3.9 GB · `/root` 1.5 GB · Mongo data 998 MB · MySQL data 128 MB · `/opt` 970 MB · `/tmp` 4 MB

### 🔴 Biggest waste — 81 GB of orphaned `.deleted-*` project folders
The panel soft-deletes a project (or an old version before a redeploy) by **renaming** it to `<name>.deleted-<timestamp>` — but **never removes it from disk**. They pile up on every redeploy.

- **66 `.deleted-*` directories = 81 GB total** across `/home`
- Biggest offenders:

| Path | Size |
|---|---:|
| `easycrm4u/projects/bizenly-platform-2.deleted-1791155681` | 11 GB |
| `easycrm4u/projects/bizenly-dev-platform.deleted-1791243080` | 11 GB |
| `bizenly/projects/bizenly-platform.deleted-1790553049` | 8.7 GB |
| `bizenly/projects/bizenly-platform.deleted-1790003487` | 5.9 GB |
| `bizenly/projects/bizenly-platform.deleted-1789890401` | 5.3 GB |
| `bizenly/projects/bizenly-platform.deleted-1789788977` | 4.1 GB |
| `easycrm4u/projects/restro-dev.deleted-1791242904` | 3.8 GB |
| `easycrm4u/projects/hospital-dev.deleted-1791242904` | 3.7 GB |

> `bizenly` alone has **4+ stale `.deleted` copies of the same platform** (~24 GB) — one left behind per redeploy.

### `/home` by project
| Project | Disk |
|---|---:|
| easycrm4u | 56 GB |
| bizenly | 40 GB |
| betazeninfotech | 26 GB |
| waapi | 5.7 GB · konsultkaro 4.6 GB · waapiapp 4.2 GB · cardonweb 3.7 GB · lamdawaapi 3.5 GB | — |

easycrm4u holds **111 `node_modules` + 131 `.next`** dirs (many inside the `.deleted-*` folders).

### 🟡 MongoDB log — 6.6 GB, never rotated
`/var/log/mongodb/mongod.log` = **6.6 GB** (of the 7.8 GB `/var/log`). MongoDB logs with `logAppend: true` and **has no logrotate entry** (nginx + rsyslog do). It grows forever. (Also: journal 747 MB, `syslog.1` 215 MB, nginx 101 MB.)

---

## 3. Operational issues surfaced by the audit

### 🔴 DR backup is failing
`bzpanel-backup.service` **failed**:
```
WARN: tar /home reported errors (continuing — partial archive kept)
mkdir: cannot create directory '/var/backups/bzpanel/work/…/system': No space left on device
bzpanel-backup.service: Failed with result 'exit-code'. Consumed 51min 33s CPU.
```
It tars all of `/home` (145 GB, of which **81 GB is the `.deleted-*` junk**), fills the backup staging area, and dies — **so there is currently no complete whole-server backup.** Cleaning the `.deleted-*` folders both reclaims 81 GB *and* makes the backup fit and run far faster.

### 🟡 certbot renewal failing — 27 certs
`certbot.service` **failed: 27 renew failure(s)** — mostly **dead `mail.<domain>` certs** (`mail.swaadmaster.com`, `mail.thewaapi.com`, `mail.waapibot.com`, …) that are obsolete after the shared-MX migration, plus `marinersarena.in` (resolves to another server) and the known CAA-timeout domains. The dead `mail.*` certs should be removed; the real failures are the single-IP-nameserver CAA issue.

### 🟡 1 orphaned project unit
`sp-proj-bizenly-dev-platform-web-app-hospital.service` is `not-found` but still referenced (failed).

---

## 4. Root cause

Two independent drivers:

- **RAM:** hundreds of **per-subdomain Node/Next apps** + one php-fpm pool per domain. The resident set is large, and build/deploy spikes push it over 31 GB. **No swap** → the kernel kills processes (it killed MongoDB). `pm = dynamic` php-fpm and the `npm`/`sh` wrapper chain add ~8 GB of avoidable resident memory.
- **Disk:** the panel's project redeploy/delete **soft-deletes by rename and never purges**, accumulating **81 GB** of `.deleted-*` copies; plus an unrotated 6.6 GB Mongo log. The bloat then breaks the DR backup.

The **panel process itself uses ~21 MB** — it is not the cause.

---

## 5. Recommendations

| When | Action | Effect |
|---|---|---|
| **NOW** | **Purge the `.deleted-*` project folders** (66 dirs, 81 GB) after confirming none are needed. | **reclaim ~81 GB** + fixes the backup |
| **NOW** | **Truncate `mongod.log` + add logrotate** for MongoDB. | **reclaim ~6.6 GB**, no downtime |
| **NOW** | **Add an 8–16 GB swapfile** (148 GB free disk). | **stops OOM kills** |
| **SOON** | **Fix the panel's soft-delete** to auto-purge `.deleted-*` after N days (root cause of the disk bloat + backup failure). | prevents recurrence |
| **SOON** | php-fpm **`pm = ondemand`** + lower `max_children`. | **~4.8 GB RAM** freed at idle |
| **SOON** | Start apps with **`next start` directly** instead of `npm exec next`. | **~3 GB + ~280 procs** freed |
| **SOON** | **Remove dead `mail.<domain>` certs** (obsolete post shared-MX) so certbot stops failing. | clean renewals |
| **PLAN** | Stop unused easycrm4u app subdomains, or if all are needed, **size RAM to 48–64 GB**. | headroom for the ~100-app workload |

### Fastest path to relief
1. Purge `.deleted-*` (81 GB) → backup works again + huge disk reclaim.
2. Truncate `mongod.log` + logrotate (6.6 GB).
3. Add swap → no more OOM kills.

Steps 1–3 are low-risk, no-downtime, and together reclaim **~88 GB disk** and remove the OOM risk. The panel-side fixes (soft-delete purge, `ondemand` php-fpm, `next start`) stop the problems recurring.

---

*Audit generated from a live read-only inspection on 2026-10-06. No changes were made to the server during this audit.*
