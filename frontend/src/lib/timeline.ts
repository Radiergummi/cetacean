import type { HistoryEntry, Transition } from "../api/types";
import { attribution, reachedFailure } from "./activity";
import { formatDateTime, formatDuration } from "./format";

/**
 * Something on a resource's timeline, in epoch seconds: a point or a range.
 * Changes are points, gaps are ranges, and annotations are either.
 */
export type TimelineItem =
  | { shape: "point"; kind: "change"; at: number; entry: HistoryEntry }
  | { shape: "range"; kind: "gap"; from: number; to: number; entry: HistoryEntry }
  | { shape: "point"; kind: "annotation"; at: number; entry: HistoryEntry }
  | { shape: "range"; kind: "annotation"; from: number; to: number; entry: HistoryEntry };

const pastTense: Record<string, string> = {
  create: "Created",
  update: "Updated",
  remove: "Removed",
};

/**
 * An RFC 3339 timestamp in epoch seconds; NaN when it does not parse.
 */
export function seconds(timestamp: string): number {
  return new Date(timestamp).getTime() / 1000;
}

/**
 * The items a resource's charts draw. A service's history holds its tasks'
 * changes too, and only `type`'s own are kept; the server has already chosen
 * the annotations. Kinds this client does not know are skipped, as the API asks.
 */
export function timelineItems(entries: HistoryEntry[], type: string): TimelineItem[] {
  const items: TimelineItem[] = [];

  for (const entry of entries) {
    if (entry.kind === "change" && entry.type === type) {
      const at = seconds(entry.timestamp);

      if (Number.isFinite(at)) {
        items.push({ shape: "point", kind: "change", at, entry });
      }

      continue;
    }

    if (entry.kind === "annotation") {
      const from = seconds(entry.timestamp);
      const to = seconds(entry.until ?? entry.timestamp);

      if (!Number.isFinite(from) || !Number.isFinite(to)) {
        continue;
      }

      if (entry.until === undefined) {
        items.push({ shape: "point", kind: "annotation", at: from, entry });
      } else if (to > from) {
        items.push({ shape: "range", kind: "annotation", from, to, entry });
      }

      continue;
    }

    if (entry.kind === "gap") {
      const from = seconds(entry.timestamp);
      const to = seconds(entry.until ?? entry.timestamp);

      if (Number.isFinite(from) && Number.isFinite(to) && to > from) {
        items.push({ shape: "range", kind: "gap", from, to, entry });
      }
    }
  }

  return items;
}

/** Which transition words an entry that carries several. */
const wordingOrder = ["state", "update_state", "availability", "replicas", "image"];

const taskStateWording: Record<string, string> = {
  failed: "Failed",
  rejected: "Rejected",
  orphaned: "Orphaned",
  running: "Started",
  complete: "Completed",
  shutdown: "Shut down",
};

const nodeStateWording: Record<string, string> = {
  down: "Went down",
  ready: "Came up",
  disconnected: "Disconnected",
  unknown: "State unknown",
};

const updateStateWording: Record<string, string> = {
  updating: "Update started",
  paused: "Update paused",
  completed: "Update completed",
  rollback_started: "Rollback started",
  rollback_paused: "Rollback paused",
  rollback_completed: "Rolled back",
};

const availabilityWording: Record<string, string> = {
  drain: "Drained",
  pause: "Paused",
  active: "Activated",
};

/**
 * A value's wording, or the value itself made readable when this version
 * has none: a later Docker may name a state these tables lack.
 */
function worded(wording: Record<string, string>, value: string): string {
  if (Object.hasOwn(wording, value)) {
    return wording[value] ?? "";
  }

  const readable = value.replaceAll("_", " ");

  return readable.charAt(0).toUpperCase() + readable.slice(1);
}

/** One moved value's wording, without the error. */
function transitionTitle(type: string, { field, from, to }: Transition): string {
  switch (field) {
    case "state":
      return worded(type === "node" ? nodeStateWording : taskStateWording, to);
    case "update_state":
      return worded(updateStateWording, to);
    case "availability":
      return worded(availabilityWording, to);
    case "replicas":
      return from ? `Scaled from ${from} to ${to}` : `Scaled to ${to}`;
    default:
      return "Image changed";
  }
}

/**
 * An update worded from the most telling value it moved, then Docker's error
 * where a task failed; so is a task first seen failed. Empty for an entry
 * worded from its action. Held to `internal/api/testdata/change-wording.json`,
 * as `transitionHeadline` in `internal/api/change_wording.go` is.
 */
export function transitionHeadline(entry: HistoryEntry): string {
  const { action, error, transitions, type } = entry;

  const fromTransitions = action === "update" || (action === "create" && reachedFailure(entry));

  if (!fromTransitions) {
    return "";
  }

  const moved = wordingOrder
    .map((field) => transitions?.find((transition) => transition.field === field))
    .find((transition) => transition !== undefined);

  if (!moved) {
    return "";
  }

  const title = transitionTitle(type, moved);

  return title && error ? `${title}: ${error.replace(/^task: /, "")}` : title;
}

/**
 * What a change did: what it moved when it says so, and otherwise its
 * action, "Updated".
 */
export function changeHeadline(entry: HistoryEntry): string {
  return transitionHeadline(entry) || (pastTense[entry.action] ?? entry.action);
}

/**
 * What a change did and, when it was made through Cetacean, who made it:
 * "Updated by alice via MCP".
 */
export function describeChange(entry: HistoryEntry): string {
  const headline = changeHeadline(entry);

  return entry.actor ? `${headline} ${attribution(entry.actor)}` : headline;
}

/**
 * A gap as the activity feed and the charts word it: nobody watched, so
 * nothing was recorded.
 */
export function describeGap(from: number, to: number): { title: string; detail: string } {
  return {
    title: `Not watching for ${formatDuration((to - from) * 1_000_000_000)}`,
    detail: `Nothing recorded from ${formatDateTime(new Date(from * 1000))} to ${formatDateTime(new Date(to * 1000))}`,
  };
}

export const dayAndTime = {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
} as const;

/**
 * When an annotation says it happened, hedged because a person wrote it:
 * "about Nov 1, 14:00–14:30". A range dates its end only on another day.
 */
export function describeAnnotationTime(from: number, to?: number | undefined): string {
  const start = new Date(from * 1000);
  const text = `about ${formatDateTime(start, dayAndTime)}`;

  if (to === undefined) {
    return text;
  }

  const end = new Date(to * 1000);

  return start.toDateString() === end.toDateString()
    ? `${text}–${formatDateTime(end, { hour: "2-digit", minute: "2-digit" })}`
    : `${text} – ${formatDateTime(end, dayAndTime)}`;
}
