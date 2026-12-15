import { test, expect, detailId, hasHistory, navigateToFirst, clickRow } from "./fixtures";

test.describe("Node List (/nodes)", () => {
  test("renders table with expected columns", async ({ page }) => {
    await page.goto("/nodes");

    const table = page.getByRole("grid");
    await expect(table).toBeVisible({ timeout: 10_000 });

    const header = page.getByRole("row").first();
    await expect(header.getByText("Hostname")).toBeVisible();
    await expect(header.getByText("Role")).toBeVisible();
    await expect(header.getByText("Availability")).toBeVisible();
    await expect(header.getByText("Status")).toBeVisible();
  });

  test("renders at least one node row", async ({ page }) => {
    await page.goto("/nodes");

    await expect(page.locator("table tbody tr").first()).toBeVisible({ timeout: 10_000 });
  });

  test("row click navigates to node detail", async ({ page }) => {
    await page.goto("/nodes");

    await expect(page.locator("table tbody tr").first()).toBeVisible({ timeout: 10_000 });

    await clickRow(page.locator("table tbody tr").first());
    await expect(page).toHaveURL(/\/nodes\/.+/);
  });

  test("search filters nodes", async ({ page }) => {
    await page.goto("/nodes");

    await expect(page.locator("table tbody tr").first()).toBeVisible({ timeout: 10_000 });

    // Read the first row's hostname to use as a search term
    const firstCell = page.locator("table tbody tr td").first();
    await expect(firstCell).toHaveText(/\S/);
    const firstHostname = await firstCell.innerText();
    const searchInput = page.getByPlaceholder("Search nodes…");
    await searchInput.fill(firstHostname);

    // Row with that hostname should remain visible
    await expect(page.getByRole("gridcell", { name: firstHostname, exact: true })).toBeVisible({
      timeout: 5_000,
    });

    // Searching for something that won't match should show empty state
    await searchInput.fill("zzznomatch");
    await expect(page.getByText(/No nodes match your search/)).toBeVisible({ timeout: 5_000 });
  });

  test("clicking column header adds sort param to URL", async ({ page }) => {
    await page.goto("/nodes");

    await expect(page.locator("table tbody tr").first()).toBeVisible({ timeout: 10_000 });

    await page.getByRole("columnheader", { name: /Role/ }).click();
    await expect(page).toHaveURL(/[?&]sort=/);
  });
});

test.describe("Node Detail (/nodes/:id)", () => {
  test.beforeEach(async ({ page }) => {
    await navigateToFirst(page, "/nodes", /\/nodes\/.+/);
  });

  test("shows role, availability, and status metadata", async ({ page }) => {
    // The MetadataGrid contains InfoCard/RoleEditor/StatusCard/AvailabilityEditor items.
    // These render labelled values — look for the label text.
    await expect(page.getByText("Role")).toBeVisible({ timeout: 10_000 });
    await expect(page.getByText("Availability")).toBeVisible();
    await expect(page.getByText("Status")).toBeVisible();
  });

  test("tasks table renders", async ({ page }) => {
    // TasksTable uses CollapsibleSection which renders the title as a <button>
    await expect(page.getByRole("button", { name: /^Tasks$/i })).toBeVisible({ timeout: 10_000 });
  });

  test("activity section renders when history exists", async ({ page, request, baseURL }) => {
    // ActivitySection returns null for an empty feed, fetched after mount —
    // so absence right now means "not loaded yet" as readily as "no history".
    await expect(page.getByRole("button", { name: /^Tasks$/i })).toBeVisible({ timeout: 10_000 });

    const present = await hasHistory(request, baseURL, detailId(page));
    test.skip(!present, "No activity history recorded for this node");

    await expect(page.getByRole("button", { name: /Recent Activity/i })).toBeVisible({
      timeout: 10_000,
    });
  });

  test("labels section renders", async ({ page }) => {
    // KeyValueEditor uses CollapsibleSection with the provided title "Labels"
    await expect(page.getByRole("button", { name: /^Labels$/i })).toBeVisible({
      timeout: 10_000,
    });
  });

  test("remove button is present", async ({ page }) => {
    // NodeActions renders a Remove button (may be disabled if node is not down)
    await expect(page.getByRole("button", { name: /Remove/i })).toBeVisible({ timeout: 10_000 });
  });

  test("per-stack resource usage charts render when cAdvisor is available", async ({
    page,
    monitoring,
  }) => {
    test.skip(!monitoring?.cadvisor, "cAdvisor not available");

    // A section header in this app is a disclosure button, not a heading —
    // every other section spec in this suite addresses one the same way. This
    // case asserted a heading and never ran to find out, because without a
    // Prometheus reporting cAdvisor targets it always skipped.
    const section = page.getByRole("button", { name: /^Resource Usage by Stack$/i });

    await expect(section).toBeVisible({ timeout: 15_000 });
    await expect(section).toHaveAttribute("aria-expanded", "true");

    // Open, and drawing: the panel renders a chart per metric rather than an
    // empty section with a header.
    await expect(page.locator("canvas")).not.toHaveCount(0, { timeout: 15_000 });
  });
});
