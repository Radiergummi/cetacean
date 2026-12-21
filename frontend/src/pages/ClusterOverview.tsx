// oxlint-disable react/refs -- `prevRef` holds the previous cluster snapshot
// to render deltas against. It is written in an effect cleanup and read during
// render, which is the flagged pattern; replacing it with the state-adjustment
// idiom changes when deltas reset, so it is left as-is deliberately.
import { api, type ClusterSnapshot, type ManagerQuorum } from "../api/client";
import ActivityFeed from "../components/ActivityFeed";
import CollapsibleSection from "../components/CollapsibleSection";
import FetchError from "../components/FetchError";
import {
  CapacitySection,
  MetricsPanel,
  MonitoringStatus,
  StackDrillDownChart,
} from "../components/metrics";
import PageHeader from "../components/PageHeader";
import RecommendationSummary from "../components/RecommendationSummary";
import { useClusterFreshness } from "../hooks/useClusterFreshness";
import { useDebouncedInvalidation } from "../hooks/useDebouncedInvalidation";
import { isPrometheusReady, useMonitoringStatus } from "../hooks/useMonitoringStatus";
import { stackResourceCharts } from "../lib/stackQueries";
import { useQuery } from "@tanstack/react-query";
import { TrendingDown, TrendingUp } from "lucide-react";
import { useEffect, useRef } from "react";
import { Link } from "react-router-dom";

const clusterStackCharts = stackResourceCharts();

export default function ClusterOverview() {
  const prevRef = useRef<ClusterSnapshot | null>(null);

  const {
    data: snapshot,
    error: clusterError,
    refetch: refetchCluster,
  } = useQuery({
    queryKey: ["cluster"],
    queryFn: () => api.cluster(),
    select: ({ data }) => data,
  });

  const { data: history = [], isLoading: historyLoading } = useQuery({
    queryKey: ["history", { limit: 25 }],
    queryFn: ({ signal }) => api.recentActivity({}, 25, signal),
  });

  useEffect(() => {
    return () => {
      if (snapshot) {
        prevRef.current = snapshot;
      }
    };
  }, [snapshot]);

  useDebouncedInvalidation("/events", {
    resourceKeys: [["cluster"]],
    timelineKeys: [["history"]],
    delay: 2_000,
  });

  const { unknown, stale } = useClusterFreshness();
  function coverage(...kinds: string[]) {
    if (kinds.some((kind) => unknown.includes(kind))) return "Unknown";
    if (kinds.some((kind) => stale.includes(kind))) return "Stale";
    return undefined;
  }

  const monitoring = useMonitoringStatus();
  const hasPrometheus = isPrometheusReady(monitoring);

  if (!snapshot && clusterError) {
    return (
      <div>
        <PageHeader title="Cluster Overview" />
        <FetchError
          message={clusterError.message}
          onRetry={() => refetchCluster()}
        />
      </div>
    );
  }

  if (!snapshot) {
    return (
      <div>
        <PageHeader title="Cluster Overview" />
        <div className="grid grid-cols-2 gap-4 md:grid-cols-3 xl:grid-cols-5">
          {Array.from({ length: 5 }).map((_, index) => (
            <div
              key={index}
              className="rounded-lg border bg-card p-6"
            >
              <div className="mb-2 h-4 w-20 rounded bg-muted" />
              <div className="h-8 w-12 rounded bg-muted" />
            </div>
          ))}
        </div>
      </div>
    );
  }

  const prev = prevRef.current;
  const tasksFailed = snapshot.tasksByState?.["failed"] || 0;
  const prevFailed = prev?.tasksByState?.["failed"] || 0;
  const tasksRunning = snapshot.tasksByState?.["running"] || 0;

  return (
    <div>
      <PageHeader title="Cluster Overview" />

      {monitoring && <MonitoringStatus status={monitoring} />}

      {/* Health Row */}
      <div className="mb-6 grid grid-cols-2 gap-4 md:grid-cols-3 xl:grid-cols-5">
        <HealthCard
          label="Nodes"
          coverage={coverage("nodes")}
          primary={`${snapshot.nodesReady}/${snapshot.nodeCount} ready`}
          secondary={
            [
              snapshot.nodesDown > 0 && `${snapshot.nodesDown} down`,
              snapshot.nodesDraining > 0 && `${snapshot.nodesDraining} draining`,
            ]
              .filter(Boolean)
              .join(", ") || "all ready"
          }
          status={snapshot.nodesDown > 0 ? "red" : snapshot.nodesDraining > 0 ? "amber" : "green"}
          to="/nodes"
        />
        <HealthCard
          label="Managers"
          coverage={coverage("nodes")}
          to="/nodes"
          {...describeQuorum(snapshot.quorum)}
        />
        <HealthCard
          label="Services"
          coverage={coverage("services", "tasks")}
          primary={`${snapshot.servicesConverged}/${snapshot.serviceCount} converged`}
          secondary={
            snapshot.servicesDegraded > 0 ? `${snapshot.servicesDegraded} degraded` : "all healthy"
          }
          status={snapshot.servicesDegraded > 0 ? "amber" : "green"}
          to="/services"
        />
        <HealthCard
          label="Failed Tasks"
          coverage={coverage("tasks")}
          primary={String(tasksFailed)}
          secondary={tasksFailed > 0 ? "needs attention" : "none"}
          status={tasksFailed > 0 ? "red" : "neutral"}
          delta={prev ? tasksFailed - prevFailed : undefined}
          to={tasksFailed > 0 ? "/tasks?state=failed" : "/tasks"}
        />
        <HealthCard
          label="Tasks"
          coverage={coverage("tasks", "services")}
          primary={`${tasksRunning} running`}
          secondary={`${snapshot.taskCount} total · ${snapshot.stackCount} stacks`}
          status="neutral"
          to="/tasks"
        />
      </div>

      {/* Two-column: Capacity + Activity */}
      <div className="mb-6 grid grid-cols-1 gap-6 md:grid-cols-2">
        <CollapsibleSection title="Capacity">
          <CapacitySection snapshot={snapshot} />
          <div className="mt-4">
            <RecommendationSummary />
          </div>
        </CollapsibleSection>
        <CollapsibleSection
          title="Recent Activity"
          controls={
            <Link
              to="/history"
              className="text-sm text-link hover:underline"
            >
              View all
            </Link>
          }
        >
          <div className="max-h-80 overflow-y-auto rounded-lg border bg-card p-4">
            <ActivityFeed
              entries={history}
              loading={historyLoading}
            />
          </div>
        </CollapsibleSection>
      </div>

      {hasPrometheus && (
        <div className="mb-6">
          <MetricsPanel
            header="Resource Usage by Stack"
            stackable
          >
            <StackDrillDownChart {...clusterStackCharts.cpu} />
            <StackDrillDownChart {...clusterStackCharts.memory} />
          </MetricsPanel>
        </div>
      )}
    </div>
  );
}

/**
 * Describe the manager quorum for its health card from the verdict the server
 * reached: red once quorum is lost or one more loss would lose it, amber for
 * any other unreachable manager, and neutral for a set with no tolerance by
 * design, which the recommendations take up when there are nodes to promote.
 */
export function describeQuorum({ managers, reachable, size, held, canLose }: ManagerQuorum): {
  primary: string;
  secondary: string;
  status: "green" | "amber" | "red" | "neutral";
} {
  const primary = `${reachable}/${managers} reachable`;

  if (managers === 0) {
    return { primary: "—", secondary: "no managers known yet", status: "neutral" };
  }

  if (!held) {
    return { primary, secondary: `quorum lost, ${size} needed`, status: "red" };
  }

  const tolerates = `tolerates ${canLose} manager ${canLose === 1 ? "failure" : "failures"}`;

  if (reachable < managers) {
    return canLose === 0
      ? { primary, secondary: "one more loss breaks quorum", status: "red" }
      : { primary, secondary: `${tolerates} more`, status: "amber" };
  }

  if (canLose === 0) {
    return { primary, secondary: "tolerates no manager failure", status: "neutral" };
  }

  return { primary, secondary: tolerates, status: "green" };
}

function HealthCard({
  coverage,
  label,
  primary,
  secondary,
  status,
  delta,
  to,
}: {
  coverage: "Unknown" | "Stale" | undefined;
  label: string;
  primary: string;
  secondary: string;
  status: "green" | "amber" | "red" | "neutral";
  delta?: number | undefined;
  to: string;
}) {
  return (
    <Link
      to={to}
      data-status={coverage ? "amber" : status}
      className="group block cursor-pointer rounded-lg border bg-card p-5 transition-all hover:border-foreground/20 hover:shadow-sm data-[status=amber]:border-status-warning/30 data-[status=amber]:bg-status-warning/5 data-[status=green]:border-status-ok/30 data-[status=green]:bg-status-ok/5 data-[status=red]:border-status-danger/30 data-[status=red]:bg-status-danger/5"
    >
      <div className="mb-1.5 text-xs font-medium tracking-wider text-muted-foreground uppercase">
        {label}
      </div>
      <div className="flex items-center gap-2">
        <span className="text-2xl font-semibold tabular-nums group-data-[status=amber]:text-status-warning group-data-[status=green]:text-status-ok group-data-[status=red]:text-status-danger">
          {coverage ?? primary}
        </span>
        {!coverage && delta != null && delta !== 0 && (
          <span
            data-negative={delta < 0 || undefined}
            className="flex items-center gap-0.5 text-xs font-medium text-status-danger data-negative:text-status-ok"
          >
            {delta > 0 ? <TrendingUp className="size-3" /> : <TrendingDown className="size-3" />}
            {delta > 0 ? `+${delta}` : delta}
          </span>
        )}
      </div>
      <div className="mt-1 text-xs text-muted-foreground">
        {coverage ? "Open last known data" : secondary}
      </div>
    </Link>
  );
}
