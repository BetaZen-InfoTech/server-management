import { useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";
import { Card } from "@serverpanel/ui";
import api from "@/lib/api";
import { Cpu } from "lucide-react";

interface TopProc {
  pid: string;
  command: string;
  user: string;
  cpu: number;
  memory: number;
}

function cpuColor(v: number): string {
  if (v >= 80) return "text-red-400";
  if (v >= 40) return "text-yellow-400";
  return "text-panel-text";
}

// Top processes by CPU. Reuses GET /processes?sort=cpu&limit=N (same call
// as ProcessesPage). Background refreshes fail silently (no toasts).
export default function TopProcessesCard({ refreshKey = 0, limit = 6 }: { refreshKey?: number; limit?: number }) {
  const navigate = useNavigate();
  const [procs, setProcs] = useState<TopProc[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    let cancelled = false;
    const load = () => {
      api.get("/processes", { params: { sort: "cpu", limit } })
        .then((r) => {
          if (cancelled) return;
          setProcs(r.data?.data || []);
          setFailed(false);
        })
        .catch(() => { if (!cancelled) setFailed(true); })
        .finally(() => { if (!cancelled) setLoaded(true); });
    };
    load();
    const t = setInterval(load, 15000);
    return () => { cancelled = true; clearInterval(t); };
  }, [refreshKey, limit]);

  return (
    <Card>
      <div className="p-5">
        <div className="flex items-center justify-between mb-4">
          <h3 className="text-sm font-semibold text-panel-text uppercase tracking-wider flex items-center gap-2">
            <Cpu size={14} className="text-blue-400" />
            Top processes by CPU
          </h3>
          <button
            onClick={() => navigate("/processes")}
            className="text-xs text-blue-400 hover:text-blue-300"
          >
            View all →
          </button>
        </div>
        {!loaded ? (
          <div className="space-y-2">
            {[1, 2, 3, 4].map((i) => (
              <div key={i} className="h-8 bg-panel-border/20 rounded animate-pulse" />
            ))}
          </div>
        ) : procs.length === 0 ? (
          <p className="text-xs text-panel-muted text-center py-6">
            {failed ? "Process list unavailable right now." : "No process data."}
          </p>
        ) : (
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="text-[11px] uppercase tracking-wider text-panel-muted text-left">
                  <th className="pb-2 font-medium">Command</th>
                  <th className="pb-2 font-medium hidden sm:table-cell">User</th>
                  <th className="pb-2 font-medium text-right">CPU</th>
                  <th className="pb-2 font-medium text-right">RAM</th>
                </tr>
              </thead>
              <tbody>
                {procs.slice(0, limit).map((p) => (
                  <tr key={p.pid} className="border-t border-panel-border/50">
                    <td className="py-1.5 pr-2 max-w-[10rem] sm:max-w-[16rem]">
                      <div className="truncate font-mono text-xs text-panel-text" title={p.command}>
                        {p.command}
                      </div>
                    </td>
                    <td className="py-1.5 pr-2 text-xs text-panel-muted hidden sm:table-cell">{p.user}</td>
                    <td className={`py-1.5 text-right font-medium ${cpuColor(p.cpu)}`}>
                      {(p.cpu ?? 0).toFixed(1)}%
                    </td>
                    <td className="py-1.5 text-right text-panel-muted">{(p.memory ?? 0).toFixed(1)}%</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </div>
    </Card>
  );
}
