/**
 * The involuntary terminal states of a Swarm task. Mirrors `IsFailureState`
 * on the backend (`internal/cache/restarts.go`).
 */
const failedTaskStates = ["failed", "rejected", "orphaned"];

export function isFailedTaskState(state: string | undefined): boolean {
  return state != null && failedTaskStates.includes(state);
}

/**
 * Swarm task states in which the container has actually stopped: the failure
 * states plus the natural-completion ones, as `IsTerminalState` is on the
 * backend. ExitCode is only meaningful here — for non-terminal states Docker
 * often reports a placeholder value like -1.
 */
const terminalTaskStates = new Set([...failedTaskStates, "complete", "shutdown", "remove"]);

export function isTerminalTaskState(state: string | undefined): boolean {
  return state != null && terminalTaskStates.has(state);
}
