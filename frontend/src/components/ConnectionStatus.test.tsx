import { ConnectionProvider } from "../hooks/useResourceStream";
import ConnectionStatus, { ResourceSyncWarning } from "./ConnectionStatus";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { toast } from "sonner";
import { describe, it, expect, vi, afterEach } from "vitest";

vi.mock("sonner", () => ({ toast: { error: vi.fn<(message: string) => void>() } }));

afterEach(() => {
  vi.restoreAllMocks();
});

/**
 * Answers the /-/health poll behind useClusterFreshness. No watcher block is
 * what a server without one returns, and means "nothing to report".
 */
function stubHealth(watcher: Record<string, unknown> | null) {
  vi.stubGlobal(
    "fetch",
    vi.fn(() =>
      Promise.resolve({
        ok: true,
        json: () => Promise.resolve(watcher === null ? {} : { watcher }),
      } as Response),
    ),
  );
}

function createWrapper(connected: boolean, lastEventAt: number | null) {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, gcTime: 0 } },
  });

  return function wrapper({ children }: { children: ReactNode }) {
    return (
      <QueryClientProvider client={client}>
        <ConnectionProvider value={{ connected, lastEventAt }}>{children}</ConnectionProvider>
      </QueryClientProvider>
    );
  };
}

describe("ConnectionStatus", () => {
  it("shows 'Live' when connected", async () => {
    stubHealth({ connected: true });
    render(<ConnectionStatus />, { wrapper: createWrapper(true, null) });
    expect(await screen.findByText("Live")).toBeInTheDocument();
  });

  it("shows 'Reconnecting' when disconnected", async () => {
    stubHealth({ connected: true });
    render(<ConnectionStatus />, { wrapper: createWrapper(false, null) });
    expect(screen.getByText("Reconnecting")).toBeInTheDocument();
  });

  it("shows 'Live' when reconnected", async () => {
    stubHealth({ connected: true });
    render(<ConnectionStatus />, { wrapper: createWrapper(true, Date.now()) });
    expect(await screen.findByText("Live")).toBeInTheDocument();
  });
});

describe("ConnectionStatus cluster freshness", () => {
  // Losing Docker does not disconnect the browser, so the indicator would
  // otherwise report "Live" over data that stopped moving.
  it("shows 'Stale' when the browser is connected but Cetacean is not", async () => {
    stubHealth({ connected: false, lastSyncAgeSeconds: 942 });

    render(<ConnectionStatus />, { wrapper: createWrapper(true, Date.now()) });

    await waitFor(() => {
      expect(screen.getByText("Stale")).toBeInTheDocument();
    });

    expect(screen.queryByText("Live")).not.toBeInTheDocument();
  });

  it("explains what stale means, and that it recovers on its own", async () => {
    stubHealth({ connected: false, lastSyncAgeSeconds: 942 });

    render(<ConnectionStatus />, { wrapper: createWrapper(true, Date.now()) });

    await waitFor(() => {
      expect(screen.getByText("Stale")).toBeInTheDocument();
    });

    expect(screen.getByRole("status")).toHaveAttribute(
      "title",
      expect.stringContaining("cannot reach Docker"),
    );
  });

  it("prefers 'Reconnecting' when the browser itself has lost the server", async () => {
    stubHealth({ connected: false, lastSyncAgeSeconds: 10 });

    render(<ConnectionStatus />, { wrapper: createWrapper(false, null) });

    await waitFor(() => {
      expect(screen.getByText("Reconnecting")).toBeInTheDocument();
    });

    expect(screen.queryByText("Stale")).not.toBeInTheDocument();
  });

  it("shows unknown against a server that reports no watcher at all", async () => {
    stubHealth(null);

    render(<ConnectionStatus />, { wrapper: createWrapper(true, null) });

    await waitFor(() => {
      expect(screen.getByText("Unknown")).toBeInTheDocument();
    });
  });

  it("reports a failed resync instead of swallowing it", async () => {
    const timeout = vi.spyOn(AbortSignal, "timeout");
    vi.stubGlobal(
      "fetch",
      vi.fn((url: string) =>
        Promise.resolve(
          url.endsWith("/-/resync")
            ? new Response(
                JSON.stringify({
                  type: "about:blank",
                  title: "Gateway Timeout",
                  status: 504,
                  detail: "listing tasks: context deadline exceeded",
                }),
                { status: 504, headers: { "Content-Type": "application/problem+json" } },
              )
            : new Response("{}", { headers: { "Content-Type": "application/json" } }),
        ),
      ),
    );

    render(<ConnectionStatus />, { wrapper: createWrapper(true, null) });
    await userEvent.click(screen.getByRole("button", { name: "Resync from Docker" }));

    await waitFor(() => {
      expect(toast.error).toHaveBeenCalledWith("listing tasks: context deadline exceeded");
    });
    expect(timeout).toHaveBeenCalledWith(
      expect.toSatisfy((milliseconds: number) => milliseconds > 240_000),
    );
  });
});

it("distinguishes unverified and stale lists while events are live", async () => {
  stubHealth({
    connected: true,
    resources: {
      tasks: { state: "unknown" },
      services: { state: "stale" },
      nodes: { state: "fresh" },
    },
  });
  render(
    <>
      <ConnectionStatus />
      <ResourceSyncWarning />
    </>,
    { wrapper: createWrapper(true, null) },
  );
  expect(await screen.findByText("Partial")).toBeInTheDocument();
  expect(screen.getByText(/Unverified lists \(tasks\)/)).toBeInTheDocument();
  expect(screen.getByText(/Last known data \(services\)/)).toBeInTheDocument();
  expect(screen.queryByText("Live")).toBeNull();
});

it.each([new Response("", { status: 503 }), new Response('{"watcher":{"connected":"yes"}}')])(
  "retains the last verification on poll errors",
  async (response) => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    client.setQueryData(
      ["cluster-freshness"],
      { connected: true },
      { updatedAt: Date.now() - 120_000 },
    );
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(response));
    render(
      <QueryClientProvider client={client}>
        <ConnectionProvider value={{ connected: true, lastEventAt: null }}>
          <ConnectionStatus />
        </ConnectionProvider>
      </QueryClientProvider>,
    );
    await waitFor(() => expect(client.getQueryState(["cluster-freshness"])?.status).toBe("error"));
    expect(screen.getByText("Unknown")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveAttribute(
      "title",
      expect.stringContaining("last checked"),
    );
  },
);
