import { useState, useEffect, useMemo } from "react";
import type { ReactNode } from "react";
import { Card, Button, Table, StatusBadge, Modal, SearchableSelect, confirmAction, usePagination, BulkUploadDomainsModal } from "@serverpanel/ui";
import type { BulkUploadJob } from "@serverpanel/ui";
import { BulkDeleteDomainsModal } from "@/components/BulkDeleteDomainsModal";
import type { BulkDeleteRequestResult, BulkDeleteConfirmResult } from "@/components/BulkDeleteDomainsModal";
import api from "@/lib/api";
import toast from "react-hot-toast";
import { useNavigate } from "react-router-dom";
import { useAuthStore } from "@/store/auth";
import {
  Globe, Plus, RefreshCw, Search, Trash2, ExternalLink,
  PauseCircle, PlayCircle, Code, HardDrive, Users, FolderOpen,
  Clock, Rocket, Eye, User, Calendar, FileText, ChevronDown, ChevronUp,
  Activity, CheckCircle2, XCircle, AlertTriangle, Upload, RotateCw, Lock,
  FolderTree, Save, Cloud, ShieldCheck, Copy, Mail, Image, ArrowRightLeft,
} from "lucide-react";

// CfNsStatus mirrors the backend services.NameserverStatus returned by
// /cloudflare/zones/{domain}/nameserver-status and .../verify.
interface CfNsStatus {
  domain: string;
  connected: boolean;
  zone_status?: string;
  cf_nameservers?: string[];
  current_nameservers?: string[];
  delegated?: boolean;
  state: "not_connected" | "nameserver_update_required" | "nameserver_mismatch" | "pending_activation" | "active" | "paused" | "error" | string;
  message?: string;
  // Per-domain provider toggle: true = managed via Cloudflare (default), false =
  // switched to the panel's own PowerDNS for this domain only.
  cloudflare_enabled?: boolean;
}

// PowerDNS (Betazen DNS) delegation status — from
// GET /domains/{id}/nameserver-status and POST /dns/zones/{domain}/switch-to-powerdns.
// Only meaningful for a PowerDNS-managed domain; a Cloudflare one returns
// state "not_powerdns" (the card then stays hidden).
interface PdnsNsStatus {
  domain: string;
  provider: string;
  expected_nameservers?: string[];
  current_nameservers?: string[];
  delegated?: boolean;
  state: "ok" | "nameserver_update_required" | "lookup_failed" | "not_powerdns" | string;
  message?: string;
  parent_zone?: string;
}

interface Domain {
  id: string;
  domain: string;
  user: string;
  php_version: string;
  disk_quota_mb: number;
  bandwidth_limit_gb: number;
  max_databases: number;
  max_email_accounts: number;
  max_subdomains: number;
  max_apps: number;
  ssl_active: boolean;
  force_ssl: boolean;
  mail?: boolean;
  status: "active" | "suspended" | "pending";
  // 3.1.83 — optional override for the nginx vhost's `root` directive.
  // Empty = the cPanel-default /home/<user>/domains/<domain>/public_html.
  document_root?: string;
  coming_soon?: boolean;
  maintenance_mode?: boolean;
  // 3.1.88 — records how the row was created. "manual" / "bulk_upload"
  // / "api" / "transfer". Empty on legacy rows that pre-date this
  // field; the UI treats empty as "manual" for badge purposes.
  source?: string;
  // 3.1.102 — operator-chosen deployment tier. "prod" / "dev" / "test"
  // / "local". Distinct from `domain_type` (the structural primary /
  // subdomain / addon classification below). Empty on legacy rows; the
  // UI treats empty as "prod" for badge + filter purposes.
  environment?: string;
  // Registration / whois tracking — every field optional because many
  // domains are tracked by the registrar externally; leaving them
  // blank just means the row doesn't show up in the expiry widget.
  registrar?: string;
  registered_on?: string | null;
  expires_on?: string | null;
  auto_renew?: boolean;
  nameservers?: string[];
  whois_synced_at?: string | null;
  // Preflight / connectivity tracking — populated by /domains/preflight
  // and /domains/:id/recheck. Optional because legacy rows created
  // before the preflight feature won't have these set.
  resolved_ip?: string;
  domain_type?: "primary" | "addon" | "subdomain" | "parked";
  ip_matches_server?: boolean;
  last_checked_at?: string;
  created_at: string;
}

// PreflightCheck mirrors one entry from the backend's `checks` array.
// Each named check is rendered as a row with a green/red icon.
interface PreflightCheck {
  name: string;
  ok: boolean;
  detail: string;
}

// PreflightResult is the full /domains/preflight response payload.
// Most fields are also surfaced individually so callers can render
// summary rows without re-walking the checks array.
interface PreflightResult {
  domain: string;
  registrar?: string;
  registered_on?: string | null;
  expires_on?: string | null;
  nameservers?: string[];
  resolved_ips?: string[];
  mx_records?: string[];
  domain_type?: "primary" | "addon" | "subdomain" | "parked";
  parent_domain?: string;
  server_ip?: string;
  ip_matches_server?: boolean;
  firewall_open_ports?: number[];
  firewall_ok?: boolean;
  checks: PreflightCheck[];
  checked_at?: string;
}

// Human-readable labels for the named checks coming back from the
// backend. Falls back to the raw key if the backend ever adds a new
// check name we don't know about yet.
const PREFLIGHT_CHECK_LABELS: Record<string, string> = {
  whois: "Registrar lookup",
  dns_a: "Resolves to",
  dns_ns: "Nameservers",
  dns_mx: "Mail (MX)",
  domain_type: "Domain type",
  ip_match: "Server IP match",
  firewall: "Firewall ports",
};

// daysUntil returns days between now and an ISO date string. Negative
// for past dates ("expired 3 days ago"), NaN sentinel (-999999) for
// unparseable / missing inputs so callers can treat them as "no info".
function daysUntil(iso?: string | null): number {
  if (!iso) return -999999;
  const t = new Date(iso).getTime();
  if (!Number.isFinite(t)) return -999999;
  return Math.floor((t - Date.now()) / (24 * 60 * 60 * 1000));
}

// expiryBadgeClass picks a colour based on how close the expiry is so
// ops can scan the list and spot the urgent ones. Same colour
// palette is reused by the dashboard widget.
function expiryBadgeClass(d: number): string {
  if (d === -999999) return "bg-panel-bg border-panel-border text-panel-muted";
  if (d < 0) return "bg-red-500/15 border-red-500/30 text-red-300";
  if (d <= 7) return "bg-red-500/10 border-red-500/30 text-red-300";
  if (d <= 30) return "bg-amber-500/10 border-amber-500/30 text-amber-300";
  return "bg-emerald-500/10 border-emerald-500/30 text-emerald-300";
}

function expiryLabel(iso?: string | null): string {
  const d = daysUntil(iso);
  if (d === -999999) return "—";
  if (d < 0) return `expired ${-d}d ago`;
  if (d === 0) return "expires today";
  if (d <= 30) return `expires in ${d}d`;
  return iso ? new Date(iso).toISOString().slice(0, 10) : "—";
}

interface UserOption {
  id: string;
  username: string;
  name: string;
  role: string;
}

const PHP_VERSIONS = ["7.4", "8.0", "8.1", "8.2", "8.3"];

// 3.1.102 — Deployment-tier (environment) options. Ordered prod-first so
// the default lands on the safest tier. Shared by the create-modal
// select, the inline-edit dropdown, the table badge, and the filter
// pills so all four render identical labels.
const ENVIRONMENTS = ["prod", "dev", "test", "local"] as const;

// envMeta maps a tier to its badge label + colour. Empty / unknown
// values fall back to "prod" so legacy rows (created before this field
// existed) display cleanly without a migration.
function envMeta(env?: string): { key: string; label: string; cls: string; title: string } {
  switch ((env || "prod").toLowerCase()) {
    case "dev":
      return { key: "dev", label: "Dev", cls: "bg-blue-500/10 text-blue-300 border-blue-500/30", title: "Development environment" };
    case "test":
      return { key: "test", label: "Test", cls: "bg-amber-500/10 text-amber-300 border-amber-500/30", title: "Testing / staging environment" };
    case "local":
      return { key: "local", label: "Local", cls: "bg-slate-500/15 text-slate-300 border-slate-500/30", title: "Local environment" };
    case "prod":
    default:
      return { key: "prod", label: "Prod", cls: "bg-emerald-500/10 text-emerald-300 border-emerald-500/30", title: "Production environment" };
  }
}

// 3.1.88 — Source badge metadata. Centralised so the table column,
// filter dropdown, and (future) bulk-upload preview render identical
// labels + colours. Unknown / empty source falls back to "Manual" so
// pre-3.1.88 rows display cleanly without a migration.
function sourceMeta(source?: string): { label: string; cls: string; title: string } {
  switch (source) {
    case "bulk_upload":
      return {
        label: "Bulk",
        cls: "bg-purple-500/10 text-purple-300 border-purple-500/30",
        title: "Created from a CSV / XLSX bulk-upload row",
      };
    case "api":
      return {
        label: "API",
        cls: "bg-amber-500/10 text-amber-300 border-amber-500/30",
        title: "Created via the external programmatic API (POST /api/v1/external/domains)",
      };
    case "transfer":
      return {
        label: "Transfer",
        cls: "bg-cyan-500/10 text-cyan-300 border-cyan-500/30",
        title: "Restored from a server-to-server transfer",
      };
    case "manual":
    case "":
    case undefined:
      return {
        label: "Manual",
        cls: "bg-blue-500/10 text-blue-300 border-blue-500/30",
        title: "Created via the Add Domain modal",
      };
    default:
      // Unknown future source (e.g. terraform, panel-sync) renders the
      // raw string so an integrator who adds a new origin doesn't have
      // to ship a UI change.
      return {
        label: source,
        cls: "bg-panel-bg/60 text-panel-muted border-panel-border",
        title: `Created via "${source}"`,
      };
  }
}

// pickBimiFile opens a native file picker (SVG only) and resolves with the chosen
// File, or null if the dialog was cancelled. Used by the domain modal's "Publish
// BIMI Logo" action so the operator can upload the shared logo inline.
function pickBimiFile(): Promise<File | null> {
  return new Promise((resolve) => {
    const input = document.createElement("input");
    input.type = "file";
    input.accept = ".svg,image/svg+xml";
    input.onchange = () => resolve(input.files && input.files[0] ? input.files[0] : null);
    // Fired when the picker is dismissed without choosing (modern browsers).
    (input as any).oncancel = () => resolve(null);
    input.click();
  });
}

export default function DomainsPage() {
  const navigate = useNavigate();
  const authUser = useAuthStore((s) => s.user);
  // Only the platform operator (vendor_owner) may create domains under
  // someone else's account — they get the "Select a vendor..." dropdown.
  // vendor_admin IS a vendor (the tenant themselves), so they should get
  // their own username locked into the field with no way to change it;
  // allowing them to pick from a dropdown lets one tenant create domains
  // under another tenant's account, which is a cross-tenant escalation.
  const isAdmin = authUser?.role === "vendor_owner";
  const [domains, setDomains] = useState<Domain[]>([]);
  const [loading, setLoading] = useState(true);
  const [search, setSearch] = useState("");
  const [usersList, setUsersList] = useState<UserOption[]>([]);

  // Add domain modal
  const [showAddModal, setShowAddModal] = useState(false);
  const [showBulkModal, setShowBulkModal] = useState(false);
  const [showBulkDeleteModal, setShowBulkDeleteModal] = useState(false);
  // Bulk WHOIS refresh — re-runs RDAP/whois for every selected domain
  // (or every visible domain when none selected) and overwrites the
  // panel's stored registrar / registered_on / expires_on / nameservers
  // fields. Non-destructive, no OTP gate. State mirrors the bulk-delete
  // pattern: separate `running` flag so the button reflects the
  // long-running call (RDAP can take 1–3 s per domain), result struct
  // for the per-row outcome modal.
  const [whoisBulkRunning, setWhoisBulkRunning] = useState(false);
  const [whoisBulkResult, setWhoisBulkResult] = useState<any>(null);
  // Bulk Enable Mail — turns mail ON for every selected (web-only) domain
  // in one call. Separate `running` flag mirrors the whoisBulkRunning
  // pattern so the button reflects the in-flight request.
  const [bulkMailRunning, setBulkMailRunning] = useState(false);
  // Selection state for the row-checkbox column. Stored as a Set so
  // toggle is O(1); cleared whenever the underlying list is refetched
  // (after an add / delete / bulk upload) so a selection from the
  // previous fetch can't reference now-stale ids.
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const [exporting, setExporting] = useState<"csv" | "xlsx" | null>(null);
  const [creating, setCreating] = useState(false);
  const [form, setForm] = useState({
    domain: "",
    user: isAdmin ? "" : (authUser?.username || ""),
    php_version: "8.2",
    // Deployment tier — prod by default; operator can flip it in the
    // Add Domain modal. Flows straight through to the create API as
    // `environment`.
    environment: "prod",
    // DNS provider chosen at add time — Betazen DNS (PowerDNS) by default;
    // operator can switch to Cloudflare in the modal. Sent as `dns_provider`.
    dns_provider: "powerdns",
    // Cloudflare orange-cloud choice, only used when dns_provider === "cloudflare".
    // "on" = proxied (orange), "off" = DNS-only (grey). Sent as `cf_proxy`.
    cf_proxy: "on",
    // Opt a SUBDOMAIN into mail setup (default off; primaries always get mail).
    subdomain_mail: false,
    disk_quota_mb: 5120,
    bandwidth_limit_gb: 100,
    max_databases: 10,
    max_email_accounts: 50,
    max_subdomains: 20,
    max_apps: 5,
    // Registration — optional on create, editable later via the
    // "Edit registration" row action.
    registrar: "",
    registered_on: "",
    expires_on: "",
    auto_renew: false,
  });
  // Resource limits is now collapsed by default — they default from
  // the hosting package anyway, so surfacing them on every create
  // just meant operators tweaked numbers they didn't need to tweak.
  const [showAdvanced, setShowAdvanced] = useState(false);

  // Edit registration modal.
  const [regTarget, setRegTarget] = useState<Domain | null>(null);
  const [regForm, setRegForm] = useState({
    registrar: "",
    registered_on: "",
    expires_on: "",
    auto_renew: false,
    nameservers: "",
  });
  const [regSaving, setRegSaving] = useState(false);
  const [whoisLoading, setWhoisLoading] = useState(false);

  // Preflight panel state — driven by the Add Domain modal's onBlur.
  // `preflight` holds the most recent /domains/preflight response so
  // we can render its checks list; `preflightLoading` toggles a spinner
  // in the panel; `recheckingId` tracks per-row "Re-check connectivity"
  // clicks so we can disable the button while the request is in-flight.
  const [preflight, setPreflight] = useState<PreflightResult | null>(null);
  const [preflightLoading, setPreflightLoading] = useState(false);
  const [recheckingId, setRecheckingId] = useState<string | null>(null);

  // PHP switch modal
  const [showPhpModal, setShowPhpModal] = useState(false);
  const [phpTarget, setPhpTarget] = useState<Domain | null>(null);
  const [newPhpVersion, setNewPhpVersion] = useState("");
  const [switchingPhp, setSwitchingPhp] = useState(false);

  // 3.1.83 — Document Root override modal. Lets the operator point a
  // domain's nginx vhost at a custom path (Laravel /public, Next.js
  // /out, etc.) without editing nginx configs by hand. Empty input
  // restores the cPanel-default /home/<user>/domains/<domain>/public_html.
  const [showDocRootModal, setShowDocRootModal] = useState(false);
  const [docRootTarget, setDocRootTarget] = useState<Domain | null>(null);
  // Move a domain to another account (platform owner only).
  const [moveTarget, setMoveTarget] = useState<Domain | null>(null);
  const [moveUser, setMoveUser] = useState("");
  const [moving, setMoving] = useState(false);
  const [moveNotes, setMoveNotes] = useState<string[] | null>(null);
  const [newDocRoot, setNewDocRoot] = useState("");
  const [savingDocRoot, setSavingDocRoot] = useState(false);

  // Coming Soon preview modal
  const [showComingSoon, setShowComingSoon] = useState(false);
  const [comingSoonTarget, setComingSoonTarget] = useState<Domain | null>(null);

  // 3.1.115 — right-click a row to open an "all info + all actions"
  // detail modal. infoTarget holds the right-clicked domain (null = closed).
  const [infoTarget, setInfoTarget] = useState<Domain | null>(null);

  // Cloudflare nameserver status for the domain shown in the detail modal, so
  // it can display the assigned Cloudflare nameservers alongside the current
  // ones and offer a "Verify domain" action once they match.
  const [cfNs, setCfNs] = useState<CfNsStatus | null>(null);
  const [cfNsLoading, setCfNsLoading] = useState(false);
  const [verifyingDomain, setVerifyingDomain] = useState(false);
  const [togglingCf, setTogglingCf] = useState(false);
  // PowerDNS (Betazen DNS) delegation status for the domain in the detail modal,
  // so a domain switched to the panel's own DNS shows the nameservers the
  // operator must set at the registrar + whether that cutover has landed.
  const [pdnsNs, setPdnsNs] = useState<PdnsNsStatus | null>(null);
  const [recheckingPdns, setRecheckingPdns] = useState(false);
  // Activating Cloudflare for a not-yet-connected (PowerDNS) domain: connect +
  // enable in one click, straight from the domain drawer.
  const [activatingCf, setActivatingCf] = useState(false);

  useEffect(() => {
    if (!infoTarget) {
      setCfNs(null);
      setPdnsNs(null);
      return;
    }
    let cancelled = false;
    setCfNs(null);
    setPdnsNs(null);
    setCfNsLoading(true);
    api
      .get(`/cloudflare/zones/${encodeURIComponent(infoTarget.domain)}/nameserver-status`)
      .then((r) => { if (!cancelled) setCfNs(r.data?.data ?? r.data); })
      .catch(() => { if (!cancelled) setCfNs(null); })
      .finally(() => { if (!cancelled) setCfNsLoading(false); });
    // PowerDNS delegation status (read-only) — hidden for Cloudflare domains.
    api
      .get(`/domains/${encodeURIComponent(infoTarget.id)}/nameserver-status`)
      .then((r) => { if (!cancelled) setPdnsNs(r.data?.data ?? r.data); })
      .catch(() => { if (!cancelled) setPdnsNs(null); });
    return () => { cancelled = true; };
  }, [infoTarget]);

  function copyText(text: string, label = "Copied") {
    if (!text) return;
    const done = () => toast.success(label);
    if (navigator.clipboard?.writeText) {
      navigator.clipboard.writeText(text).then(done).catch(() => toast.error("Copy failed"));
    } else {
      // Fallback for non-secure contexts (http:// panels).
      const ta = document.createElement("textarea");
      ta.value = text; ta.style.position = "fixed"; ta.style.opacity = "0";
      document.body.appendChild(ta); ta.select();
      try { document.execCommand("copy"); done(); } catch { toast.error("Copy failed"); }
      document.body.removeChild(ta);
    }
  }

  async function verifyDomainOnCloudflare(domain: string) {
    setVerifyingDomain(true);
    try {
      const res = await api.post(`/cloudflare/zones/${encodeURIComponent(domain)}/verify`);
      const st: CfNsStatus = res.data?.data ?? res.data;
      setCfNs(st);
      if (st.state === "active") toast.success("Domain is active on Cloudflare ✓");
      else if (st.state === "pending_activation") toast.success("Verification requested — Cloudflare is activating; check again shortly");
      else toast(st.message || `State: ${st.state}`);
    } catch (e: any) {
      toast.error(e?.response?.data?.error?.message || "Verify failed");
    } finally {
      setVerifyingDomain(false);
    }
  }

  // Per-domain provider toggle: enable = manage this domain's DNS via Cloudflare,
  // disable = switch it to the panel's own PowerDNS (the Cloudflare zone is NOT
  // deleted). Disabling calls the real switch endpoint, which flips the stored
  // provider to PowerDNS, ensures the PowerDNS zone exists, and returns the
  // delegation status (which nameservers to set at the registrar). Refetches the
  // live status so the switch + banner reflect the truth.
  async function toggleCloudflareEnabled(domain: string, enabled: boolean) {
    setTogglingCf(true);
    try {
      if (enabled) {
        await api.post(`/cloudflare/zones/${encodeURIComponent(domain)}/enable`);
        toast.success("Cloudflare enabled for this domain");
        setPdnsNs(null);
      } else {
        const sw = await api.post(`/dns/zones/${encodeURIComponent(domain)}/switch-to-powerdns`);
        setPdnsNs(sw.data?.data ?? sw.data);
        toast.success("Switched to the panel's own DNS (PowerDNS) — set the nameservers shown below at your registrar");
      }
      const r = await api.get(`/cloudflare/zones/${encodeURIComponent(domain)}/nameserver-status`);
      setCfNs(r.data?.data ?? r.data);
    } catch (e: any) {
      toast.error(e?.response?.data?.error?.message || "Failed to update DNS provider");
    } finally {
      setTogglingCf(false);
    }
  }

  // Activate Cloudflare for a domain that has no Cloudflare zone yet (a domain
  // still on the panel's own PowerDNS): connect (find/create the Cloudflare
  // zone, which stamps provider=cloudflare + the assigned nameservers) then
  // turn the per-domain toggle ON. The Cloudflare card is shown optimistically
  // from the connect result so the nameservers to set at the registrar always
  // appear, even if the follow-up live delegation check fails. Only the zone is
  // created here; the live site keeps resolving through PowerDNS until the
  // registrar's nameservers point at Cloudflare, and the DNS records are pushed
  // later by a sync/reconcile once the domain is delegated and active.
  async function activateCloudflare(domain: string) {
    const enc = encodeURIComponent(domain);
    setActivatingCf(true);
    try {
      const cr = await api.post(`/cloudflare/zones/${enc}/connect`);
      const result = cr.data?.data ?? cr.data;
      await api.post(`/cloudflare/zones/${enc}/enable`);
      // Connect + enable both succeeded -> the domain is on Cloudflare now. Drop
      // the PowerDNS card and show the Cloudflare card straight from the connect
      // result, so the assigned nameservers appear even if the live check below
      // fails for any reason.
      setPdnsNs(null);
      setCfNs({
        domain,
        connected: true,
        zone_status: result?.status,
        cf_nameservers: result?.nameservers || [],
        cloudflare_enabled: true,
        state: String(result?.status || "").toLowerCase() === "active" ? "active" : "nameserver_update_required",
      });
      toast.success(result?.created
        ? "Cloudflare zone created \u2014 set the Cloudflare nameservers shown above at your registrar"
        : "Connected to Cloudflare \u2014 set the Cloudflare nameservers shown above at your registrar");
      // Best-effort: refine with a live delegation check. A failure here never
      // undoes the activation above, so it must not surface an error toast.
      try {
        const r = await api.get(`/cloudflare/zones/${enc}/nameserver-status`);
        setCfNs(r.data?.data ?? r.data);
      } catch {
        /* keep the optimistic status set above */
      }
    } catch (e: any) {
      toast.error(e?.response?.data?.error?.message || "Failed to activate Cloudflare");
    } finally {
      setActivatingCf(false);
    }
  }

  // Re-check PowerDNS delegation for the domain in the detail modal (live NS
  // lookup) so the operator sees the registrar cutover land without reopening.
  async function recheckPdnsDelegation(domainId: string) {
    setRecheckingPdns(true);
    try {
      const r = await api.get(`/domains/${encodeURIComponent(domainId)}/nameserver-status`);
      const st: PdnsNsStatus = r.data?.data ?? r.data;
      setPdnsNs(st);
      if (st.state === "ok") toast.success("Delegated to the panel's nameservers ✓");
      else if (st.state === "nameserver_update_required") toast("Registrar nameservers not pointed here yet");
      else if (st.message) toast(st.message);
    } catch (e: any) {
      toast.error(e?.response?.data?.error?.message || "Re-check failed");
    } finally {
      setRecheckingPdns(false);
    }
  }

  useEffect(() => {
    fetchDomains();
    fetchUsers();
  }, []);

  const fetchDomains = async () => {
    setLoading(true);
    try {
      const res = await api.get("/domains", { params: { limit: 10000 } });
      const data = (res.data.data || []).map((d: Domain) => ({
        ...d,
        coming_soon: d.maintenance_mode || d.coming_soon || false,
      }));
      setDomains(data);
      // Drop any selection that referenced a now-stale id (post-delete,
      // post-bulk-upload, etc.) so the Export button never sends a
      // dangling id list to the backend.
      setSelectedIds(new Set());
    } catch {
      // Keep empty state
    } finally {
      setLoading(false);
    }
  };

  const fetchUsers = async () => {
    // Vendors live under /admin/vendors (owner-only), not /users. The
    // /users endpoint uses strict-tenant mode which intentionally hides
    // vendor_admin accounts — so fetching from there left the dropdown
    // empty and blocked domain creation.
    if (!isAdmin) return;
    try {
      const res = await api.get("/admin/vendors?limit=500");
      const rows = (res.data?.data || []) as Array<{ id: string; username: string; name: string; status?: string }>;
      setUsersList(
        rows
          .filter((r) => r.username && (r.status ?? "active") === "active")
          .map((r) => ({ id: r.id, username: r.username, name: r.name, role: "vendor" }))
      );
    } catch {
      // Keep empty
    }
  };

  // runPreflightForCreate calls /domains/preflight, which combines
  // whois + DNS + IP match + firewall checks into one round-trip. The
  // result drives both the new "Preflight checks" panel and the
  // existing Registration details auto-fill (registrar / dates). We
  // keep the "only overwrite empty fields" rule on those date /
  // registrar fields so an operator's manual edits aren't clobbered
  // by a slow async response. Silent on failure — preflight may fail
  // for legitimate reasons (whois rate-limit, brand-new domain, no
  // DNS record yet) and the operator can still create the domain.
  const runPreflightForCreate = async (rawName: string) => {
    const name = rawName.trim().toLowerCase();
    if (!name || !/^[a-z0-9][a-z0-9.-]*\.[a-z]{2,}$/i.test(name)) return;
    setPreflightLoading(true);
    setWhoisLoading(true);
    try {
      const res = await api.post("/domains/preflight", { domain: name });
      const data = res.data?.data as PreflightResult | undefined;
      if (!data) return;
      setPreflight(data);
      // Normalise the dates into yyyy-mm-dd for the <input type=date>.
      const normDate = (s?: string | null): string => {
        if (!s) return "";
        const d = new Date(s);
        if (!Number.isFinite(d.getTime())) return "";
        return d.toISOString().slice(0, 10);
      };
      setForm((p) => ({
        ...p,
        registrar: p.registrar || (data.registrar || "").trim(),
        registered_on: p.registered_on || normDate(data.registered_on),
        expires_on: p.expires_on || normDate(data.expires_on),
      }));
    } catch {
      // Non-fatal: the operator can still fill the fields manually.
    } finally {
      setPreflightLoading(false);
      setWhoisLoading(false);
    }
  };

  const openMove = (d: Domain, user = "") => {
    setMoveTarget(d);
    setMoveUser(user === d.user ? "" : user);
    setMoveNotes(null);
  };

  const handleMove = async () => {
    if (!moveTarget || !moveUser) return;
    setMoving(true);
    try {
      const res = await api.post(`/domains/${moveTarget.id}/move`, { user: moveUser }, { timeout: 300000 });
      const notes: string[] = res.data?.data?.notes || [];
      toast.success(`${moveTarget.domain} is now under ${moveUser}`);
      if (notes.length > 0) setMoveNotes(notes);
      else setMoveTarget(null);
      fetchDomains();
    } catch (e: any) {
      toast.error(e?.response?.data?.error?.message || "Failed to move the domain", { duration: 8000 });
    } finally {
      setMoving(false);
    }
  };

  const handleCreate = async () => {
    if (!form.domain || !form.user) {
      toast.error("Domain and user are required");
      return;
    }
    // Already on this server under another account: offer to move it instead of
    // failing with "already exists".
    const wanted = form.domain.trim().toLowerCase();
    const existing = isAdmin ? domains.find((d) => d.domain.toLowerCase() === wanted) : undefined;
    if (existing && existing.user !== form.user) {
      setShowAddModal(false);
      openMove(existing, form.user);
      return;
    }
    setCreating(true);
    try {
      // Adding a domain also issues its SSL certificate (with retries), which
      // can take well over the client's default 30s.
      await api.post("/domains", form, { timeout: 300000 });
      toast.success(`Domain ${form.domain} created successfully`);
      setShowAddModal(false);
      setForm({
        domain: "", user: isAdmin ? "" : (authUser?.username || ""), php_version: "8.2",
        environment: "prod",
        dns_provider: "powerdns", cf_proxy: "on", subdomain_mail: false,
        disk_quota_mb: 5120, bandwidth_limit_gb: 100,
        max_databases: 10, max_email_accounts: 50, max_subdomains: 20, max_apps: 5,
        registrar: "", registered_on: "", expires_on: "", auto_renew: false,
      });
      setShowAdvanced(false);
      setPreflight(null);
      fetchDomains();
    } catch (err: any) {
      const msg = err.response?.data?.error?.message || "Failed to create domain";
      toast.error(msg);
      // A timeout, or "already exists", means the domain may be on the server
      // although this list does not show it yet.
      fetchDomains();
    } finally {
      setCreating(false);
    }
  };

  // recheckRow re-runs the connectivity preflight for an existing
  // domain row. The backend persists the new resolved_ip /
  // ip_matches_server / last_checked_at fields back onto the Domain
  // doc so a follow-up fetchDomains() picks up the fresh badge state.
  // handleBulkWhoisRefresh — runs RDAP/whois for every selected domain
  // (or every visible domain when none selected) and overwrites
  // registrar / registered_on / expires_on / nameservers in one call.
  // Confirms first because RDAP can be slow (1–3 s per domain) and the
  // operator should know they're about to wait.
  const handleBulkWhoisRefresh = async () => {
    const useSelection = selectedIds.size > 0;
    const targetCount = useSelection ? selectedIds.size : domains.length;
    if (targetCount === 0) {
      toast.error("No domains to refresh");
      return;
    }
    const ok = await confirmAction({
      title: `Recheck registration for ${targetCount} domain${targetCount === 1 ? "" : "s"}?`,
      description:
        `Re-runs WHOIS / RDAP for ${useSelection ? "the selected" : "every visible"} domain ` +
        `and overwrites the stored registrar, registration date, expiry date, and nameservers ` +
        `with the live registry response. This is non-destructive — it only updates the ` +
        `registration columns. RDAP takes ~1–3 seconds per domain so this can take a minute or two.`,
      confirmLabel: "Recheck all",
    });
    if (!ok) return;
    setWhoisBulkRunning(true);
    setWhoisBulkResult(null);
    try {
      const body = useSelection
        ? { ids: Array.from(selectedIds) }
        : { all: true };
      const res = await api.post("/domains/whois-refresh-bulk", body);
      const data = res.data?.data;
      setWhoisBulkResult(data);
      await fetchDomains();
      toast.success(
        `WHOIS refresh: ${data?.successes ?? 0} ok` +
          (data?.failures ? `, ${data.failures} failed` : "")
      );
    } catch (err: any) {
      toast.error(err?.response?.data?.error?.message || "Bulk refresh failed");
    } finally {
      setWhoisBulkRunning(false);
    }
  };

  const recheckRow = async (d: Domain) => {
    setRecheckingId(d.id);
    try {
      const res = await api.post(`/domains/${d.id}/recheck`);
      const data = res.data?.data as PreflightResult | undefined;
      await fetchDomains();
      if (data && data.ip_matches_server === false) {
        toast(
          `Domain does not point to this server (resolves to ${
            (data.resolved_ips || []).join(", ") || "—"
          }, server is ${data.server_ip || "—"})`,
          { icon: "⚠️", style: { background: "#451a03", color: "#fde68a", border: "1px solid #b45309" } }
        );
      } else {
        toast.success(`Re-checked ${d.domain}`);
      }
    } catch (err: any) {
      toast.error(err?.response?.data?.error?.message || "Re-check failed");
    } finally {
      setRecheckingId(null);
    }
  };

  // changeEnvironment flips a row's deployment tier inline via the
  // existing PUT /domains/:id update path (the service whitelists +
  // normalizes `environment`). Optimistic: the badge updates instantly
  // and reverts if the request fails.
  const changeEnvironment = async (d: Domain, value: string) => {
    if (value === (d.environment || "prod")) return;
    const prev = d.environment;
    setDomains((list) => list.map((row) => (row.id === d.id ? { ...row, environment: value } : row)));
    try {
      await api.put(`/domains/${d.id}`, { environment: value });
      toast.success(`${d.domain} → ${envMeta(value).label}`);
    } catch (err: any) {
      setDomains((list) => list.map((row) => (row.id === d.id ? { ...row, environment: prev } : row)));
      toast.error(err?.response?.data?.error?.message || "Failed to update environment");
    }
  };

  const handleDelete = async (id: string, domain: string) => {
    if (!await confirmAction({ title: "Delete?", description: `Are you sure you want to delete ${domain}? This will remove domain files, DNS zone, and all associated data.`, danger: true, confirmLabel: "Delete" })) return;
    try {
      await api.delete(`/domains/${id}`, { data: { confirm: true } });
      toast.success(`Domain ${domain} deleted`);
      fetchDomains();
    } catch {
      toast.error("Failed to delete domain");
    }
  };

  const handleSuspend = async (id: string, domain: string) => {
    try {
      await api.patch(`/domains/${id}/suspend`);
      toast.success(`Domain ${domain} suspended`);
      fetchDomains();
    } catch {
      toast.error("Failed to suspend domain");
    }
  };

  // --- Edit registration (whois) ---
  const openEditRegistration = (d: Domain) => {
    setRegTarget(d);
    setRegForm({
      registrar: d.registrar || "",
      registered_on: (d.registered_on || "").slice(0, 10),
      expires_on: (d.expires_on || "").slice(0, 10),
      auto_renew: !!d.auto_renew,
      nameservers: (d.nameservers || []).join(", "),
    });
  };
  const saveRegistration = async () => {
    if (!regTarget) return;
    setRegSaving(true);
    try {
      const ns = regForm.nameservers
        .split(",")
        .map((n) => n.trim())
        .filter(Boolean);
      await api.patch(`/domains/${regTarget.id}/registration`, {
        registrar: regForm.registrar,
        registered_on: regForm.registered_on,
        expires_on: regForm.expires_on,
        auto_renew: regForm.auto_renew,
        nameservers: ns,
      });
      toast.success("Registration updated");
      setRegTarget(null);
      fetchDomains();
    } catch (err: any) {
      toast.error(err?.response?.data?.error?.message || "Failed to update registration");
    } finally {
      setRegSaving(false);
    }
  };
  const refreshWhois = async () => {
    if (!regTarget) return;
    setWhoisLoading(true);
    try {
      const res = await api.post(`/domains/${regTarget.id}/whois-refresh`);
      const data = res.data?.data || {};
      // The old implementation only sliced the first 10 chars when the
      // string started with YYYY-MM-DD. Real WHOIS output for many TLDs
      // ("17-Apr-2026", "2026.04.17", "2 Jan 2026") fails that test and
      // the field silently reverts to empty — which is the symptom that
      // made operators report "whois fills nothing, save does nothing".
      // normaliseDate is now permissive: Date.parse covers most shapes,
      // with an explicit fallback for the "2-Jan-2026" family that
      // older Chrome / Safari don't parse reliably.
      const normaliseDate = (v: string): string => {
        if (!v) return "";
        const t = Date.parse(v);
        if (Number.isFinite(t)) {
          return new Date(t).toISOString().slice(0, 10);
        }
        // Fallback: "DD-Mon-YYYY" / "DD Mon YYYY" → rebuild as Mon DD YYYY
        const m = v.match(/^(\d{1,2})[\s-](\w{3,})[\s-](\d{4})$/);
        if (m) {
          const t2 = Date.parse(`${m[2]} ${m[1]} ${m[3]}`);
          if (Number.isFinite(t2)) return new Date(t2).toISOString().slice(0, 10);
        }
        return "";
      };
      const newRegistered = normaliseDate(data.registered_on);
      const newExpires = normaliseDate(data.expires_on);
      const newRegistrar = (data.registrar || "").trim();
      const newNS = (data.nameservers || []).join(", ");
      // Prefer the freshly-fetched values — the whole point of clicking
      // "Refresh from whois" is that the server-side values should
      // override whatever was previously in the form. Only fall back
      // to the existing value when whois couldn't find a new one.
      setRegForm((prev) => ({
        ...prev,
        registrar: newRegistrar || prev.registrar,
        registered_on: newRegistered || prev.registered_on,
        expires_on: newExpires || prev.expires_on,
        nameservers: newNS || prev.nameservers,
      }));
      const got: string[] = [];
      if (newRegistrar) got.push(`registrar: ${newRegistrar}`);
      if (newRegistered) got.push(`purchased ${newRegistered}`);
      if (newExpires) got.push(`expires ${newExpires}`);
      if (got.length > 0) {
        toast.success(`WHOIS: ${got.join(" · ")} — click Save to persist`);
      } else {
        toast("WHOIS returned no parseable dates for this TLD — fill manually", { icon: "ℹ️" });
      }
    } catch (err: any) {
      toast.error(err?.response?.data?.error?.message || "Whois lookup failed");
    } finally {
      setWhoisLoading(false);
    }
  };

  const handleUnsuspend = async (id: string, domain: string) => {
    try {
      await api.patch(`/domains/${id}/unsuspend`);
      toast.success(`Domain ${domain} unsuspended`);
      fetchDomains();
    } catch {
      toast.error("Failed to unsuspend domain");
    }
  };

  const openPhpSwitch = (d: Domain) => {
    setPhpTarget(d);
    setNewPhpVersion(d.php_version);
    setShowPhpModal(true);
  };

  const handleSwitchPhp = async () => {
    if (!phpTarget) return;
    setSwitchingPhp(true);
    try {
      await api.patch(`/domains/${phpTarget.id}/php`, { php_version: newPhpVersion });
      toast.success(`PHP switched to ${newPhpVersion} for ${phpTarget.domain}`);
      setShowPhpModal(false);
      fetchDomains();
    } catch {
      toast.error("Failed to switch PHP version");
    } finally {
      setSwitchingPhp(false);
    }
  };

  // 3.1.83 — Document Root override. Same modal shape as PHP switch:
  // pre-fill with the current value (empty = default), let the operator
  // edit, PATCH /domains/:id/document-root. Empty string clears the
  // override so nginx falls back to the cPanel layout. The backend
  // rewrites both the HTTP and SSL vhost (whichever is active), reloads
  // nginx, and persists to mongo in one call.
  const openDocRootEdit = (d: Domain) => {
    setDocRootTarget(d);
    setNewDocRoot(d.document_root || "");
    setShowDocRootModal(true);
  };

  const handleSaveDocRoot = async () => {
    if (!docRootTarget) return;
    const trimmed = newDocRoot.trim();
    // Cheap client-side guard so an obvious typo doesn't make a
    // round-trip; the backend re-validates and rejects with a
    // friendlier message if it still ends up wrong.
    if (trimmed !== "" && !trimmed.startsWith("/")) {
      toast.error("Document root must be an absolute path (start with /)");
      return;
    }
    setSavingDocRoot(true);
    try {
      await api.patch(`/domains/${docRootTarget.id}/document-root`, { document_root: trimmed });
      toast.success(
        trimmed === ""
          ? `Document root reset to default for ${docRootTarget.domain}`
          : `Document root updated for ${docRootTarget.domain}`,
      );
      setShowDocRootModal(false);
      fetchDomains();
    } catch (e: any) {
      toast.error(e?.response?.data?.error?.message || "Failed to update document root");
    } finally {
      setSavingDocRoot(false);
    }
  };

  // Default docroot path shown as placeholder + reset target. Matches
  // the backend's defaultDocRoot() so the UI and server agree on what
  // "no override" means.
  const defaultDocRootFor = (d: Domain | null) =>
    d ? `/home/${d.user}/domains/${d.domain}/public_html` : "";

  const handleToggleForceSSL = async (d: Domain) => {
    const enabling = !d.force_ssl;
    try {
      await api.post(`/ssl/${d.domain}/force-ssl`, { enable: enabling });
      toast.success(`Force HTTPS ${enabling ? "enabled" : "disabled"} for ${d.domain}`);
      setDomains((prev) =>
        prev.map((dom) => dom.id === d.id ? { ...dom, force_ssl: enabling } : dom)
      );
    } catch {
      toast.error("Failed to toggle Force HTTPS");
    }
  };

  const handleEnableMail = async (d: Domain) => {
    try {
      await api.post(`/domains/${d.id}/enable-mail`);
      toast.success(`Mail enabled for ${d.domain}`);
      setDomains((prev) => prev.map((dom) => (dom.id === d.id ? { ...dom, mail: true } : dom)));
    } catch (err: any) {
      toast.error(err?.response?.data?.error?.message || "Failed to enable mail");
    }
  };

  // handleBulkEnableMail — turns mail ON for every selected domain in one
  // call. Mirrors handleBulkWhoisRefresh: a `running` flag drives the
  // button, the list is refetched so mail-off badges clear, and the
  // selection is cleared afterwards.
  const handleBulkEnableMail = async () => {
    if (selectedIds.size === 0) {
      toast.error("No domains selected");
      return;
    }
    setBulkMailRunning(true);
    try {
      const res = await api.post("/domains/bulk-enable-mail", { ids: Array.from(selectedIds) });
      const data = res.data?.data || {};
      const success = data.success ?? 0;
      const failed = data.failed ?? 0;
      if (failed === 0) {
        toast.success(`Mail enabled: ${success} ok, ${failed} failed`);
      } else {
        toast.error(`Mail enabled: ${success} ok, ${failed} failed`);
      }
      await fetchDomains();
      setSelectedIds(new Set());
    } catch (err: any) {
      toast.error(err?.response?.data?.error?.message || "Bulk enable mail failed");
    } finally {
      setBulkMailRunning(false);
    }
  };

  const handlePublishBimi = async (d: Domain) => {
    try {
      // Is a shared mail logo already uploaded? (One SVG is shared across all
      // domains; the per-domain action just publishes the default._bimi record.)
      let logoSet = false;
      try {
        const r = await api.get("/config/mail-logo");
        logoSet = !!r.data?.data?.logo_set;
      } catch { /* treat as not-set → offer upload */ }

      // No logo yet → let the operator upload one right here (SVG only — BIMI
      // requires SVG Tiny 1.2 PS, raster jpg/png can't be a valid BIMI logo).
      if (!logoSet) {
        const file = await pickBimiFile();
        if (!file) return; // cancelled
        if (!/\.svg$/i.test(file.name) && file.type !== "image/svg+xml") {
          toast.error("BIMI logo must be an SVG file (.svg)");
          return;
        }
        if (file.size > 32 * 1024) {
          toast.error("SVG must be under 32 KB (BIMI limit)");
          return;
        }
        const svg = await file.text();
        const up = await api.put("/config/mail-logo", { svg });
        const uw: string[] = up.data?.data?.warnings || [];
        toast.success("Logo uploaded");
        if (uw.length) toast(uw[0], { icon: "ℹ️", duration: 9000 });
      }

      const res = await api.post(`/domains/${d.id}/bimi`);
      const st = res.data?.data || {};
      toast.success(`BIMI logo published for ${d.domain}`);

      // BIMI shows nothing unless DMARC is enforced (p=quarantine/reject). If it's
      // still p=none, offer to fix it right here — the #1 reason a logo never shows.
      if (st.dmarc_enforced === false) {
        const pol = st.dmarc_policy || "not set";
        const go = await confirmAction({
          title: "Enforce DMARC?",
          description: `BIMI needs DMARC p=quarantine or p=reject — ${d.domain} is currently "${pol}", so the logo will NOT show in any mail client. Set it to p=quarantine now? (Safe if this domain sends mail only through this server.)`,
          confirmLabel: "Enforce DMARC",
        });
        if (go) {
          try {
            await api.post(`/domains/${d.id}/dmarc-enforce`, { policy: "quarantine" });
            toast.success("DMARC set to p=quarantine");
          } catch (e: any) {
            toast.error(e?.response?.data?.error?.message || "Failed to enforce DMARC");
          }
        }
      }
      // Gmail specifically needs a VMC (paid). Remind once so expectations are right.
      if (!st.vmc_set) {
        toast("Note: Gmail shows a BIMI logo ONLY with a VMC (paid cert). Apple Mail/Yahoo show without it. Add a VMC on Server Settings → Mail Logo.",
          { icon: "ℹ️", duration: 11000 });
      }
    } catch (err: any) {
      toast.error(err?.response?.data?.error?.message || err?.response?.data?.message || "Failed to publish BIMI logo");
    }
  };

  const handleToggleComingSoon = async (d: Domain) => {
    const enabling = !d.coming_soon;
    try {
      const endpoint = enabling
        ? `/maintenance/domains/${d.domain}/enable`
        : `/maintenance/domains/${d.domain}/disable`;
      await api.post(endpoint);
      toast.success(`Coming Soon page ${enabling ? "enabled" : "disabled"} for ${d.domain}`);
      setDomains((prev) =>
        prev.map((dom) => dom.id === d.id ? { ...dom, coming_soon: enabling } : dom)
      );
    } catch {
      toast.error("Failed to toggle Coming Soon page");
    }
  };

  const openComingSoonPreview = (d: Domain) => {
    setComingSoonTarget(d);
    setShowComingSoon(true);
  };

  const openFileManager = (d: Domain) => {
    navigate(`/files?path=/home/${d.user}/domains/${d.domain}/public_html`);
  };

  // 3.1.88 — Source filter. Empty string = "All sources" (no filter);
  // "manual" / "bulk_upload" / "api" / "transfer" filter to that origin.
  // Legacy rows with no `source` field are treated as "manual" to match
  // the badge fallback rule.
  const [sourceFilter, setSourceFilter] = useState<string>("");
  // 3.1.102 — Environment filter. Empty string = "All" (no filter).
  // Legacy rows with no `environment` are treated as "prod" to match
  // the badge fallback rule.
  const [environmentFilter, setEnvironmentFilter] = useState<string>("");
  const filtered = domains.filter((d) => {
    if (search) {
      const s = search.toLowerCase();
      if (!d.domain.toLowerCase().includes(s) && !(d.user || "").toLowerCase().includes(s)) {
        return false;
      }
    }
    if (sourceFilter) {
      const effectiveSource = d.source || "manual";
      if (effectiveSource !== sourceFilter) return false;
    }
    if (environmentFilter) {
      const effectiveEnv = (d.environment || "prod").toLowerCase();
      if (effectiveEnv !== environmentFilter) return false;
    }
    return true;
  });
  // Per-source counts shown next to each option in the dropdown so the
  // operator sees what's available before clicking.
  const sourceCounts = useMemo(() => {
    const counts: Record<string, number> = { manual: 0, bulk_upload: 0, api: 0, transfer: 0 };
    for (const d of domains) {
      const k = d.source || "manual";
      counts[k] = (counts[k] || 0) + 1;
    }
    return counts;
  }, [domains]);
  // Per-environment counts shown next to each filter pill.
  const envCounts = useMemo(() => {
    const counts: Record<string, number> = { prod: 0, dev: 0, test: 0, local: 0 };
    for (const d of domains) {
      const k = envMeta(d.environment).key;
      counts[k] = (counts[k] || 0) + 1;
    }
    return counts;
  }, [domains]);
  const pg = usePagination("whm-domains");
  useEffect(() => { pg.setTotal(filtered.length); pg.setPage(1); }, [search, sourceFilter, environmentFilter, filtered.length]);
  const paged = filtered.slice((pg.page - 1) * pg.limit, pg.page * pg.limit);

  // Selection helpers — kept inline so the column-render lambdas stay
  // readable. toggleOne flips one row; toggleAllVisible flips every
  // row currently in the filtered view (the "Select All" header
  // checkbox respects the operator's search state).
  const toggleOne = (id: string) =>
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
  const allFilteredIds = filtered.map((d) => d.id);
  const allSelected = allFilteredIds.length > 0 && allFilteredIds.every((id) => selectedIds.has(id));
  const someSelected = !allSelected && allFilteredIds.some((id) => selectedIds.has(id));
  const toggleAllVisible = () => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (allSelected) for (const id of allFilteredIds) next.delete(id);
      else for (const id of allFilteredIds) next.add(id);
      return next;
    });
  };

  // Export: download the current selection as CSV / XLSX. When
  // nothing's selected we send `all=true` so the file is the
  // operator's full list; the backend handler enforces tenant scope.
  const downloadExport = async (format: "csv" | "xlsx") => {
    setExporting(format);
    try {
      const params: Record<string, string> = { format };
      if (selectedIds.size > 0) params.ids = Array.from(selectedIds).join(",");
      else params.all = "true";
      const res = await api.get("/domains/export", { params, responseType: "blob" });
      const blob = res.data as Blob;
      const url = URL.createObjectURL(blob);
      const a = document.createElement("a");
      a.href = url;
      const cd = (res.headers as Record<string, string>)["content-disposition"] || "";
      const m = /filename=\"?([^\";]+)\"?/.exec(cd);
      a.download = m?.[1] || `domains-export.${format}`;
      document.body.appendChild(a);
      a.click();
      a.remove();
      URL.revokeObjectURL(url);
      const count = selectedIds.size > 0 ? selectedIds.size : filtered.length;
      toast.success(`Exported ${count} domain${count === 1 ? "" : "s"} as ${format.toUpperCase()}`);
    } catch (e) {
      toast.error((e as { message?: string }).message || "Export failed");
    } finally {
      setExporting(null);
    }
  };

  const columns = [
    {
      // Row-selection checkbox column. Header renders the Select All
      // tri-state checkbox; the indeterminate ref-callback sets the
      // visual `-` glyph DOM-side because React doesn't surface the
      // indeterminate property as a regular controlled prop.
      header: (
        <input
          type="checkbox"
          aria-label="Select all visible domains"
          checked={allSelected}
          ref={(el) => { if (el) el.indeterminate = someSelected; }}
          onChange={toggleAllVisible}
          className="h-4 w-4 cursor-pointer accent-blue-500"
        />
      ),
      accessor: (d: Domain) => (
        <input
          type="checkbox"
          aria-label={`Select ${d.domain}`}
          checked={selectedIds.has(d.id)}
          onChange={() => toggleOne(d.id)}
          onClick={(e) => e.stopPropagation()}
          className="h-4 w-4 cursor-pointer accent-blue-500"
        />
      ),
    },
    {
      header: "Domain",
      accessor: (d: Domain) => (
        <div>
          <div className="flex items-center gap-2">
            <Globe size={14} className="text-blue-400" />
            <span className="font-medium text-panel-text">{d.domain}</span>
            {d.coming_soon && (
              <span className="px-1.5 py-0.5 rounded text-[10px] font-medium bg-amber-500/10 text-amber-400 border border-amber-500/20">
                COMING SOON
              </span>
            )}
            {d.ip_matches_server === false && d.last_checked_at && (
              <span
                className="px-1.5 py-0.5 rounded text-[10px] font-medium bg-red-500/10 text-red-400 border border-red-500/20"
                title={`Resolves to ${d.resolved_ip || "—"} — DNS update required`}
              >
                IP MISMATCH
              </span>
            )}
          </div>
          <span className="text-xs text-panel-muted ml-6 flex items-center gap-1">
              <User size={10} />
              {d.user}
              {(() => {
                const u = usersList.find((u) => u.username === d.user);
                return u ? <span className="text-panel-muted/60">({u.name})</span> : null;
              })()}
            </span>
        </div>
      ),
    },
    {
      header: "Status",
      accessor: (d: Domain) => <StatusBadge status={d.status} />,
    },
    {
      header: "Source",
      accessor: (d: Domain) => {
        const m = sourceMeta(d.source);
        return (
          <span
            className={`px-2 py-0.5 rounded text-[10px] font-medium border ${m.cls}`}
            title={m.title}
          >
            {m.label}
          </span>
        );
      },
    },
    {
      // 3.1.102 — inline-editable deployment tier. Rendered as a
      // badge-styled <select> so the operator can re-tag a domain
      // without opening a modal; onChange PUTs the new value.
      header: "Env",
      accessor: (d: Domain) => {
        const m = envMeta(d.environment);
        return (
          <select
            value={m.key}
            onChange={(e) => changeEnvironment(d, e.target.value)}
            onClick={(e) => e.stopPropagation()}
            title={`${m.title} — click to change`}
            className={`px-1.5 py-0.5 rounded text-[10px] font-medium border cursor-pointer bg-transparent focus:outline-none ${m.cls}`}
          >
            {ENVIRONMENTS.map((env) => (
              <option key={env} value={env} className="bg-panel-surface text-panel-text">
                {envMeta(env).label}
              </option>
            ))}
          </select>
        );
      },
    },
    {
      header: "SSL",
      accessor: (d: Domain) => (
        <div className="flex items-center gap-2">
          <span className={d.ssl_active ? "text-green-400 text-sm" : "text-panel-muted text-sm"}>
            {d.ssl_active ? "Active" : "None"}
          </span>
          {d.ssl_active && (
            <button
              onClick={() => handleToggleForceSSL(d)}
              className={`relative inline-flex h-5 w-9 items-center rounded-full transition-colors ${
                d.force_ssl ? "bg-green-500" : "bg-panel-border"
              }`}
              title={d.force_ssl ? "HTTPS forced — click to disable" : "Click to force HTTPS redirect"}
            >
              <span className={`inline-block h-3.5 w-3.5 rounded-full bg-white transition-transform ${
                d.force_ssl ? "translate-x-4" : "translate-x-0.5"
              }`} />
            </button>
          )}
        </div>
      ),
    },
    {
      header: "PHP",
      accessor: (d: Domain) => (
        <button
          onClick={() => openPhpSwitch(d)}
          className="inline-flex items-center gap-1 px-2 py-0.5 rounded bg-panel-bg border border-panel-border text-xs text-panel-muted hover:text-blue-400 hover:border-blue-500/30 transition-colors"
        >
          <Code size={10} />
          {d.php_version}
        </button>
      ),
    },
    {
      header: "Disk",
      accessor: (d: Domain) => (
        <span className="text-panel-muted text-sm flex items-center gap-1">
          <HardDrive size={12} />
          {d.disk_quota_mb >= 1024 ? `${(d.disk_quota_mb / 1024).toFixed(0)} GB` : `${d.disk_quota_mb} MB`}
        </span>
      ),
    },
    {
      header: "Expires",
      accessor: (d: Domain) => {
        const days = daysUntil(d.expires_on);
        return (
          <span
            className={`inline-flex items-center gap-1 px-2 py-0.5 rounded border text-xs font-medium ${expiryBadgeClass(days)}`}
            title={d.expires_on ? `Registrar: ${d.registrar || "—"} · ${d.auto_renew ? "Auto-renew: ON" : "Auto-renew: OFF"}` : "Registration not tracked"}
          >
            <Calendar size={10} />
            {expiryLabel(d.expires_on)}
          </span>
        );
      },
    },
    {
      header: "Created",
      accessor: (d: Domain) => (
        <span className="text-panel-muted text-xs">
          {new Date(d.created_at).toLocaleDateString()}
        </span>
      ),
    },
    {
      header: "Actions",
      accessor: (d: Domain) => (
        <div className="flex items-center gap-1">
          <button
            onClick={() => openFileManager(d)}
            title="File Manager"
            className="p-1.5 rounded hover:bg-panel-bg text-panel-muted hover:text-blue-400 transition-colors"
          >
            <FolderOpen size={14} />
          </button>
          <button
            onClick={() => openComingSoonPreview(d)}
            title="Coming Soon Page"
            className={`p-1.5 rounded hover:bg-panel-bg transition-colors ${
              d.coming_soon ? "text-amber-400" : "text-panel-muted hover:text-amber-400"
            }`}
          >
            <Clock size={14} />
          </button>
          {d.status === "active" ? (
            <button
              onClick={() => handleSuspend(d.id, d.domain)}
              title="Suspend"
              className="p-1.5 rounded hover:bg-panel-bg text-panel-muted hover:text-yellow-400 transition-colors"
            >
              <PauseCircle size={14} />
            </button>
          ) : (
            <button
              onClick={() => handleUnsuspend(d.id, d.domain)}
              title="Unsuspend"
              className="p-1.5 rounded hover:bg-panel-bg text-panel-muted hover:text-green-400 transition-colors"
            >
              <PlayCircle size={14} />
            </button>
          )}
          <button
            onClick={() => openEditRegistration(d)}
            title="Edit registration (registrar, purchase date, expiry, nameservers)"
            className="p-1.5 rounded hover:bg-panel-bg text-panel-muted hover:text-cyan-400 transition-colors"
          >
            <FileText size={14} />
          </button>
          <button
            onClick={() => openDocRootEdit(d)}
            title={d.document_root
              ? `Document root: ${d.document_root} (click to change)`
              : "Set document root (override the default /public_html — point at Laravel /public, Next.js /out, etc.)"}
            className={`p-1.5 rounded hover:bg-panel-bg transition-colors ${
              d.document_root ? "text-purple-400 hover:text-purple-300" : "text-panel-muted hover:text-purple-400"
            }`}
          >
            <FolderTree size={14} />
          </button>
          {isAdmin && (
            <button
              onClick={() => openMove(d)}
              title="Move to another account"
              className="p-1.5 rounded hover:bg-panel-bg text-panel-muted hover:text-blue-400 transition-colors"
            >
              <ArrowRightLeft size={14} />
            </button>
          )}
          <button
            onClick={() => recheckRow(d)}
            disabled={recheckingId === d.id}
            title="Re-check connectivity (DNS, IP match, firewall)"
            className={`p-1.5 rounded hover:bg-panel-bg transition-colors disabled:opacity-50 ${
              d.ip_matches_server === false && d.last_checked_at
                ? "text-red-400 hover:text-red-300"
                : "text-panel-muted hover:text-blue-400"
            }`}
          >
            <Activity size={14} className={recheckingId === d.id ? "animate-pulse" : ""} />
          </button>
          <a
            href={`https://${d.domain}`}
            target="_blank"
            rel="noopener noreferrer"
            className="p-1.5 rounded hover:bg-panel-bg text-panel-muted hover:text-panel-text transition-colors"
            title="Visit site"
          >
            <ExternalLink size={14} />
          </a>
          <button
            onClick={() => handleDelete(d.id, d.domain)}
            title="Delete"
            className="p-1.5 rounded hover:bg-panel-bg text-panel-muted hover:text-red-400 transition-colors"
          >
            <Trash2 size={14} />
          </button>
        </div>
      ),
    },
  ];

  const inputClass =
    "w-full px-3 py-2 bg-panel-bg border border-panel-border rounded-lg text-panel-text text-sm placeholder-panel-muted/50 focus:outline-none focus:border-blue-500";

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-xl font-bold text-panel-text">Domains</h1>
          <p className="text-panel-muted text-sm mt-1">
            Manage your server domains and virtual hosts
          </p>
        </div>
        <div className="flex items-center gap-2">
          <Button
            onClick={fetchDomains}
            className="flex items-center gap-2 px-3 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-muted hover:text-panel-text transition-colors text-sm"
          >
            <RefreshCw size={14} className={loading ? "animate-spin" : ""} />
            Refresh
          </Button>
          <Button
            onClick={() => downloadExport("csv")}
            disabled={exporting !== null}
            title={selectedIds.size > 0 ? `Export ${selectedIds.size} selected as CSV` : "Export all domains as CSV"}
            className="flex items-center gap-2 px-3 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-text hover:bg-panel-border/40 transition-colors text-sm disabled:opacity-50"
          >
            <FileText size={14} />
            {exporting === "csv" ? "Exporting…" : selectedIds.size > 0 ? `Export ${selectedIds.size} (CSV)` : "Export CSV"}
          </Button>
          <Button
            onClick={() => downloadExport("xlsx")}
            disabled={exporting !== null}
            title={selectedIds.size > 0 ? `Export ${selectedIds.size} selected as Excel` : "Export all domains as Excel"}
            className="flex items-center gap-2 px-3 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-text hover:bg-panel-border/40 transition-colors text-sm disabled:opacity-50"
          >
            <FileText size={14} />
            {exporting === "xlsx" ? "Exporting…" : selectedIds.size > 0 ? `Export ${selectedIds.size} (Excel)` : "Export Excel"}
          </Button>
          <Button
            onClick={() => setShowBulkModal(true)}
            className="flex items-center gap-2 px-3 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-text hover:bg-panel-border/40 transition-colors text-sm"
          >
            <Upload size={14} />
            Bulk Upload
          </Button>
          <Button
            onClick={handleBulkWhoisRefresh}
            disabled={whoisBulkRunning}
            title={
              selectedIds.size > 0
                ? `Recheck registration (WHOIS / RDAP) for the ${selectedIds.size} selected domain(s)`
                : "Recheck registration (WHOIS / RDAP) for every domain — overwrites registrar / expiry / nameservers"
            }
            className="flex items-center gap-2 px-3 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-text hover:bg-panel-border/40 transition-colors text-sm disabled:opacity-50"
          >
            <RotateCw size={14} className={whoisBulkRunning ? "animate-spin" : ""} />
            {whoisBulkRunning
              ? "Rechecking…"
              : selectedIds.size > 0
              ? `Recheck WHOIS (${selectedIds.size})`
              : "Recheck WHOIS"}
          </Button>
          {selectedIds.size > 0 && (
            <Button
              onClick={handleBulkEnableMail}
              disabled={bulkMailRunning}
              title={`Enable mail for the ${selectedIds.size} selected domain(s)`}
              className="flex items-center gap-2 px-3 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-text hover:bg-panel-border/40 transition-colors text-sm disabled:opacity-50"
            >
              <Mail size={14} className={bulkMailRunning ? "animate-pulse" : ""} />
              {bulkMailRunning ? "Enabling…" : "Enable Mail"}
            </Button>
          )}
          {selectedIds.size > 0 && (
            <Button
              onClick={() => setShowBulkDeleteModal(true)}
              className="flex items-center gap-2 px-3 py-2 bg-red-600/20 hover:bg-red-600/30 border border-red-500/40 rounded-lg text-red-200 hover:text-red-100 transition-colors text-sm font-medium"
              title={`Delete ${selectedIds.size} selected domains (OTP-gated)`}
            >
              <Trash2 size={14} />
              Delete {selectedIds.size} Selected
            </Button>
          )}
          <Button
            onClick={() => setShowAddModal(true)}
            className="flex items-center gap-2 px-4 py-2 bg-blue-600 hover:bg-blue-700 text-white rounded-lg text-sm font-medium transition-colors"
          >
            <Plus size={14} />
            Add Domain
          </Button>
        </div>
      </div>

      {/* Search */}
      <Card>
        <div className="p-4 space-y-3">
          <div className="relative">
            <Search size={16} className="absolute left-3 top-1/2 -translate-y-1/2 text-panel-muted" />
            <input
              type="text"
              placeholder="Search domains or users..."
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="w-full pl-10 pr-4 py-2 bg-panel-bg border border-panel-border rounded-lg text-panel-text placeholder-panel-muted/50 focus:outline-none focus:ring-2 focus:ring-blue-500/40 focus:border-blue-500 transition-colors text-sm"
            />
          </div>
          {/* Filters row — Source (3.1.88) + Environment (3.1.102).
              Pills so the operator sees every option + count at a glance,
              no dropdown-click required. Each group is labelled so the two
              "All" pills don't read as one control. Wraps on mobile. */}
          <div className="flex flex-col lg:flex-row lg:items-center gap-x-6 gap-y-2">
            <div className="flex items-center gap-1.5 flex-wrap">
              <span className="text-[10px] uppercase tracking-wide text-panel-muted/70 mr-0.5">Source</span>
              {[
                { key: "",            label: "All",       cnt: domains.length },
                { key: "manual",      label: "Manual",    cnt: sourceCounts.manual || 0 },
                { key: "bulk_upload", label: "Bulk",      cnt: sourceCounts.bulk_upload || 0 },
                { key: "api",         label: "API",       cnt: sourceCounts.api || 0 },
                { key: "transfer",    label: "Transfer",  cnt: sourceCounts.transfer || 0 },
              ].map((opt) => {
                const active = sourceFilter === opt.key;
                const m = opt.key ? sourceMeta(opt.key) : null;
                return (
                  <button
                    key={opt.key || "all"}
                    type="button"
                    onClick={() => setSourceFilter(opt.key)}
                    className={
                      "px-2.5 py-1.5 text-xs rounded-lg border transition-colors inline-flex items-center gap-1.5 " +
                      (active
                        ? (m ? m.cls : "bg-blue-500/10 text-blue-300 border-blue-500/30")
                        : "bg-panel-bg border-panel-border text-panel-muted hover:text-panel-text")
                    }
                    title={m ? m.title : "Show all sources"}
                  >
                    {opt.label}
                    <span className={"text-[10px] tabular-nums " + (active ? "opacity-80" : "text-panel-muted/70")}>
                      {opt.cnt}
                    </span>
                  </button>
                );
              })}
            </div>
            <div className="flex items-center gap-1.5 flex-wrap">
              <span className="text-[10px] uppercase tracking-wide text-panel-muted/70 mr-0.5">Env</span>
              {[
                { key: "",      label: "All",   cnt: domains.length },
                { key: "prod",  label: "Prod",  cnt: envCounts.prod || 0 },
                { key: "dev",   label: "Dev",   cnt: envCounts.dev || 0 },
                { key: "test",  label: "Test",  cnt: envCounts.test || 0 },
                { key: "local", label: "Local", cnt: envCounts.local || 0 },
              ].map((opt) => {
                const active = environmentFilter === opt.key;
                const m = opt.key ? envMeta(opt.key) : null;
                return (
                  <button
                    key={opt.key || "all"}
                    type="button"
                    onClick={() => setEnvironmentFilter(opt.key)}
                    className={
                      "px-2.5 py-1.5 text-xs rounded-lg border transition-colors inline-flex items-center gap-1.5 " +
                      (active
                        ? (m ? m.cls : "bg-blue-500/10 text-blue-300 border-blue-500/30")
                        : "bg-panel-bg border-panel-border text-panel-muted hover:text-panel-text")
                    }
                    title={m ? m.title : "Show all environments"}
                  >
                    {opt.label}
                    <span className={"text-[10px] tabular-nums " + (active ? "opacity-80" : "text-panel-muted/70")}>
                      {opt.cnt}
                    </span>
                  </button>
                );
              })}
            </div>
          </div>
        </div>
      </Card>

      {/* Table */}
      <Card>
        {loading ? (
          <div className="p-8">
            <div className="space-y-3">
              {[1, 2, 3, 4, 5].map((i) => (
                <div key={i} className="h-12 bg-panel-border/20 rounded animate-pulse" />
              ))}
            </div>
          </div>
        ) : filtered.length > 0 ? (
          <Table columns={columns} data={paged}
            onRowContextMenu={(d) => setInfoTarget(d)}
            page={pg.page} limit={pg.limit} total={pg.total}
            onPageChange={pg.setPage} onLimitChange={pg.setLimit} />
        ) : (
          <div className="text-center py-16 px-4">
            <Globe size={48} className="text-panel-muted/20 mx-auto mb-4" />
            <h3 className="text-lg font-medium text-panel-text mb-1">No domains found</h3>
            <p className="text-panel-muted text-sm mb-6 max-w-md mx-auto">
              {search
                ? "No domains match your search query."
                : "Get started by adding your first domain to the server."}
            </p>
            {!search && (
              <Button
                onClick={() => setShowAddModal(true)}
                className="inline-flex items-center gap-2 px-4 py-2 bg-blue-600 hover:bg-blue-700 text-white rounded-lg text-sm font-medium transition-colors"
              >
                <Plus size={14} />
                Add Domain
              </Button>
            )}
          </div>
        )}
      </Card>

      {/* Bulk Delete Modal — WHM-only, OTP-gated */}
      <BulkDeleteDomainsModal
        isOpen={showBulkDeleteModal}
        onClose={() => setShowBulkDeleteModal(false)}
        selectedIds={Array.from(selectedIds)}
        selectedNames={domains.filter((d) => selectedIds.has(d.id)).map((d) => d.domain)}
        onConfirmed={fetchDomains}
        requestOtp={async (ids) => {
          const { data } = await api.post<{ data: BulkDeleteRequestResult }>(
            "/domains/bulk-delete/request-otp",
            { ids },
          );
          return data.data;
        }}
        confirm={async (token, code) => {
          const { data } = await api.post<{ data: BulkDeleteConfirmResult }>(
            "/domains/bulk-delete/confirm",
            { token, code },
          );
          return data.data;
        }}
      />

      {/* Bulk Upload Modal */}
      <BulkUploadDomainsModal
        isOpen={showBulkModal}
        onClose={() => setShowBulkModal(false)}
        scopeLabel="any vendor / linux user named in the row"
        onUploaded={fetchDomains}
        startJob={async (file, opts) => {
          const fd = new FormData();
          fd.append("file", file);
          fd.append("issue_ssl", opts.issue_ssl ? "true" : "false");
          fd.append("force_ssl", opts.force_ssl ? "true" : "false");
          fd.append("dns_provider", opts.dns_provider);
          fd.append("cf_proxy", opts.cf_proxy);
          fd.append("subdomain_mail", opts.subdomain_mail ? "true" : "false");
          // Header omitted — axios + browser auto-set Content-Type
          // with the multipart boundary. See v3.1.41 fix. This POST now only
          // PARSES the file + starts a background job, so it returns fast.
          const { data } = await api.post<{ data: { job_id: string; total: number } }>(
            "/domains/bulk-upload",
            fd,
          );
          return data.data;
        }}
        pollJob={async (jobId) => {
          const { data } = await api.get<{ data: BulkUploadJob }>(
            `/domains/bulk-upload/jobs/${jobId}`,
          );
          return data.data;
        }}
        cancelJob={async (jobId) => {
          await api.post(`/domains/bulk-upload/jobs/${jobId}/cancel`);
        }}
        downloadTemplate={async (format) => {
          const res = await api.get("/domains/bulk-upload/template", {
            params: { format },
            responseType: "blob",
          });
          const blob = res.data as Blob;
          const url = URL.createObjectURL(blob);
          const a = document.createElement("a");
          a.href = url;
          // Pull suggested filename from Content-Disposition; fall back
          // to a sane default if the server didn't send one.
          const cd = (res.headers as Record<string, string>)["content-disposition"] || "";
          const m = /filename=\"?([^\";]+)\"?/.exec(cd);
          a.download = m?.[1] || `domains-bulk-upload-template.${format}`;
          document.body.appendChild(a);
          a.click();
          a.remove();
          URL.revokeObjectURL(url);
        }}
      />

      {/* Add Domain Modal */}
      <Modal
        isOpen={showAddModal}
        title="Add New Domain"
        onClose={() => { setShowAddModal(false); setPreflight(null); }}
        size="lg"
      >
        <div className="space-y-5">
          {/* Domain + User + PHP row */}
          <div>
            <label className="block text-sm font-medium text-panel-text mb-1 flex items-center gap-2">
              Domain Name *
              {whoisLoading && (
                <span className="inline-flex items-center gap-1 text-[11px] text-panel-muted font-normal">
                  <RefreshCw size={10} className="animate-spin" /> looking up WHOIS…
                </span>
              )}
            </label>
            <input
              type="text"
              value={form.domain}
              onChange={(e) => setForm((p) => ({ ...p, domain: e.target.value }))}
              onBlur={() => runPreflightForCreate(form.domain)}
              placeholder="example.com"
              className={inputClass}
            />
            <p className="text-xs text-panel-muted mt-1">
              Tab out of this field to run preflight checks (WHOIS, DNS, IP match, firewall). Registration details below are auto-filled from the WHOIS portion of the result.
            </p>
          </div>
          <div className="grid grid-cols-2 gap-4">
            <div>
              <label className="block text-sm font-medium text-panel-text mb-1">Account (User) *</label>
              {isAdmin ? (
                <SearchableSelect
                  required
                  value={form.user}
                  onChange={(v) => setForm((p) => ({ ...p, user: v }))}
                  options={usersList
                    .filter((u) => u.role === "vendor" && u.username)
                    .map((u) => ({
                      value: u.username,
                      label: u.username,
                      hint: u.name,
                    }))}
                  placeholder="Select a vendor…"
                  emptyMessage="No vendors match the filter"
                />
              ) : (
                <input
                  type="text"
                  value={authUser?.username || ""}
                  disabled
                  className={inputClass + " opacity-70 cursor-not-allowed"}
                />
              )}
              <p className="text-xs text-panel-muted mt-1">
                {isAdmin
                  ? "Any vendor can be picked, also for a subdomain of another vendor's domain"
                  : "Domain will be created under your account"}
              </p>
            </div>
            <div>
              <label className="block text-sm font-medium text-panel-text mb-1">PHP Version</label>
              <select
                value={form.php_version}
                onChange={(e) => setForm((p) => ({ ...p, php_version: e.target.value }))}
                className={inputClass}
              >
                {PHP_VERSIONS.map((v) => (
                  <option key={v} value={v}>PHP {v}</option>
                ))}
              </select>
            </div>
            <div>
              <label className="block text-sm font-medium text-panel-text mb-1">Environment</label>
              <select
                value={form.environment}
                onChange={(e) => setForm((p) => ({ ...p, environment: e.target.value }))}
                className={inputClass}
              >
                {ENVIRONMENTS.map((env) => (
                  <option key={env} value={env}>{envMeta(env).label}</option>
                ))}
              </select>
              <p className="text-xs text-panel-muted mt-1">Deployment tier — defaults to Production.</p>
            </div>
            <div>
              <label className="block text-sm font-medium text-panel-text mb-1">DNS Provider</label>
              <select
                value={form.dns_provider}
                onChange={(e) => setForm((p) => ({ ...p, dns_provider: e.target.value }))}
                className={inputClass}
              >
                <option value="powerdns">Betazen DNS (PowerDNS)</option>
                <option value="cloudflare">Cloudflare DNS</option>
              </select>
              <p className="text-xs text-panel-muted mt-1">
                {form.dns_provider === "cloudflare"
                  ? "Auto-connects to Cloudflare + returns the nameservers (falls back to Betazen DNS if Cloudflare isn't configured)."
                  : "Zone stays on the panel's own PowerDNS (default)."}
              </p>
            </div>
            {form.dns_provider === "cloudflare" && (
              <div>
                <label className="block text-sm font-medium text-panel-text mb-1">Cloudflare Proxy</label>
                <select
                  value={form.cf_proxy}
                  onChange={(e) => setForm((p) => ({ ...p, cf_proxy: e.target.value }))}
                  className={inputClass}
                >
                  <option value="on">Proxied (orange cloud)</option>
                  <option value="off">DNS-only (grey cloud)</option>
                </select>
                <p className="text-xs text-panel-muted mt-1">
                  {form.cf_proxy === "on"
                    ? "Web A records go through Cloudflare's proxy (CDN/DDoS, hides origin). Mail stays DNS-only."
                    : "A records resolve straight to the origin IP — no Cloudflare proxy."}
                </p>
              </div>
            )}
          </div>

          <label className="flex items-start gap-2 px-3 py-2.5 bg-panel-bg/30 border border-panel-border rounded-lg cursor-pointer hover:bg-panel-bg/60">
            <input
              type="checkbox"
              checked={form.subdomain_mail}
              onChange={(e) => setForm((p) => ({ ...p, subdomain_mail: e.target.checked }))}
              className="mt-0.5"
            />
            <div className="text-xs">
              <div className="font-medium text-panel-text">Set up mail for this subdomain</div>
              <div className="text-panel-muted mt-0.5">Only applies to subdomains — a primary domain always gets mail. Off by default; you can also enable it later from the domain's actions.</div>
            </div>
          </label>

          {/* Preflight checks — populated by /domains/preflight on
              the domain field's onBlur. Surfaces WHOIS / DNS / IP /
              firewall results so the operator catches "this domain
              isn't pointed at us yet" BEFORE clicking Create. */}
          {(preflightLoading || preflight) && (
            <Card className="border-panel-border">
              <div className="p-4">
                <div className="flex items-center justify-between mb-3">
                  <h4 className="text-sm font-medium text-panel-text flex items-center gap-2">
                    <Activity size={14} className="text-blue-400" />
                    Preflight checks
                    {preflightLoading && (
                      <span className="inline-flex items-center gap-1 text-[11px] text-panel-muted font-normal">
                        <RefreshCw size={10} className="animate-spin" /> Running preflight…
                      </span>
                    )}
                  </h4>
                  {!preflightLoading && (
                    <button
                      type="button"
                      onClick={() => runPreflightForCreate(form.domain)}
                      disabled={!form.domain}
                      className="inline-flex items-center gap-1 px-2.5 py-1 text-xs bg-panel-surface border border-panel-border hover:border-blue-500/30 hover:text-blue-300 text-panel-muted rounded-lg disabled:opacity-50"
                    >
                      <RefreshCw size={11} /> Re-check
                    </button>
                  )}
                </div>
                {preflightLoading && !preflight && (
                  <div className="text-xs text-panel-muted py-2">
                    Resolving DNS, querying WHOIS, probing firewall ports…
                  </div>
                )}
                {preflight && (
                  <div className="space-y-1.5">
                    {preflight.checks.map((c, i) => (
                      <div key={`${c.name}-${i}`} className="flex items-start gap-2 text-xs">
                        {c.ok ? (
                          <CheckCircle2 size={14} className="text-emerald-400 shrink-0 mt-0.5" />
                        ) : (
                          <XCircle size={14} className="text-red-400 shrink-0 mt-0.5" />
                        )}
                        <div className="flex-1 min-w-0">
                          <span className="text-panel-text font-medium">
                            {PREFLIGHT_CHECK_LABELS[c.name] || c.name}
                          </span>
                          {c.detail && (
                            <span className="text-panel-muted"> — {c.detail}</span>
                          )}
                        </div>
                      </div>
                    ))}
                    {preflight.ip_matches_server === false && (
                      <div className="mt-3 flex items-start gap-2 px-3 py-2 rounded-lg border border-amber-500/30 bg-amber-500/10 text-amber-300 text-xs">
                        <AlertTriangle size={14} className="shrink-0 mt-0.5" />
                        <span>
                          Domain does not point to this server (resolves to{" "}
                          <span className="font-mono">
                            {(preflight.resolved_ips || []).join(", ") || "—"}
                          </span>
                          , server is{" "}
                          <span className="font-mono">{preflight.server_ip || "—"}</span>) — DNS update required.
                        </span>
                      </div>
                    )}
                  </div>
                )}
              </div>
            </Card>
          )}

          {/* Registration details — the primary optional section now,
              sitting above the collapsed Resource Limits. Everything
              here is operator-entered; the background whois refresher
              will fill them in automatically when it's wired up. */}
          <div className="border-t border-panel-border pt-4">
            <h4 className="text-sm font-medium text-panel-text mb-3 flex items-center gap-2">
              <FileText size={14} />
              Registration details
              <span className="text-xs font-normal text-panel-muted ml-1">(optional)</span>
            </h4>
            <div className="grid grid-cols-2 gap-4">
              <div>
                <label className="block text-xs text-panel-muted mb-1">Registrar</label>
                <input
                  type="text"
                  placeholder="GoDaddy, Namecheap, Cloudflare…"
                  value={form.registrar}
                  onChange={(e) => setForm((p) => ({ ...p, registrar: e.target.value }))}
                  className={inputClass}
                />
              </div>
              <div className="flex items-end gap-2">
                <label className="inline-flex items-center gap-2 text-xs text-panel-muted cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={form.auto_renew}
                    onChange={(e) => setForm((p) => ({ ...p, auto_renew: e.target.checked }))}
                  />
                  Auto-renew is ON at the registrar
                </label>
              </div>
              <div>
                <label className="block text-xs text-panel-muted mb-1">Purchased on</label>
                <input
                  type="date"
                  value={form.registered_on}
                  onChange={(e) => setForm((p) => ({ ...p, registered_on: e.target.value }))}
                  className={inputClass}
                />
              </div>
              <div>
                <label className="block text-xs text-panel-muted mb-1">Expires on</label>
                <input
                  type="date"
                  value={form.expires_on}
                  onChange={(e) => setForm((p) => ({ ...p, expires_on: e.target.value }))}
                  className={inputClass}
                />
              </div>
            </div>
            <p className="text-xs text-panel-muted/70 mt-2">
              Expiry fed into the Dashboard "Domains expiring soon" widget — leave blank to exclude from the alert list. You can edit any of these later from the row's <span className="text-panel-text">Edit registration</span> action.
            </p>
          </div>

          {/* Resource Limits — collapsed by default. The hosting
              package usually defines the right numbers and most
              operators don't need to override per-domain. Click the
              header to reveal. */}
          <div className="border-t border-panel-border pt-4">
            <button
              type="button"
              onClick={() => setShowAdvanced(!showAdvanced)}
              className="flex items-center gap-2 text-sm font-medium text-panel-muted hover:text-panel-text"
            >
              {showAdvanced ? <ChevronUp size={14} /> : <ChevronDown size={14} />}
              <Users size={14} />
              Resource limits (override package defaults)
            </button>
            {showAdvanced && (
              <div className="grid grid-cols-3 gap-4 mt-3">
                <div>
                  <label className="block text-xs text-panel-muted mb-1">Disk Quota (MB)</label>
                  <input
                    type="number"
                    value={form.disk_quota_mb}
                    onChange={(e) => setForm((p) => ({ ...p, disk_quota_mb: parseInt(e.target.value) || 0 }))}
                    className={inputClass}
                  />
                </div>
                <div>
                  <label className="block text-xs text-panel-muted mb-1">Bandwidth (GB)</label>
                  <input
                    type="number"
                    value={form.bandwidth_limit_gb}
                    onChange={(e) => setForm((p) => ({ ...p, bandwidth_limit_gb: parseInt(e.target.value) || 0 }))}
                    className={inputClass}
                  />
                </div>
                <div>
                  <label className="block text-xs text-panel-muted mb-1">Max Databases</label>
                  <input
                    type="number"
                    value={form.max_databases}
                    onChange={(e) => setForm((p) => ({ ...p, max_databases: parseInt(e.target.value) || 0 }))}
                    className={inputClass}
                  />
                </div>
                <div>
                  <label className="block text-xs text-panel-muted mb-1">Max Email Accounts</label>
                  <input
                    type="number"
                    value={form.max_email_accounts}
                    onChange={(e) => setForm((p) => ({ ...p, max_email_accounts: parseInt(e.target.value) || 0 }))}
                    className={inputClass}
                  />
                </div>
                <div>
                  <label className="block text-xs text-panel-muted mb-1">Max Subdomains</label>
                  <input
                    type="number"
                    value={form.max_subdomains}
                    onChange={(e) => setForm((p) => ({ ...p, max_subdomains: parseInt(e.target.value) || 0 }))}
                    className={inputClass}
                  />
                </div>
                <div>
                  <label className="block text-xs text-panel-muted mb-1">Max Apps</label>
                  <input
                    type="number"
                    value={form.max_apps}
                    onChange={(e) => setForm((p) => ({ ...p, max_apps: parseInt(e.target.value) || 0 }))}
                    className={inputClass}
                  />
                </div>
              </div>
            )}
          </div>

          {/* Actions */}
          <div className="flex justify-end gap-2 pt-2 border-t border-panel-border">
            <Button
              onClick={() => { setShowAddModal(false); setPreflight(null); }}
              className="px-4 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-muted hover:text-panel-text text-sm transition-colors"
            >
              Cancel
            </Button>
            <Button
              onClick={handleCreate}
              disabled={creating || !form.domain || !form.user}
              className="flex items-center gap-2 px-4 py-2 bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white rounded-lg text-sm font-medium transition-colors"
            >
              {creating ? (
                <RefreshCw size={14} className="animate-spin" />
              ) : (
                <Plus size={14} />
              )}
              {creating ? "Creating..." : "Create Domain"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* PHP Switch Modal */}
      <Modal isOpen={showPhpModal} title="Switch PHP Version" onClose={() => setShowPhpModal(false)} size="sm">
        <div className="space-y-4">
          <p className="text-sm text-panel-muted">
            Change PHP version for <span className="text-panel-text font-medium">{phpTarget?.domain}</span>
          </p>
          <div>
            <label className="block text-sm font-medium text-panel-text mb-1">New PHP Version</label>
            <select
              value={newPhpVersion}
              onChange={(e) => setNewPhpVersion(e.target.value)}
              className={inputClass}
            >
              {PHP_VERSIONS.map((v) => (
                <option key={v} value={v}>
                  PHP {v} {v === phpTarget?.php_version ? "(current)" : ""}
                </option>
              ))}
            </select>
          </div>
          <div className="flex justify-end gap-2 pt-2">
            <Button
              onClick={() => setShowPhpModal(false)}
              className="px-4 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-muted hover:text-panel-text text-sm transition-colors"
            >
              Cancel
            </Button>
            <Button
              onClick={handleSwitchPhp}
              disabled={switchingPhp || newPhpVersion === phpTarget?.php_version}
              className="flex items-center gap-2 px-4 py-2 bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white rounded-lg text-sm font-medium transition-colors"
            >
              {switchingPhp ? <RefreshCw size={14} className="animate-spin" /> : <Code size={14} />}
              {switchingPhp ? "Switching..." : "Switch PHP"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* Move to another account — platform owner only. */}
      <Modal isOpen={!!moveTarget} title={moveNotes ? "Domain moved" : "Move to another account"} onClose={() => { if (!moving) setMoveTarget(null); }} size="md">
        {moveTarget && (moveNotes ? (
          <div className="space-y-4">
            <p className="text-sm text-panel-text">
              <span className="font-medium">{moveTarget.domain}</span> is now under <span className="font-medium">{moveUser}</span>.
            </p>
            <ul className="list-disc pl-5 space-y-1 text-sm text-panel-muted">
              {moveNotes.map((n) => <li key={n}>{n}</li>)}
            </ul>
            <div className="flex justify-end">
              <Button onClick={() => setMoveTarget(null)} className="px-4 py-2 bg-blue-600 hover:bg-blue-700 text-white rounded-lg text-sm font-medium transition-colors">
                Done
              </Button>
            </div>
          </div>
        ) : (
          <div className="space-y-4">
            <p className="text-sm text-panel-muted">
              <span className="text-panel-text font-medium">{moveTarget.domain}</span> is under{" "}
              <span className="text-panel-text font-medium">{moveTarget.user}</span>. Its files, mailboxes, DNS and
              SSL go with it. {moveTarget.user} loses access, and its FTP passwords for this domain stop working.
            </p>
            <div>
              <label className="block text-sm font-medium text-panel-text mb-1">New account *</label>
              <SearchableSelect
                required
                value={moveUser}
                onChange={setMoveUser}
                options={usersList
                  .filter((u) => u.role === "vendor" && u.username && u.username !== moveTarget.user)
                  .map((u) => ({ value: u.username, label: u.username, hint: u.name }))}
                placeholder="Select a vendor…"
                emptyMessage="No vendors match the filter"
              />
            </div>
            <div className="flex justify-end gap-2 pt-2">
              <Button
                onClick={() => setMoveTarget(null)}
                disabled={moving}
                className="px-4 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-muted hover:text-panel-text text-sm transition-colors disabled:opacity-50"
              >
                Cancel
              </Button>
              <Button
                onClick={handleMove}
                disabled={moving || !moveUser}
                className="flex items-center gap-2 px-4 py-2 bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white rounded-lg text-sm font-medium transition-colors"
              >
                {moving ? <RefreshCw size={14} className="animate-spin" /> : <ArrowRightLeft size={14} />}
                {moving ? "Moving..." : "Move"}
              </Button>
            </div>
          </div>
        ))}
      </Modal>

      {/* 3.1.83 — Document Root Modal. Operator can override the nginx
          `root` for a domain (Laravel /public, Next.js /out, etc.).
          Empty value resets to the cPanel default. Survives transfers. */}
      <Modal isOpen={showDocRootModal} title="Change document root" onClose={() => setShowDocRootModal(false)} size="md">
        <div className="space-y-4">
          <p className="text-sm text-panel-muted">
            Override the nginx <code className="text-panel-text">root</code> directive for{" "}
            <span className="text-panel-text font-medium">{docRootTarget?.domain}</span>. Useful for
            Laravel ({" "}<code>/public</code>), Next.js exports, or any project whose entry point
            isn't directly under <code>public_html</code>.
          </p>
          <div>
            <label className="block text-sm font-medium text-panel-text mb-1">Document root (absolute path)</label>
            <input
              type="text"
              value={newDocRoot}
              onChange={(e) => setNewDocRoot(e.target.value)}
              placeholder={defaultDocRootFor(docRootTarget)}
              spellCheck={false}
              autoCapitalize="off"
              autoCorrect="off"
              className={inputClass + " font-mono text-xs"}
            />
            <p className="text-[11px] text-panel-muted mt-1">
              Leave blank to restore the default (
              <code className="text-panel-muted">{defaultDocRootFor(docRootTarget)}</code>
              ). The path must exist on disk — nginx will fail to reload otherwise.
            </p>
          </div>
          {/* Quick-fill helper: "<home>/laravel-app/public" — the most
              common Laravel layout the operator is likely typing. */}
          {docRootTarget && (
            <div className="rounded-lg border border-panel-border bg-panel-bg/40 p-2.5 space-y-1.5">
              <div className="text-[10px] uppercase tracking-wider text-panel-muted">Quick presets</div>
              <div className="flex flex-wrap gap-1.5">
                <button
                  type="button"
                  onClick={() => setNewDocRoot(`/home/${docRootTarget.user}/laravel-app/public`)}
                  className="px-2 py-1 text-[11px] border border-panel-border rounded text-panel-muted hover:text-panel-text"
                >
                  Laravel /public
                </button>
                <button
                  type="button"
                  onClick={() => setNewDocRoot(`/home/${docRootTarget.user}/domains/${docRootTarget.domain}/public_html/public`)}
                  className="px-2 py-1 text-[11px] border border-panel-border rounded text-panel-muted hover:text-panel-text"
                >
                  …/public_html/public
                </button>
                <button
                  type="button"
                  onClick={() => setNewDocRoot("")}
                  className="px-2 py-1 text-[11px] border border-panel-border rounded text-panel-muted hover:text-panel-text"
                >
                  Default (clear)
                </button>
              </div>
            </div>
          )}
          {docRootTarget?.document_root && (
            <div className="rounded-lg border border-purple-500/30 bg-purple-500/5 p-2.5 text-xs">
              <div className="text-[10px] uppercase tracking-wider text-purple-300/70 mb-0.5">Current override</div>
              <code className="text-purple-200 font-mono text-[11px] break-all">{docRootTarget.document_root}</code>
            </div>
          )}
          <div className="flex justify-end gap-2 pt-2">
            <Button
              onClick={() => setShowDocRootModal(false)}
              className="px-4 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-muted hover:text-panel-text text-sm transition-colors"
            >
              Cancel
            </Button>
            <Button
              onClick={handleSaveDocRoot}
              disabled={savingDocRoot || newDocRoot.trim() === (docRootTarget?.document_root || "")}
              className="flex items-center gap-2 px-4 py-2 bg-blue-600 hover:bg-blue-700 disabled:opacity-50 text-white rounded-lg text-sm font-medium transition-colors"
            >
              {savingDocRoot ? <RefreshCw size={14} className="animate-spin" /> : <Save size={14} />}
              {savingDocRoot ? "Saving..." : "Save"}
            </Button>
          </div>
        </div>
      </Modal>

      {/* Coming Soon Modal */}
      <Modal isOpen={showComingSoon} title="Coming Soon Page" onClose={() => setShowComingSoon(false)} size="lg">
        {comingSoonTarget && (
          <div className="space-y-4">
            <div className="flex items-center justify-between p-4 bg-panel-bg rounded-lg border border-panel-border">
              <div>
                <p className="text-sm font-medium text-panel-text">{comingSoonTarget.domain}</p>
                <p className="text-xs text-panel-muted mt-0.5">
                  {comingSoonTarget.coming_soon
                    ? "Coming Soon page is currently active"
                    : "Coming Soon page is disabled"}
                </p>
              </div>
              <button
                onClick={() => handleToggleComingSoon(comingSoonTarget)}
                className={`relative inline-flex h-6 w-11 items-center rounded-full transition-colors ${
                  comingSoonTarget.coming_soon ? "bg-amber-500" : "bg-panel-border"
                }`}
              >
                <span
                  className={`inline-block h-4 w-4 transform rounded-full bg-white transition-transform ${
                    comingSoonTarget.coming_soon ? "translate-x-6" : "translate-x-1"
                  }`}
                />
              </button>
            </div>

            {/* Preview */}
            <div>
              <div className="flex items-center justify-between mb-2">
                <p className="text-xs font-medium text-panel-muted uppercase tracking-wider">Preview</p>
                <a
                  href={`https://${comingSoonTarget.domain}`}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="flex items-center gap-1 text-xs text-blue-400 hover:text-blue-300"
                >
                  <Eye size={12} /> View Live
                </a>
              </div>
              <div className="rounded-xl border border-panel-border overflow-hidden bg-gradient-to-br from-slate-900 via-blue-950 to-indigo-950 relative">
                {/* Decorative elements */}
                <div className="absolute inset-0 overflow-hidden">
                  <div className="absolute -top-24 -right-24 w-96 h-96 bg-blue-500/5 rounded-full blur-3xl" />
                  <div className="absolute -bottom-24 -left-24 w-96 h-96 bg-indigo-500/5 rounded-full blur-3xl" />
                  <div className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 w-[600px] h-[600px] bg-blue-500/3 rounded-full blur-3xl" />
                </div>

                <div className="relative px-8 py-16 text-center">
                  {/* Logo/Icon */}
                  <div className="mx-auto w-16 h-16 rounded-2xl bg-gradient-to-br from-blue-500 to-indigo-600 flex items-center justify-center mb-6 shadow-lg shadow-blue-500/20">
                    <Rocket size={28} className="text-white" />
                  </div>

                  {/* Heading */}
                  <h2 className="text-2xl font-bold text-white mb-2">
                    Something Amazing is Coming
                  </h2>
                  <p className="text-blue-200/60 text-sm max-w-md mx-auto mb-8">
                    We're working hard to bring you an incredible experience. Stay tuned for the launch of{" "}
                    <span className="text-blue-300 font-medium">{comingSoonTarget.domain}</span>
                  </p>

                  {/* Progress bar */}
                  <div className="max-w-xs mx-auto mb-8">
                    <div className="flex justify-between text-xs text-blue-200/40 mb-1.5">
                      <span>Progress</span>
                      <span>Coming Soon</span>
                    </div>
                    <div className="w-full h-2 bg-white/5 rounded-full overflow-hidden">
                      <div
                        className="h-full rounded-full bg-gradient-to-r from-blue-500 to-indigo-500"
                        style={{ width: "72%" }}
                      />
                    </div>
                  </div>

                  {/* Email signup mock */}
                  <div className="max-w-sm mx-auto flex gap-2">
                    <div className="flex-1 px-4 py-2.5 bg-white/5 border border-white/10 rounded-lg text-white/30 text-sm text-left">
                      Enter your email for updates
                    </div>
                    <div className="px-5 py-2.5 bg-gradient-to-r from-blue-500 to-indigo-600 text-white text-sm font-medium rounded-lg">
                      Notify Me
                    </div>
                  </div>

                  {/* Social links mock */}
                  <div className="flex items-center justify-center gap-4 mt-8">
                    {["Twitter", "GitHub", "LinkedIn"].map((s) => (
                      <span key={s} className="text-xs text-blue-200/30 hover:text-blue-200/50 transition-colors cursor-default">
                        {s}
                      </span>
                    ))}
                  </div>
                </div>

                {/* Footer */}
                <div className="border-t border-white/5 px-8 py-3 text-center">
                  <p className="text-[10px] text-blue-200/20">
                    Powered by Betazen Server Panel &bull; betazeninfotech.com
                  </p>
                </div>
              </div>
            </div>

            {/* Actions */}
            <div className="flex items-center justify-between pt-2">
              <button
                onClick={() => openFileManager(comingSoonTarget)}
                className="flex items-center gap-2 text-sm text-blue-400 hover:text-blue-300 transition-colors"
              >
                <FolderOpen size={14} />
                Manage Root Directory
              </button>
              <div className="flex gap-2">
                <Button
                  onClick={() => setShowComingSoon(false)}
                  className="px-4 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-muted hover:text-panel-text text-sm transition-colors"
                >
                  Close
                </Button>
                <Button
                  onClick={() => handleToggleComingSoon(comingSoonTarget)}
                  className={`flex items-center gap-2 px-4 py-2 rounded-lg text-sm font-medium transition-colors ${
                    comingSoonTarget.coming_soon
                      ? "bg-red-600/10 text-red-400 hover:bg-red-600/20 border border-red-600/20"
                      : "bg-amber-600 hover:bg-amber-700 text-white"
                  }`}
                >
                  <Clock size={14} />
                  {comingSoonTarget.coming_soon ? "Disable Coming Soon" : "Enable Coming Soon"}
                </Button>
              </div>
            </div>
          </div>
        )}
      </Modal>

      {/* Edit registration — registrar / dates / nameservers / auto-renew.
          Separate modal from the create form so ops can update
          registration info post-hoc without touching PHP / quotas. */}
      <Modal
        isOpen={!!regTarget}
        onClose={() => { if (!regSaving) setRegTarget(null); }}
        title={regTarget ? `Edit registration — ${regTarget.domain}` : "Edit registration"}
        size="lg"
      >
        {regTarget && (
          <div className="space-y-4">
            <div className="flex items-center justify-between gap-3 text-xs text-panel-muted bg-blue-500/5 border border-blue-500/20 rounded-lg px-3 py-2">
              <span>
                Pulls registrar + dates + nameservers from the server's <code className="font-mono text-panel-text">whois</code> binary. Review the fields after a lookup before saving — every TLD formats its whois output differently.
              </span>
              <button
                type="button"
                onClick={refreshWhois}
                disabled={whoisLoading}
                className="shrink-0 px-3 py-1.5 text-xs bg-blue-600 hover:bg-blue-700 text-white rounded-lg font-medium disabled:opacity-50 inline-flex items-center gap-1.5"
              >
                <RefreshCw size={12} className={whoisLoading ? "animate-spin" : ""} />
                {whoisLoading ? "Looking up…" : "Refresh from whois"}
              </button>
            </div>

            <div className="grid grid-cols-2 gap-4">
              <div>
                <label className="block text-xs text-panel-muted mb-1">Registrar</label>
                <input
                  type="text"
                  value={regForm.registrar}
                  onChange={(e) => setRegForm((p) => ({ ...p, registrar: e.target.value }))}
                  className="w-full px-3 py-2 bg-panel-bg border border-panel-border rounded-lg text-panel-text text-sm focus:outline-none focus:border-blue-500"
                />
              </div>
              <div className="flex items-end">
                <label className="inline-flex items-center gap-2 text-xs text-panel-muted cursor-pointer select-none">
                  <input
                    type="checkbox"
                    checked={regForm.auto_renew}
                    onChange={(e) => setRegForm((p) => ({ ...p, auto_renew: e.target.checked }))}
                  />
                  Auto-renew is ON at the registrar
                </label>
              </div>
              <div>
                <label className="block text-xs text-panel-muted mb-1">Purchased on</label>
                <input
                  type="date"
                  value={regForm.registered_on}
                  onChange={(e) => setRegForm((p) => ({ ...p, registered_on: e.target.value }))}
                  className="w-full px-3 py-2 bg-panel-bg border border-panel-border rounded-lg text-panel-text text-sm focus:outline-none focus:border-blue-500"
                />
              </div>
              <div>
                <label className="block text-xs text-panel-muted mb-1">Expires on</label>
                <input
                  type="date"
                  value={regForm.expires_on}
                  onChange={(e) => setRegForm((p) => ({ ...p, expires_on: e.target.value }))}
                  className="w-full px-3 py-2 bg-panel-bg border border-panel-border rounded-lg text-panel-text text-sm focus:outline-none focus:border-blue-500"
                />
              </div>
            </div>

            <div>
              <label className="block text-xs text-panel-muted mb-1">Nameservers (comma-separated)</label>
              <input
                type="text"
                value={regForm.nameservers}
                onChange={(e) => setRegForm((p) => ({ ...p, nameservers: e.target.value }))}
                placeholder="ns1.registrar.com, ns2.registrar.com"
                className="w-full px-3 py-2 bg-panel-bg border border-panel-border rounded-lg text-panel-text font-mono text-sm focus:outline-none focus:border-blue-500"
              />
            </div>

            <div className="flex justify-end gap-3 pt-2 border-t border-panel-border">
              <button
                type="button"
                onClick={() => setRegTarget(null)}
                disabled={regSaving}
                className="px-4 py-2 text-sm text-panel-muted hover:text-panel-text border border-panel-border rounded-lg disabled:opacity-50"
              >
                Cancel
              </button>
              <button
                type="button"
                onClick={saveRegistration}
                disabled={regSaving}
                className="px-4 py-2 text-sm bg-cyan-600 hover:bg-cyan-700 text-white rounded-lg font-medium disabled:opacity-50"
              >
                {regSaving ? "Saving…" : "Save registration"}
              </button>
            </div>
          </div>
        )}
      </Modal>

      {/* ─── Bulk WHOIS Refresh Result Modal ───────────────────────── */}
      <Modal
        isOpen={whoisBulkResult !== null}
        onClose={() => setWhoisBulkResult(null)}
        title="WHOIS Refresh Result"
        size="lg"
      >
        {whoisBulkResult && (
          <div className="space-y-3">
            <div className="rounded-lg border border-emerald-500/30 bg-emerald-500/10 px-3 py-2 text-sm text-emerald-300">
              <strong>{whoisBulkResult.successes ?? 0}</strong> refreshed
              {(whoisBulkResult.failures ?? 0) > 0 && (
                <> · <strong className="text-red-300">{whoisBulkResult.failures}</strong> failed</>
              )}
              {whoisBulkResult.started_at && whoisBulkResult.ended_at && (
                <> · took{" "}
                  <strong>
                    {Math.round(
                      (new Date(whoisBulkResult.ended_at).getTime() -
                        new Date(whoisBulkResult.started_at).getTime()) /
                        1000
                    )}
                    s
                  </strong>
                </>
              )}
            </div>
            <div className="rounded-lg border border-panel-border max-h-96 overflow-y-auto">
              <table className="w-full text-xs">
                <thead className="bg-panel-bg/60 sticky top-0">
                  <tr className="text-left text-panel-muted">
                    <th className="px-3 py-2 font-medium">Domain</th>
                    <th className="px-3 py-2 font-medium">Registrar</th>
                    <th className="px-3 py-2 font-medium">Expires</th>
                    <th className="px-3 py-2 font-medium">NS</th>
                    <th className="px-3 py-2 font-medium">Status</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-panel-border/40">
                  {(whoisBulkResult.items || []).map((it: any) => (
                    <tr key={it.id}>
                      <td className="px-3 py-1.5 font-mono text-panel-text">{it.domain}</td>
                      <td className="px-3 py-1.5 text-panel-muted truncate max-w-[14rem]" title={it.registrar}>
                        {it.registrar || "—"}
                      </td>
                      <td className="px-3 py-1.5 text-panel-muted">{it.expires_on || "—"}</td>
                      <td className="px-3 py-1.5 text-panel-muted">{(it.nameservers || []).length || "—"}</td>
                      <td className="px-3 py-1.5">
                        {it.success ? (
                          <span className="text-emerald-400">ok</span>
                        ) : (
                          <span className="text-red-400" title={it.error}>
                            {it.error || "failed"}
                          </span>
                        )}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <div className="flex justify-end pt-2">
              <Button
                onClick={() => setWhoisBulkResult(null)}
                className="px-4 py-2 bg-blue-600 hover:bg-blue-700 text-white rounded-lg text-sm"
              >
                Done
              </Button>
            </div>
          </div>
        )}
      </Modal>

      {/* ─── Right-click: All Info + All Actions Modal ──────────────── */}
      <Modal
        isOpen={infoTarget !== null}
        onClose={() => setInfoTarget(null)}
        title={infoTarget ? infoTarget.domain : "Domain"}
        size="lg"
      >
        {infoTarget && (() => {
          const d = infoTarget;
          const days = daysUntil(d.expires_on);
          const sm = sourceMeta(d.source);
          const em = envMeta(d.environment);
          const owner = usersList.find((u) => u.username === d.user);
          // run an action, then close this modal (handlers that open
          // another modal — PHP / doc-root / registration — layer on top
          // cleanly because this one closes first).
          const act = (fn: () => void) => { setInfoTarget(null); fn(); };
          const btn = "inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-panel-border text-sm text-panel-muted hover:text-panel-text hover:border-blue-500/40 transition-colors";
          const rows: Array<[string, ReactNode]> = [
            ["Owner", <span>{d.user}{owner ? <span className="text-panel-muted/60"> ({owner.name})</span> : null}</span>],
            ["Status", <StatusBadge status={d.status} />],
            ["Source", <span className={`px-2 py-0.5 rounded text-[10px] font-medium border ${sm.cls}`} title={sm.title}>{sm.label}</span>],
            ["Environment", <span className={`px-2 py-0.5 rounded text-[10px] font-medium border ${em.cls}`} title={em.title}>{em.label}</span>],
            ["SSL", <span>{d.ssl_active ? <span className="text-green-400">Active</span> : <span className="text-panel-muted">None</span>}{d.ssl_active && <span className="text-panel-muted"> · Force HTTPS: {d.force_ssl ? "ON" : "OFF"}</span>}</span>],
            ["Mail", d.mail
              ? <span className="text-emerald-400 inline-flex items-center gap-1 justify-end"><Mail size={13} /> On</span>
              : <span className="text-panel-muted inline-flex items-center gap-1 justify-end"><Mail size={13} /> Off</span>],
            ["PHP", d.php_version],
            ["Disk quota", d.disk_quota_mb >= 1024 ? `${(d.disk_quota_mb / 1024).toFixed(0)} GB` : `${d.disk_quota_mb} MB`],
            ["Domain type", d.domain_type || "—"],
            ["Document root", d.document_root || "default (/public_html)"],
            ["Resolved IP", <span>{d.resolved_ip || "—"}{d.ip_matches_server === false && d.last_checked_at ? <span className="text-red-400"> (mismatch)</span> : d.ip_matches_server ? <span className="text-green-400"> (matches)</span> : null}</span>],
            ["Registrar", d.registrar || "—"],
            ["Registered", d.registered_on || "—"],
            ["Expires", <span>{expiryLabel(d.expires_on)}{typeof days === "number" ? <span className="text-panel-muted"> ({days}d)</span> : null}</span>],
            ["Auto-renew", d.auto_renew ? "ON" : "OFF"],
            ["Nameservers", (() => {
              // Prefer the live "current" nameservers from the Cloudflare status
              // (a real NS lookup) over the periodic WHOIS value, so this never
              // disagrees with the Cloudflare section below.
              const ns = (cfNs?.current_nameservers?.length ? cfNs.current_nameservers : d.nameservers) || [];
              return ns.length ? ns.join(", ") : "—";
            })()],
            ["Last checked", d.last_checked_at ? new Date(d.last_checked_at).toLocaleString() : "—"],
            ["Created", new Date(d.created_at).toLocaleString()],
            ["ID", <span className="font-mono text-xs text-panel-muted">{d.id}</span>],
          ];
          return (
            <div className="space-y-4">
              <dl className="grid grid-cols-1 sm:grid-cols-2 gap-x-6 gap-y-1 text-sm">
                {rows.map(([label, val]) => (
                  <div key={label} className="flex justify-between gap-3 border-b border-panel-border/40 py-1">
                    <dt className="text-panel-muted shrink-0">{label}</dt>
                    <dd className="text-panel-text text-right break-all">{val}</dd>
                  </div>
                ))}
              </dl>

              {(cfNsLoading || (cfNs && cfNs.connected)) && (
                <div className="rounded-lg border border-panel-border/60 bg-panel-bg/40 p-3">
                  <div className="flex items-center gap-2 text-xs uppercase tracking-wide text-panel-muted mb-2">
                    <Cloud size={14} className="text-blue-400" /> Cloudflare
                  </div>
                  {cfNsLoading ? (
                    <div className="text-sm text-panel-muted">Checking Cloudflare status…</div>
                  ) : cfNs && cfNs.connected ? (
                    <div className="space-y-2 text-sm">
                      <div className="flex items-center justify-between gap-3 pb-2 mb-1 border-b border-panel-border/40">
                        <div className="min-w-0">
                          <div className="text-panel-text">Use Cloudflare for this domain</div>
                          <div className="text-xs text-panel-muted">
                            {cfNs.cloudflare_enabled === false
                              ? "Using the panel's own DNS (PowerDNS) — Cloudflare sync skips this domain."
                              : "DNS is managed through Cloudflare for this domain."}
                          </div>
                        </div>
                        <button
                          type="button"
                          role="switch"
                          aria-checked={cfNs.cloudflare_enabled !== false}
                          disabled={togglingCf}
                          onClick={() => toggleCloudflareEnabled(d.domain, cfNs.cloudflare_enabled === false)}
                          title={cfNs.cloudflare_enabled === false ? "Turn ON — use Cloudflare" : "Turn OFF — use the panel's own DNS"}
                          className={`relative inline-flex h-6 w-11 shrink-0 items-center rounded-full transition-colors disabled:opacity-50 ${cfNs.cloudflare_enabled === false ? "bg-panel-border" : "bg-blue-500"}`}
                        >
                          <span className={`inline-block h-4 w-4 transform rounded-full bg-white transition-transform ${cfNs.cloudflare_enabled === false ? "translate-x-1" : "translate-x-6"}`} />
                        </button>
                      </div>
                      <div>
                        <div className="flex items-center justify-between gap-3 mb-1">
                          <span className="text-panel-muted shrink-0">Cloudflare nameservers</span>
                          {(cfNs.cf_nameservers?.length ?? 0) > 1 && (
                            <button
                              className="inline-flex items-center gap-1 text-xs text-panel-muted hover:text-blue-400"
                              onClick={() => copyText((cfNs.cf_nameservers || []).join("\n"), "All nameservers copied")}
                              title="Copy all Cloudflare nameservers"
                            >
                              <Copy size={12} /> Copy all
                            </button>
                          )}
                        </div>
                        <div className="space-y-1">
                          {(cfNs.cf_nameservers?.length ? cfNs.cf_nameservers : ["—"]).map((ns, i) => (
                            <div key={`${ns}-${i}`} className="flex items-center justify-between gap-2 rounded bg-panel-bg/60 border border-panel-border/40 px-2 py-1">
                              <span className="font-mono text-xs break-all text-panel-text">{ns}</span>
                              {ns !== "—" && (
                                <button
                                  className="shrink-0 text-panel-muted hover:text-blue-400"
                                  onClick={() => copyText(ns, "Nameserver copied")}
                                  title="Copy this nameserver"
                                >
                                  <Copy size={13} />
                                </button>
                              )}
                            </div>
                          ))}
                        </div>
                      </div>
                      <div className="flex justify-between gap-3">
                        <span className="text-panel-muted shrink-0">Current (registrar)</span>
                        <span className="text-panel-text text-right break-all font-mono text-xs">
                          {cfNs.current_nameservers?.length ? cfNs.current_nameservers.join(", ") : "—"}
                        </span>
                      </div>
                      <div className="flex items-center justify-between gap-3 pt-1">
                        <span className="text-panel-muted shrink-0">Status</span>
                        {cfNs.state === "active" ? (
                          <span className="text-green-400 inline-flex items-center gap-1">
                            <CheckCircle2 size={14} /> Active on Cloudflare
                          </span>
                        ) : cfNs.delegated ? (
                          <button
                            className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-blue-500/40 text-sm text-blue-300 hover:bg-blue-500/10 transition-colors disabled:opacity-50"
                            disabled={verifyingDomain}
                            onClick={() => verifyDomainOnCloudflare(d.domain)}
                            title="Nameservers match — ask Cloudflare to verify + activate now"
                          >
                            <ShieldCheck size={14} /> {verifyingDomain ? "Verifying…" : "Verify Domain"}
                          </button>
                        ) : cfNs.state === "nameserver_mismatch" ? (
                          <span className="text-red-400 inline-flex items-center gap-1 text-xs">
                            <AlertTriangle size={13} /> Nameserver mismatch
                          </span>
                        ) : (
                          <span className="text-amber-400 text-xs text-right">
                            Point the registrar's nameservers to the Cloudflare ones above, then Verify.
                          </span>
                        )}
                      </div>
                      {cfNs.state === "nameserver_mismatch" && cfNs.message && (
                        <div className="mt-1 rounded border border-red-500/40 bg-red-500/10 px-2 py-1.5 text-xs text-red-300 leading-relaxed">
                          {cfNs.message}
                        </div>
                      )}
                    </div>
                  ) : null}
                </div>
              )}

              {cfNs && !cfNs.connected && d.domain_type !== "subdomain" && !pdnsNs?.parent_zone && (
                <div className="rounded-lg border border-blue-500/30 bg-blue-500/5 p-3">
                  <div className="flex items-center justify-between gap-3">
                    <div className="min-w-0">
                      <div className="text-sm text-panel-text inline-flex items-center gap-2">
                        <Cloud size={14} className="text-blue-400" /> Activate Cloudflare
                      </div>
                      <div className="text-xs text-panel-muted mt-0.5">
                        This domain uses the panel&apos;s own DNS (PowerDNS). Activate Cloudflare to
                        create its Cloudflare zone and manage DNS through Cloudflare &mdash; needed for
                        Cloudflare&apos;s SSL / CDN. Your site keeps resolving through PowerDNS until you
                        point the registrar&apos;s nameservers at the Cloudflare ones shown after activating.
                      </div>
                    </div>
                    <button
                      type="button"
                      disabled={activatingCf}
                      onClick={() => activateCloudflare(d.domain)}
                      title="Create the Cloudflare zone and switch this domain's DNS to Cloudflare"
                      className="shrink-0 inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-blue-500/40 text-sm text-blue-300 hover:bg-blue-500/10 transition-colors disabled:opacity-50"
                    >
                      {activatingCf ? <RefreshCw size={14} className="animate-spin" /> : <Cloud size={14} />}
                      {activatingCf ? "Activating\u2026" : "Activate Cloudflare"}
                    </button>
                  </div>
                </div>
              )}

              {pdnsNs && pdnsNs.state !== "not_powerdns" && (
                <div className="rounded-lg border border-panel-border/60 bg-panel-bg/40 p-3">
                  <div className="flex items-center justify-between gap-2 text-xs uppercase tracking-wide text-panel-muted mb-2">
                    <span className="inline-flex items-center gap-2">
                      <Globe size={14} className="text-emerald-400" /> Betazen DNS (PowerDNS)
                    </span>
                    <button
                      className="inline-flex items-center gap-1 text-[11px] normal-case text-panel-muted hover:text-emerald-400 disabled:opacity-50"
                      disabled={recheckingPdns}
                      onClick={() => recheckPdnsDelegation(d.id)}
                      title="Re-check live nameserver delegation"
                    >
                      <RefreshCw size={12} className={recheckingPdns ? "animate-spin" : ""} /> Re-check
                    </button>
                  </div>
                  <div className="space-y-2 text-sm">
                    {pdnsNs.parent_zone && (
                      <div className="text-xs text-panel-muted">
                        Subdomain of <span className="font-mono">{pdnsNs.parent_zone}</span> — delegation follows the parent zone.
                      </div>
                    )}
                    <div>
                      <div className="flex items-center justify-between gap-3 mb-1">
                        <span className="text-panel-muted shrink-0">Set these at your registrar</span>
                        {(pdnsNs.expected_nameservers?.length ?? 0) > 1 && (
                          <button
                            className="inline-flex items-center gap-1 text-xs text-panel-muted hover:text-emerald-400"
                            onClick={() => copyText((pdnsNs.expected_nameservers || []).join("\n"), "All nameservers copied")}
                            title="Copy all nameservers"
                          >
                            <Copy size={12} /> Copy all
                          </button>
                        )}
                      </div>
                      <div className="space-y-1">
                        {(pdnsNs.expected_nameservers?.length ? pdnsNs.expected_nameservers : ["—"]).map((ns, i) => (
                          <div key={`${ns}-${i}`} className="flex items-center justify-between gap-2 rounded bg-panel-bg/60 border border-panel-border/40 px-2 py-1">
                            <span className="font-mono text-xs break-all text-panel-text">{ns}</span>
                            {ns !== "—" && (
                              <button
                                className="shrink-0 text-panel-muted hover:text-emerald-400"
                                onClick={() => copyText(ns, "Nameserver copied")}
                                title="Copy this nameserver"
                              >
                                <Copy size={13} />
                              </button>
                            )}
                          </div>
                        ))}
                      </div>
                    </div>
                    <div className="flex justify-between gap-3">
                      <span className="text-panel-muted shrink-0">Current (registrar)</span>
                      <span className="text-panel-text text-right break-all font-mono text-xs">
                        {pdnsNs.current_nameservers?.length ? pdnsNs.current_nameservers.join(", ") : "—"}
                      </span>
                    </div>
                    <div className="flex items-center justify-between gap-3 pt-1">
                      <span className="text-panel-muted shrink-0">Status</span>
                      {pdnsNs.state === "ok" ? (
                        <span className="text-emerald-400 inline-flex items-center gap-1">
                          <CheckCircle2 size={14} /> Delegated to the panel's nameservers
                        </span>
                      ) : pdnsNs.state === "nameserver_update_required" ? (
                        <span className="text-amber-400 text-xs text-right inline-flex items-center gap-1 justify-end">
                          <AlertTriangle size={14} className="shrink-0" /> Point the registrar's nameservers to the ones above.
                        </span>
                      ) : (
                        <span className="text-amber-400 text-xs text-right">{pdnsNs.message || "Could not resolve current nameservers yet."}</span>
                      )}
                    </div>
                  </div>
                </div>
              )}

              <div>
                <div className="text-xs uppercase tracking-wide text-panel-muted mb-2">Actions</div>
                <div className="flex flex-wrap gap-2">
                  <button className={btn} onClick={() => act(() => openFileManager(d))}>
                    <FolderOpen size={14} /> File Manager
                  </button>
                  <button className={btn} onClick={() => act(() => openComingSoonPreview(d))}>
                    <Clock size={14} /> Coming Soon
                  </button>
                  {d.status === "active" ? (
                    <button className={btn} onClick={() => act(() => handleSuspend(d.id, d.domain))}>
                      <PauseCircle size={14} /> Suspend
                    </button>
                  ) : (
                    <button className={btn} onClick={() => act(() => handleUnsuspend(d.id, d.domain))}>
                      <PlayCircle size={14} /> Unsuspend
                    </button>
                  )}
                  <button className={btn} onClick={() => act(() => openEditRegistration(d))}>
                    <FileText size={14} /> Edit Registration
                  </button>
                  <button className={btn} onClick={() => act(() => openDocRootEdit(d))}>
                    <FolderTree size={14} /> Document Root
                  </button>
                  {isAdmin && (
                    <button className={btn} onClick={() => act(() => openMove(d))}>
                      <ArrowRightLeft size={14} /> Move to account
                    </button>
                  )}
                  <button className={btn} onClick={() => act(() => openPhpSwitch(d))}>
                    <Code size={14} /> Switch PHP
                  </button>
                  {d.ssl_active && (
                    <button className={btn} onClick={() => act(() => handleToggleForceSSL(d))}>
                      <Lock size={14} /> {d.force_ssl ? "Disable Force HTTPS" : "Force HTTPS"}
                    </button>
                  )}
                  {d.mail ? (
                    <span className={`${btn} !text-emerald-400 !border-emerald-500/40 cursor-default hover:!text-emerald-400`} title="Mail is enabled for this domain">
                      <Mail size={14} /> Mail On
                    </span>
                  ) : (
                    <button className={`${btn} !text-amber-300 !border-amber-500/40`} onClick={() => act(() => handleEnableMail(d))} title="Mail is OFF — click to enable">
                      <Mail size={14} /> Enable Mail
                    </button>
                  )}
                  <button className={btn} onClick={() => act(() => handlePublishBimi(d))}>
                    <Image size={14} /> Publish BIMI Logo
                  </button>
                  <button className={btn} onClick={() => act(() => recheckRow(d))}>
                    <Activity size={14} /> Re-check
                  </button>
                  <a
                    className={btn}
                    href={`https://${d.domain}`}
                    target="_blank"
                    rel="noopener noreferrer"
                    onClick={() => setInfoTarget(null)}
                  >
                    <ExternalLink size={14} /> Visit Site
                  </a>
                  <button
                    className="inline-flex items-center gap-1.5 px-3 py-1.5 rounded-lg border border-panel-border text-sm text-panel-muted hover:text-red-400 hover:border-red-500/40 transition-colors"
                    onClick={() => act(() => handleDelete(d.id, d.domain))}
                  >
                    <Trash2 size={14} /> Delete
                  </button>
                </div>
              </div>
            </div>
          );
        })()}
      </Modal>
    </div>
  );
}
