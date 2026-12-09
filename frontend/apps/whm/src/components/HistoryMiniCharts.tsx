import { useEffect, useState } from "react";
import { Card } from "@serverpanel/ui";
import api from "@/lib/api";
import { Activity } from "lucide-react";
import { LineChart, Line, XAxis, YAxis, CartesianGrid, Tooltip, ResponsiveContainer, Legend } from "recharts";

interface Pt { time: string; cpu?: number; memory?: number; load?: number }
interface Raw { timestamp: string; value: number }

const PERIODS = [
  { value: "1h", label: "1H" },
  { value: "6h", label: "6H" },
  { value: "24h", label: "24H" },
];

const tooltipStyle = {
  backgroundColor: "#0f172a",
  border: "1px solid #334155",
  borderRadius: "8px",
  color: "#e2e8f0",
};

function fmt(ts: string, period: string): string {
  const d = new Date(ts);
  return period === "24h" || period === "7d" || period === "30d"
    ? d.toLocaleString([], { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit" })
    : d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit" });
}

function PeriodToggle({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  return (
    <div className="flex items-center gap-1">
      {PERIODS.map((p) => (
        <button
          key={p.value}
          onClick={() => onChange(p.value)}
          className={`px-2 py-0.5 rounded text-[11px] font-medium transition-colors ${
            value === p.value
              ? "bg-blue-600 text-white"
              : "bg-panel-bg text-panel-muted hover:text-panel-text border border-panel-border"
          }`}
        >
          {p.label}
        </button>
      ))}
    </div>
  );
}

function Empty() {
  return (
    <div className="h-48 bg-panel-bg rounded-lg border border-panel-border flex items-center justify-center text-center px-4">
      <div>
        <Activity size={28} className="text-panel-muted/20 mx-auto mb-2" />
        <p className="text-panel-muted text-xs">No data yet — metrics collect every 60s</p>
      </div>
    </div>
  );
}

// Fetches /monitor/history for the given metrics and merges by timestamp.
// A seq counter / cleanup flag drops stale responses.
function useHistory(metrics: Array<"cpu" | "memory" | "load">, period: string, refreshKey: number) {
  const [data, setData] = useState<Pt[]>([]);
  const key = metrics.join(",");
  useEffect(() => {
    let cancelled = false;
    const load = async () => {
      const results = await Promise.allSettled(
        metrics.map((m) => api.get("/monitor/history", { params: { metric: m, period } })),
      );
      if (cancelled) return;
      const map = new Map<string, Pt>();
      results.forEach((r, i) => {
        if (r.status !== "fulfilled") return;
        const rows: Raw[] = r.value.data?.data || [];
        for (const item of rows) {
          const t = fmt(item.timestamp, period);
          const ex = map.get(t) || { time: t };
          ex[metrics[i]] = Math.round((item.value || 0) * 100) / 100;
          map.set(t, ex);
        }
      });
      setData(Array.from(map.values()));
    };
    load();
    return () => { cancelled = true; };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, period, refreshKey]);
  return data;
}

export function CpuRamHistoryCard({ refreshKey = 0, defaultPeriod = "6h" }: { refreshKey?: number; defaultPeriod?: string }) {
  const [period, setPeriod] = useState(defaultPeriod);
  const data = useHistory(["cpu", "memory"], period, refreshKey);
  return (
    <Card>
      <div className="p-5">
        <div className="flex items-center justify-between mb-4">
          <h3 className="text-sm font-semibold text-panel-text uppercase tracking-wider">CPU &amp; RAM history</h3>
          <PeriodToggle value={period} onChange={setPeriod} />
        </div>
        {data.length > 0 ? (
          <div className="h-48">
            <ResponsiveContainer width="100%" height="100%">
              <LineChart data={data}>
                <CartesianGrid strokeDasharray="3 3" stroke="#1e293b" />
                <XAxis dataKey="time" tick={{ fill: "#64748b", fontSize: 10 }} stroke="#334155" minTickGap={30} />
                <YAxis domain={[0, 100]} tick={{ fill: "#64748b", fontSize: 10 }} stroke="#334155" tickFormatter={(v) => `${v}%`} width={40} />
                <Tooltip contentStyle={tooltipStyle} formatter={(v: number) => [`${v}%`]} />
                <Legend wrapperStyle={{ fontSize: 11 }} />
                <Line type="monotone" dataKey="cpu" name="CPU" stroke="#3b82f6" strokeWidth={2} dot={false} connectNulls />
                <Line type="monotone" dataKey="memory" name="RAM" stroke="#22c55e" strokeWidth={2} dot={false} connectNulls />
              </LineChart>
            </ResponsiveContainer>
          </div>
        ) : (
          <Empty />
        )}
      </div>
    </Card>
  );
}

export function LoadHistoryCard({ refreshKey = 0, period }: { refreshKey?: number; period: string }) {
  const data = useHistory(["load"], period, refreshKey);
  return (
    <Card>
      <div className="p-5">
        <h3 className="text-sm font-semibold text-panel-text uppercase tracking-wider mb-4">Load (1m)</h3>
        {data.length > 0 ? (
          <div className="h-48">
            <ResponsiveContainer width="100%" height="100%">
              <LineChart data={data}>
                <CartesianGrid strokeDasharray="3 3" stroke="#1e293b" />
                <XAxis dataKey="time" tick={{ fill: "#64748b", fontSize: 10 }} stroke="#334155" minTickGap={30} />
                <YAxis tick={{ fill: "#64748b", fontSize: 10 }} stroke="#334155" width={40} />
                <Tooltip contentStyle={tooltipStyle} formatter={(v: number) => [v, "Load"]} />
                <Line type="monotone" dataKey="load" name="Load" stroke="#a855f7" strokeWidth={2} dot={false} connectNulls />
              </LineChart>
            </ResponsiveContainer>
          </div>
        ) : (
          <Empty />
        )}
      </div>
    </Card>
  );
}
