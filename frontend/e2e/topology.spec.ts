import { expect, test } from "@playwright/test";

// Topology selection tests: clicking a stream highlights its leader and
// replicas; clicking a server highlights the streams that depend on it.
// The hint bar states the selection in text (accessible), and selection
// persists after the mouse leaves (unlike hover).

test("selecting a stream names its leader and replicas", async ({ page }) => {
  await page.goto("/#topology");
  await page.getByRole("button", { name: "Topology" }).click();
  await expect(page.locator("table.topology-matrix").first()).toBeVisible({ timeout: 15_000 });

  // The stream raft-group row label (…/orders from the workload).
  await page.getByRole("button", { name: /\/orders$/ }).first().click();

  const hint = page.locator(".topo-selection");
  await expect(hint).toContainText("selected");
  await expect(hint).toContainText("orders");
  await expect(hint).toContainText("leader");
  await expect(hint).toContainText("replicas");

  // The row is marked selected in the matrix.
  await expect(page.locator("tr.row-sel")).toHaveCount(1);
});

test("selecting a server highlights dependent streams and can be cleared", async ({
  page,
}) => {
  await page.goto("/#topology");
  await page.getByRole("button", { name: "Topology" }).click();
  await expect(page.locator("table.topology-matrix").first()).toBeVisible({ timeout: 15_000 });

  // Click a server column header in the heatmap.
  await page.locator("th.server-col button").first().click();
  const hint = page.locator(".topo-selection");
  await expect(hint).toContainText("selected server");
  await expect(hint).toContainText("depend on it");

  await hint.getByRole("button", { name: "clear" }).click();
  await expect(page.locator(".topo-selection")).toHaveCount(0);
  await expect(page.locator("tr.row-sel")).toHaveCount(0);
});

test("graph server nodes are clickable buttons", async ({ page }) => {
  await page.goto("/#topology");
  await page.getByRole("button", { name: "Topology" }).click();
  const node = page.locator('svg g[role=button][aria-label^="server"]').first();
  await expect(node).toBeVisible({ timeout: 15_000 });
  await node.click();
  // A persistent selection shows in the hint bar (not only hover).
  await expect(page.locator(".topo-selection")).toContainText("selected server");
});
