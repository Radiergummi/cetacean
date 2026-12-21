import { api } from "../api/client";
import { formatSyncAge, useClusterFreshness } from "../hooks/useClusterFreshness";
import { useConnection } from "../hooks/useResourceStream";
import { showErrorToast } from "../lib/showErrorToast";
import { Spinner } from "./Spinner";
import { Button } from "./ui/button";
import { RefreshCw } from "lucide-react";
import { useEffect, useRef, useState } from "react";

/** The browser has lost Cetacean, Cetacean has lost Docker, or all is current. */
function statusLabel({ connected, stale }: { connected: boolean; stale: boolean }): string {
  if (!connected) {
    return "Reconnecting";
  }

  if (stale) {
    return "Stale";
  }

  return "Live";
}

function statusTitle({
  connected,
  stale,
  ago,
  syncAge,
}: {
  connected: boolean;
  stale: boolean;
  ago: string;
  syncAge: string;
}): string {
  if (!connected) {
    return "Reconnecting…";
  }

  if (stale) {
    return (
      "Cetacean cannot reach Docker. Everything shown is the state it last read" +
      (syncAge ? `, ${syncAge}` : "") +
      "; it will catch up on its own once the connection returns."
    );
  }

  return `Connected${ago ? ` · last event ${ago}` : ""}`;
}

export function ResourceSyncWarning() {
  const { unknown, stale } = useClusterFreshness();

  if (!unknown.length && !stale.length) {
    return null;
  }

  return (
    <div
      role="status"
      className="mb-4 border-l-2 border-status-warning px-3 py-1 text-sm"
    >
      {unknown.length > 0 && (
        <p>Unverified lists ({unknown.join(", ")}). Empty results may be incomplete.</p>
      )}
      {stale.length > 0 && (
        <p>Last known data ({stale.join(", ")}). Counts and health checks may be outdated.</p>
      )}
    </div>
  );
}

export default function ConnectionStatus() {
  const { connected, lastEventAt } = useConnection();
  const {
    tracking,
    lastVerified,
    lastSyncAgeSeconds,
    unknown,
    stale: outdated,
  } = useClusterFreshness({ poll: true });

  // "Live" over frozen data is the one thing this indicator must not show.
  const uncertain = connected && tracking === undefined;
  const partial = connected && tracking && (unknown.length > 0 || outdated.length > 0);
  const stale = connected && (tracking !== true || partial === true);
  const syncAge = formatSyncAge(lastSyncAgeSeconds);
  const [ago, setAgo] = useState("");
  const [pulsing, setPulsing] = useState(false);
  const [resyncing, setResyncing] = useState(false);
  const previousEventRef = useRef(lastEventAt);

  async function handleResync() {
    if (resyncing) {
      return;
    }

    setResyncing(true);
    try {
      await api.resync();
    } catch (error) {
      showErrorToast(error, "Re-sync failed");
    } finally {
      setResyncing(false);
    }
  }

  // Brief pulse when a new event arrives
  useEffect(() => {
    if (lastEventAt && lastEventAt !== previousEventRef.current) {
      previousEventRef.current = lastEventAt;
      setPulsing(true);
      const timeout = setTimeout(() => setPulsing(false), 600);

      return () => clearTimeout(timeout);
    }

    return undefined;
  }, [lastEventAt]);

  // Update relative time every second
  useEffect(() => {
    if (!lastEventAt) {
      return;
    }

    const update = () => {
      const seconds = Math.round((Date.now() - lastEventAt) / 1_000);

      if (seconds < 5) {
        setAgo("just now");
      } else if (seconds < 60) {
        setAgo(`${seconds}s ago`);
      } else {
        setAgo(`${Math.floor(seconds / 60)}m ago`);
      }
    };

    update();

    const interval = setInterval(update, 1_000);

    return () => clearInterval(interval);
  }, [lastEventAt]);

  return (
    <div
      className="flex items-center gap-1.5"
      role="status"
      aria-live="polite"
      title={
        uncertain
          ? lastVerified
            ? `Cluster freshness unknown · last checked ${new Date(lastVerified).toLocaleString()}`
            : "Cluster freshness unknown"
          : partial
            ? "Some Docker lists could not be verified"
            : statusTitle({ connected, stale, ago, syncAge })
      }
    >
      <div
        data-connected={(connected && !stale) || undefined}
        data-stale={stale || undefined}
        data-pulsing={pulsing || undefined}
        className="size-2 animate-pulse rounded-full bg-status-danger transition-shadow duration-300 data-connected:animate-none data-connected:bg-status-ok data-pulsing:shadow-[0_0_6px_2px_oklch(from_var(--status-ok)_l_c_h/50%)] data-stale:animate-none data-stale:bg-status-warning"
      />
      <span className="hidden text-xs text-muted-foreground sm:inline">
        {uncertain ? "Unknown" : partial ? "Partial" : statusLabel({ connected, stale })}
        {connected && !stale && ago ? (
          <span className="hidden min-w-16 tabular-nums xl:inline"> · {ago}</span>
        ) : undefined}
        {stale && !uncertain && syncAge ? (
          <span className="hidden min-w-16 tabular-nums xl:inline"> · {syncAge}</span>
        ) : undefined}
      </span>
      <Button
        variant="ghost"
        size="icon-xs"
        onClick={() => {
          void handleResync();
        }}
        disabled={resyncing}
        title="Force a full re-sync from Docker. Use when the dashboard appears to be showing stale state."
        aria-label="Resync from Docker"
      >
        {resyncing ? <Spinner className="size-3" /> : <RefreshCw className="size-3" />}
      </Button>
    </div>
  );
}
