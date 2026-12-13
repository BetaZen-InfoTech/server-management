import { useState, useEffect, useCallback } from "react";
import { Card, Button, confirmAction } from "@serverpanel/ui";
import api from "@/lib/api";
import toast from "react-hot-toast";
import {
  Eraser, RefreshCw, Trash2, HardDrive, AlertTriangle,
  ChevronDown, ChevronRight, FolderSearch, FileWarning,
} from "lucide-react";

interface CleanupItem { path: string; bytes: number; modified_at: string }
interface CleanupCategory {
  key: string;
  label: string;
  description: string;
  risk: "safe" | "caution";
  default_selected: boolean;
  bytes: number;
  count: number;
  items: CleanupItem[];
  note?: string;
}
interface DiskInfo { total: number; used: number; free: number; used_percent: number }
interface ScanReport { disk: DiskInfo; categories: CleanupCategory[]; large_files: CleanupItem[]; scanned_at: string; partial?: boolean }
interface CleanResult { key: string; label: string; freed_bytes: number; removed: number; error?: string }
interface UsageReport { entries: { path: string; bytes: number }[]; computed_at: string; partial: boolean }

function formatBytes(n: number): string {
  if (!n || n < 0) return "0 B";
  const units = ["B", "KB", "MB", "GB", "TB"];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
  return `${v.toFixed(i === 0 ? 0 : 1)} ${units[i]}`;
}

function formatDate(s?: string): string {
  if (!s) return "";
  const d = new Date(s);
  return isNaN(d.getTime()) ? s : d.toLocaleString();
}

const errMsg = (err: any, fallback: string) => err?.response?.data?.error?.message || fallback;

export default function DiskCleanupPage() {
  const [report, setReport] = useState<ScanReport | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [disk, setDisk] = useState<DiskInfo | null>(null);
  const [selected, setSelected] = useState<Record<string, boolean>>({});
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [cleaning, setCleaning] = useState(false);
  const [results, setResults] = useState<CleanResult[] | null>(null);
  const [deletingPath, setDeletingPath] = useState("");
  const [usage, setUsage] = useState<UsageReport | null>(null);
  const [analyzing, setAnalyzing] = useState(false);

  const scan = useCallback(async () => {
    setLoading(true);
    setError("");
    try {
      const res = await api.get("/disk-cleanup", { timeout: 180000 });
      const d: ScanReport = res.data?.data;
      setReport(d);
      setDisk(d.disk);
      const sel: Record<string, boolean> = {};
      (d.categories || []).forEach((c) => { sel[c.key] = c.default_selected && c.bytes > 0; });
      setSelected(sel);
    } catch (err: any) {
      setError(errMsg(err, "Failed to scan disk"));
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => { scan(); }, [scan]);

  const categories = report?.categories || [];
  const selectedCats = categories.filter((c) => selected[c.key] && c.bytes > 0);
  const selectedBytes = selectedCats.reduce((s, c) => s + c.bytes, 0);

  const cleanSelected = async () => {
    if (selectedCats.length === 0) return;
    const hasCaution = selectedCats.some((c) => c.risk === "caution");
    const list = selectedCats.map((c) => `${c.label} (${formatBytes(c.bytes)})`).join(", ");
    if (!(await confirmAction({
      title: "Clean selected?",
      description: `Permanently delete: ${list}. Total ${formatBytes(selectedBytes)}. This cannot be undone.${hasCaution ? " Some selected categories are marked CAUTION - review them carefully before continuing." : ""}`,
      danger: true,
      confirmLabel: "Delete permanently",
    }))) return;
    setCleaning(true);
    setResults(null);
    try {
      const res = await api.post(
        "/disk-cleanup/clean",
        { categories: selectedCats.map((c) => c.key) },
        { timeout: 600000 },
      );
      const d = res.data?.data;
      toast.success(`Freed ${formatBytes(d?.freed_bytes || 0)}`);
      setResults(d?.results || []);
      if (d?.disk) setDisk(d.disk);
      await scan();
    } catch (err: any) {
      if (err?.response?.status === 409) toast.error("Another cleanup is already running");
      else toast.error(errMsg(err, "Cleanup failed"));
    } finally {
      setCleaning(false);
    }
  };

  const deleteFile = async (f: CleanupItem) => {
    if (!(await confirmAction({
      title: "Delete file?",
      description: `Permanently delete "${f.path}" (${formatBytes(f.bytes)})? This cannot be undone.`,
      danger: true,
      confirmLabel: "Delete",
    }))) return;
    setDeletingPath(f.path);
    try {
      const res = await api.post("/disk-cleanup/delete-file", { path: f.path }, { timeout: 180000 });
      toast.success(`Freed ${formatBytes(res.data?.data?.freed_bytes || 0)}`);
      if (res.data?.data?.disk) setDisk(res.data.data.disk);
      await scan();
    } catch (err: any) {
      toast.error(errMsg(err, "Failed to delete file"));
    } finally {
      setDeletingPath("");
    }
  };

  const analyze = async (refresh = false) => {
    setAnalyzing(true);
    try {
      const res = await api.get(`/disk-cleanup/usage${refresh ? "?refresh=1" : ""}`, { timeout: 180000 });
      setUsage(res.data?.data);
    } catch (err: any) {
      toast.error(errMsg(err, "Failed to analyze disk usage"));
    } finally {
      setAnalyzing(false);
    }
  };

  const pct = disk?.used_percent ?? 0;
  const barColor = pct > 85 ? "bg-red-500" : pct >= 70 ? "bg-amber-500" : "bg-green-500";

  const usageEntries = [...(usage?.entries || [])].sort((a, b) => b.bytes - a.bytes);
  const usageMax = usageEntries.length ? usageEntries[0].bytes || 1 : 1;

  return (
    <div className="space-y-6">
      <div className="flex items-center justify-between">
        <div>
          <h1 className="text-xl font-bold text-panel-text">Disk Cleanup</h1>
          <p className="text-panel-muted text-sm mt-1">
            Find and remove files that are safe to delete. Nothing is deleted until you confirm.
          </p>
        </div>
        <Button
          onClick={scan}
          disabled={loading}
          className="flex items-center gap-2 px-3 py-2 bg-panel-surface border border-panel-border rounded-lg text-panel-muted hover:text-panel-text transition-colors text-sm"
        >
          <RefreshCw size={14} className={loading ? "animate-spin" : ""} />
          Rescan
        </Button>
      </div>

      {error && !report ? (
        <Card>
          <div className="p-5 flex items-center justify-between gap-4">
            <div className="flex items-center gap-3 text-red-400 text-sm">
              <AlertTriangle size={18} />
              {error}
            </div>
            <Button onClick={scan}>Retry</Button>
          </div>
        </Card>
      ) : loading && !report ? (
        <Card>
          <div className="p-8 text-center text-panel-muted text-sm">
            <RefreshCw size={18} className="animate-spin inline mr-2" />
            Scanning disk... this can take a while on large servers.
          </div>
        </Card>
      ) : (
        <>
          {/* Disk bar */}
          {disk && (
            <Card>
              <div className="p-5 space-y-3">
                <div className="flex items-center gap-3">
                  <HardDrive size={20} className="text-panel-muted" />
                  <div className="text-sm text-panel-text">
                    <span className="font-semibold">{formatBytes(disk.used)}</span> used of{" "}
                    <span className="font-semibold">{formatBytes(disk.total)}</span>
                    <span className="text-panel-muted"> - {formatBytes(disk.free)} free</span>
                  </div>
                  <div className="ml-auto text-sm font-semibold text-panel-text">{pct.toFixed(1)}%</div>
                </div>
                <div className="h-3 w-full rounded-full bg-panel-bg border border-panel-border overflow-hidden">
                  <div className={`h-full ${barColor} transition-all`} style={{ width: `${Math.min(100, Math.max(0, pct))}%` }} />
                </div>
              </div>
            </Card>
          )}

          {report?.partial && (
            <div className="flex items-center gap-2 px-4 py-3 rounded-lg text-sm bg-amber-500/10 text-amber-400 border border-amber-500/20">
              <AlertTriangle size={16} className="shrink-0" />
              The scan ran out of time before it finished, so the sizes below are a minimum. Rescan to continue.
            </div>
          )}

          {/* Categories */}
          <Card>
            <div className="p-5 space-y-3">
              <h3 className="text-base font-semibold text-panel-text flex items-center gap-2">
                <Eraser size={16} /> Cleanup categories
              </h3>
              <div className="divide-y divide-panel-border">
                {categories.map((c) => {
                  const empty = c.bytes === 0;
                  const open = !!expanded[c.key];
                  return (
                    <div key={c.key} className={`py-3 ${empty ? "opacity-60" : ""}`}>
                      <div className="flex items-start gap-3">
                        <input
                          type="checkbox"
                          className="mt-1"
                          checked={!!selected[c.key] && !empty}
                          disabled={empty || cleaning}
                          onChange={(e) => setSelected((s) => ({ ...s, [c.key]: e.target.checked }))}
                        />
                        <button
                          type="button"
                          className={`mt-0.5 text-panel-muted ${c.items.length > 0 ? "hover:text-panel-text" : "invisible"}`}
                          onClick={() => setExpanded((s) => ({ ...s, [c.key]: !s[c.key] }))}
                          title={open ? "Collapse" : "Expand"}
                        >
                          {open ? <ChevronDown size={16} /> : <ChevronRight size={16} />}
                        </button>
                        <div className="flex-1 min-w-0">
                          <div className="flex items-center gap-2">
                            <span className="text-sm font-medium text-panel-text">{c.label}</span>
                            {c.risk === "caution" && (
                              <span className="text-[10px] uppercase tracking-wide px-1.5 py-0.5 rounded bg-amber-500/10 text-amber-400 border border-amber-500/20">
                                caution
                              </span>
                            )}
                          </div>
                          <p className="text-xs text-panel-muted mt-0.5">{c.description}</p>
                          {c.note && <p className="text-xs text-panel-muted/70 mt-0.5 italic">{c.note}</p>}
                        </div>
                        <div className="text-right shrink-0">
                          {empty ? (
                            <div className="text-xs text-panel-muted">Nothing to clean</div>
                          ) : (
                            <>
                              <div className="text-sm font-bold text-panel-text">{formatBytes(c.bytes)}</div>
                              <div className="text-xs text-panel-muted">{c.count} item{c.count === 1 ? "" : "s"}</div>
                            </>
                          )}
                        </div>
                      </div>
                      {open && c.items.length > 0 && (
                        <div className="mt-2 ml-14 max-h-56 overflow-y-auto rounded-lg border border-panel-border bg-panel-bg">
                          {c.items.map((it) => (
                            <div key={it.path} className="flex items-center gap-3 px-3 py-1.5 text-xs border-b border-panel-border last:border-0">
                              <span className="font-mono text-panel-text truncate flex-1" title={it.path}>{it.path}</span>
                              <span className="text-panel-muted shrink-0">{formatBytes(it.bytes)}</span>
                              <span className="text-panel-muted shrink-0 hidden md:inline">{formatDate(it.modified_at)}</span>
                            </div>
                          ))}
                        </div>
                      )}
                    </div>
                  );
                })}
                {categories.length === 0 && (
                  <div className="py-4 text-sm text-panel-muted">No cleanup categories reported.</div>
                )}
              </div>

              <div className="flex items-center justify-between pt-2">
                <div className="text-sm text-panel-text">
                  Selected: <span className="font-bold">{formatBytes(selectedBytes)}</span>
                </div>
                <Button
                  variant="danger"
                  onClick={cleanSelected}
                  disabled={selectedCats.length === 0 || cleaning}
                  loading={cleaning}
                >
                  {cleaning ? "Cleaning..." : "Clean selected"}
                </Button>
              </div>

              {results && results.length > 0 && (
                <div className="mt-2 rounded-lg border border-panel-border bg-panel-bg p-3 space-y-1">
                  <div className="text-xs font-semibold text-panel-text mb-1">Last cleanup result</div>
                  {results.map((r) => (
                    <div key={r.key} className="text-xs">
                      <div className="flex items-center justify-between gap-3">
                        <span className="text-panel-text">{r.label}</span>
                        <span className="text-panel-muted shrink-0">
                          freed {formatBytes(r.freed_bytes)} ({r.removed} removed)
                        </span>
                      </div>
                      {/* A category can partly succeed: show what was freed AND what failed. */}
                      {r.error && <div className="text-red-400 break-all mt-0.5">{r.error}</div>}
                    </div>
                  ))}
                </div>
              )}
            </div>
          </Card>

          {/* Large files */}
          <Card>
            <div className="p-5 space-y-3">
              <h3 className="text-base font-semibold text-panel-text flex items-center gap-2">
                <FileWarning size={16} /> Large files to review
              </h3>
              <p className="text-xs text-panel-muted">
                Large files in /home, /root, /tmp and /var/tmp. These are not removed by Clean selected - review each one.
              </p>
              {(report?.large_files || []).length === 0 ? (
                <div className="text-sm text-panel-muted py-2">No large stray files found.</div>
              ) : (
                <div className="overflow-x-auto">
                  <table className="w-full text-sm">
                    <thead>
                      <tr className="text-left text-xs text-panel-muted border-b border-panel-border">
                        <th className="py-2 pr-3 font-medium">Path</th>
                        <th className="py-2 pr-3 font-medium whitespace-nowrap">Size</th>
                        <th className="py-2 pr-3 font-medium whitespace-nowrap">Modified</th>
                        <th className="py-2 w-24" />
                      </tr>
                    </thead>
                    <tbody>
                      {report!.large_files.map((f) => (
                        <tr key={f.path} className="border-b border-panel-border last:border-0">
                          <td className="py-2 pr-3 font-mono text-xs text-panel-text break-all">{f.path}</td>
                          <td className="py-2 pr-3 text-panel-text whitespace-nowrap">{formatBytes(f.bytes)}</td>
                          <td className="py-2 pr-3 text-panel-muted whitespace-nowrap">{formatDate(f.modified_at)}</td>
                          <td className="py-2 text-right">
                            <Button
                              variant="danger"
                              size="sm"
                              onClick={() => deleteFile(f)}
                              disabled={!!deletingPath}
                              loading={deletingPath === f.path}
                            >
                              <Trash2 size={13} className="mr-1" /> Delete
                            </Button>
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
            </div>
          </Card>
        </>
      )}

      {/* Usage analysis */}
      <Card>
        <div className="p-5 space-y-3">
          <div className="flex items-center justify-between">
            <h3 className="text-base font-semibold text-panel-text flex items-center gap-2">
              <FolderSearch size={16} /> What is using the disk
            </h3>
            {usage ? (
              <Button variant="secondary" size="sm" onClick={() => analyze(true)} disabled={analyzing}>
                <RefreshCw size={13} className={`mr-1 ${analyzing ? "animate-spin" : ""}`} /> Refresh
              </Button>
            ) : (
              <Button variant="secondary" size="sm" onClick={() => analyze(false)} disabled={analyzing}>
                Analyze
              </Button>
            )}
          </div>
          {analyzing && (
            <div className="text-sm text-panel-muted">
              <RefreshCw size={14} className="animate-spin inline mr-2" />
              Analyzing... this can take a minute
            </div>
          )}
          {usage && (
            <>
              <div className="text-xs text-panel-muted">Computed at {formatDate(usage.computed_at)}</div>
              {usage.partial && (
                <div className="flex items-center gap-2 text-xs text-amber-400 bg-amber-500/10 border border-amber-500/20 rounded-lg px-3 py-2">
                  <AlertTriangle size={14} /> Analysis timed out - some sizes are missing.
                </div>
              )}
              <div className="space-y-2">
                {usageEntries.map((e) => (
                  <div key={e.path}>
                    <div className="flex items-center justify-between text-xs">
                      <span className="font-mono text-panel-text truncate" title={e.path}>{e.path}</span>
                      <span className="text-panel-muted shrink-0 ml-3">{formatBytes(e.bytes)}</span>
                    </div>
                    <div className="h-1.5 mt-1 rounded-full bg-panel-bg overflow-hidden">
                      <div className="h-full bg-blue-500/70" style={{ width: `${Math.max(1, (e.bytes / usageMax) * 100)}%` }} />
                    </div>
                  </div>
                ))}
                {usageEntries.length === 0 && <div className="text-sm text-panel-muted">No entries returned.</div>}
              </div>
            </>
          )}
        </div>
      </Card>
    </div>
  );
}
