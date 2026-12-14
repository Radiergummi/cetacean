import type { HistoryPage } from "../api/client";
import type { HistoryEntry } from "../api/types";
import { MockEventSource, createTestQueryClient, createWrapper } from "../test/mocks";
import History from "./History";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../api/client", async (importOriginal) => {
  const { api, setTagParams } = await importOriginal<typeof import("../api/client")>();

  return {
    setTagParams,
    api: {
      historyPath: api.historyPath,
      historyPage: vi.fn<() => Promise<HistoryPage>>(),
    },
  };
});

vi.mock("../hooks/useClusterAnnotatable", () => ({
  useClusterAnnotatable: () => false,
}));

import { api } from "../api/client";
const mockHistoryPage = vi.mocked(api.historyPage);

const entry = (id: number, type: string, name: string): HistoryEntry => ({
  id,
  kind: "change",
  type,
  name,
  action: "update",
  resourceId: `r${id}`,
  timestamp: "2026-10-10T10:00:00Z",
});

let testQueryClient: QueryClient;

beforeEach(() => {
  testQueryClient = createTestQueryClient();
  vi.stubGlobal("EventSource", MockEventSource);
  mockHistoryPage.mockReset();
});

afterEach(() => {
  vi.restoreAllMocks();
});

function renderPage() {
  render(<History />, { wrapper: createWrapper(testQueryClient) });
}

describe("History", () => {
  it("links to the annotations list", async () => {
    mockHistoryPage.mockResolvedValue({ items: [] });
    renderPage();

    expect(await screen.findByRole("link", { name: "Annotations" })).toHaveAttribute(
      "href",
      "/annotations",
    );
  });

  it("carries its tag filter to the annotations list", async () => {
    mockHistoryPage.mockResolvedValue({ items: [] });
    render(
      <QueryClientProvider client={testQueryClient}>
        <MemoryRouter initialEntries={["/history?kind=change&tag=deploy&tag=web&matchAny=true"]}>
          <History />
        </MemoryRouter>
      </QueryClientProvider>,
    );

    expect(await screen.findByRole("link", { name: "Annotations" })).toHaveAttribute(
      "href",
      "/annotations?tag=deploy&tag=web&matchAny=true",
    );
  });

  it("asks for the most entries one page holds", async () => {
    mockHistoryPage.mockResolvedValue({
      items: [entry(1, "service", "web"), entry(2, "node", "node-1")],
    });
    renderPage();

    expect(await screen.findByText("web")).toBeInTheDocument();
    expect(screen.getByText("node-1")).toBeInTheDocument();
    expect(mockHistoryPage).toHaveBeenCalledWith("/history?limit=200", expect.anything());
  });

  it("lists repeated changes one row each", async () => {
    mockHistoryPage.mockResolvedValue({
      items: [entry(2, "service", "web"), { ...entry(1, "service", "web"), resourceId: "r2" }],
    });
    renderPage();

    expect(await screen.findAllByText("web")).toHaveLength(2);
    expect(screen.queryByRole("button", { name: /changes$/ })).not.toBeInTheDocument();
  });

  it("filters by type on the server", async () => {
    mockHistoryPage.mockResolvedValue({ items: [] });
    renderPage();

    fireEvent.click(await screen.findByRole("button", { name: "Services" }));

    await waitFor(() =>
      expect(mockHistoryPage).toHaveBeenCalledWith(
        "/history?type=service&limit=200",
        expect.anything(),
      ),
    );
  });

  it("searches names on the server, so pages not yet loaded are searched too", async () => {
    mockHistoryPage.mockResolvedValue({ items: [entry(1, "service", "web")] });
    renderPage();

    await screen.findByText("web");
    fireEvent.change(screen.getByRole("combobox", { name: /Search everything shown/ }), {
      target: { value: "db" },
    });

    await waitFor(() =>
      expect(mockHistoryPage).toHaveBeenCalledWith(
        "/history?search=db&limit=200",
        expect.anything(),
      ),
    );
  });

  it("downloads the CSV of what the type and name filters select", async () => {
    mockHistoryPage.mockResolvedValue({ items: [entry(1, "service", "web")] });
    renderPage();

    await screen.findByText("web");
    fireEvent.click(screen.getByRole("button", { name: "Services" }));
    fireEvent.change(screen.getByRole("combobox", { name: /Search everything shown/ }), {
      target: { value: "db" },
    });

    await waitFor(() =>
      expect(screen.getByText("Download CSV").closest("a")).toHaveAttribute(
        "href",
        "/history.csv?type=service&search=db",
      ),
    );
  });

  it("loads older entries by following the next link", async () => {
    const older = "/history?limit=200&before=2";
    mockHistoryPage.mockImplementation(async (path) =>
      path === older
        ? { items: [entry(1, "service", "db")] }
        : { items: [entry(3, "service", "web"), entry(2, "service", "api")], next: older },
    );
    renderPage();

    fireEvent.click(await screen.findByRole("button", { name: "Load older events" }));

    expect(await screen.findByText("db")).toBeInTheDocument();
    expect(screen.getByText("web")).toBeInTheDocument();
    expect(mockHistoryPage).toHaveBeenCalledWith(older, expect.anything());
    expect(screen.queryByRole("button", { name: "Load older events" })).not.toBeInTheDocument();
  });

  it("offers Add annotation when the caller may create one", async () => {
    mockHistoryPage.mockResolvedValue({ items: [entry(1, "service", "web")], annotatable: true });
    renderPage();

    expect(await screen.findByRole("button", { name: "Add annotation" })).toBeInTheDocument();
  });

  it("offers no Add annotation to a caller who may not create one", async () => {
    mockHistoryPage.mockResolvedValue({ items: [entry(1, "service", "web")], annotatable: false });
    renderPage();

    expect(await screen.findByText("web")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add annotation" })).not.toBeInTheDocument();
  });
});
