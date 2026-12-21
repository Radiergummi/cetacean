import { apiPath } from "@/lib/basePath";
import { useQuery } from "@tanstack/react-query";

/** The watcher block of GET /-/health. Absent when no watcher is attached. */
interface WatcherHealth {
  connected: boolean;
  watchingSince?: string;
  resources?: Record<string, { state: "fresh" | "stale" | "unknown" }>;
  lastSyncAt?: string;
  lastSyncAgeSeconds?: number;
}

export interface ClusterFreshness {
  /** Whether Cetacean is still tracking the cluster. */
  watchingSince?: string | undefined;
  tracking: boolean | undefined;
  lastVerified: number | undefined;
  unknown: string[];
  stale: string[];

  lastSyncAgeSeconds: number | undefined;
}

const clusterFreshnessQueryKey = ["cluster-freshness"] as const;

/**
 * Polls the health endpoint for whether Cetacean is still tracking the cluster.
 * Losing the Docker connection does not disconnect the browser, so nothing else
 * distinguishes a live dashboard from a frozen one.
 *
 * A failed poll retains the last observation but cannot confirm tracking.
 */
export function useClusterFreshness({ poll = false } = {}): ClusterFreshness {
  const { data, isError, dataUpdatedAt, isStale } = useQuery({
    queryKey: clusterFreshnessQueryKey,
    enabled: poll,
    retry: false,
    queryFn: async (): Promise<WatcherHealth> => {
      const response = await fetch(apiPath("/-/health"), {
        signal: AbortSignal.timeout(10_000),
        headers: { Accept: "application/json" },
      });

      if (!response.ok) {
        throw new Error("Health check failed");
      }

      const body = (await response.json()) as { watcher?: WatcherHealth };

      if (
        typeof body?.watcher?.connected !== "boolean" ||
        Object.values(body.watcher.resources ?? {}).some(
          (entry) => !["fresh", "stale", "unknown"].includes(entry?.state),
        )
      ) {
        throw new Error("Invalid watcher health");
      }
      return body.watcher;
    },
    refetchInterval: 30_000,
    staleTime: 60_000,
  });

  if (!data) {
    return {
      tracking: undefined,
      lastVerified: undefined,
      unknown: [],
      stale: [],
      lastSyncAgeSeconds: undefined,
    };
  }

  const resources = Object.entries(data.resources ?? {});
  const names = (state: "unknown" | "stale") =>
    resources.filter(([, entry]) => entry.state === state).map(([name]) => name);

  return {
    watchingSince: !isError && data.connected ? data.watchingSince : undefined,
    tracking: isError || isStale ? undefined : data.connected,
    lastVerified: dataUpdatedAt,
    unknown: names("unknown"),
    stale: names("stale"),
    lastSyncAgeSeconds: data.lastSyncAgeSeconds,
  };
}

/** Renders a sync age the way the rest of the indicator renders time. */
export function formatSyncAge(seconds: number | undefined): string {
  if (seconds === undefined) {
    return "";
  }

  if (seconds < 60) {
    return `${Math.round(seconds)}s ago`;
  }

  if (seconds < 3_600) {
    return `${Math.floor(seconds / 60)}m ago`;
  }

  return `${Math.floor(seconds / 3_600)}h ago`;
}
