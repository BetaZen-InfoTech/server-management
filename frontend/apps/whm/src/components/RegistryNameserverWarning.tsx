import { useEffect, useState } from "react";
import { AlertTriangle, RefreshCw } from "lucide-react";
import api from "@/lib/api";
import { useAuthStore } from "@/store/auth";

interface RegistryNSIssue {
  nameserver: string;
  registry_ips: string[];
  server_ip: string;
  registrable: string;
  domains: string[];
}

// Shown only when the domain registry still has an old server's address for our
// nameservers. Nothing on this server can correct that, so it says where to.
export default function RegistryNameserverWarning() {
  const isOwner = useAuthStore((s) => s.user?.role === "vendor_owner");
  const [issues, setIssues] = useState<RegistryNSIssue[]>([]);
  const [checking, setChecking] = useState(false);

  const check = (refresh: boolean) => {
    setChecking(true);
    api.get(`/dns/registry-check${refresh ? "?refresh=1" : ""}`)
      .then((r) => setIssues(r.data?.data || []))
      .catch(() => {/* keep what is shown */})
      .finally(() => setChecking(false));
  };
  useEffect(() => {
    if (isOwner) check(false);
  }, [isOwner]);

  if (issues.length === 0) return null;
  const domains = [...new Set(issues.flatMap((i) => i.domains))];

  return (
    <div className="flex items-start gap-3 rounded-lg border border-red-500/40 bg-red-500/10 p-4 text-sm">
      <AlertTriangle size={18} className="mt-0.5 shrink-0 text-red-400" />
      <div className="min-w-0 flex-1 space-y-2 text-panel-text">
        <p className="font-semibold">Your nameservers still have the old server's IP at the registrar</p>
        <p className="text-panel-muted">
          {domains.join(", ")} and their subdomains load only sometimes, and their SSL cannot renew.
        </p>
        <p>
          Log in where <b>{issues[0].registrable}</b> is registered, open Personal / Child nameservers, and change:
        </p>
        <ul className="space-y-1 font-mono text-xs">
          {issues.map((i) => (
            <li key={i.nameserver}>
              {i.nameserver}: <span className="text-red-400">{i.registry_ips.join(", ")}</span> →{" "}
              <span className="text-emerald-400">{i.server_ip}</span>
            </li>
          ))}
        </ul>
      </div>
      <button
        onClick={() => check(true)}
        disabled={checking}
        className="flex shrink-0 items-center gap-1.5 text-xs text-panel-muted hover:text-panel-text"
      >
        <RefreshCw size={13} className={checking ? "animate-spin" : ""} /> Check again
      </button>
    </div>
  );
}
