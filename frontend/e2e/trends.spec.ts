import { expect, test } from "@playwright/test";

// Trend (overview history) tests against the harness workload: "billing"
// consumes nothing (backlog grows fastest), "slow" consumes partially,
// "draining" keeps up. Charts, coverage and the documented limitations
// must render with real backend data.

test("trends tab shows growing backlogs and detail charts", async ({ page }) => {
  await page.goto("/#trends");
  await page.getByRole("button", { name: "Trends" }).click();

  // Coverage banner: window, sample counts (never false zeros) and the
  // observed span. The harness records continuously, so the counts are
  // positive numbers.
  await expect(page.getByText("minute window")).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText(/\d+\/\d+ samples/)).toBeVisible();

  // Top table ranks the harness consumers by backlog growth.
  await expect(page.getByText("→ billing").first()).toBeVisible({ timeout: 30_000 });
  await expect(page.getByText("→ slow").first()).toBeVisible();
  await expect(page.getByText(/\+\d+\.\d+\/min/).first()).toBeVisible();

  // The detail chart shows both dimensions, distinguished by more than
  // color (legend + dash pattern), and carries an accessible fallback.
  await expect(page.getByText("pending vs ack-pending")).toBeVisible();
  const chart = page.locator("svg[role=img]").first();
  await expect(chart).toBeVisible();
  await expect(chart).toHaveAttribute("aria-label", /pending/);

  const dataSummary = page.getByText("data table").first();
  await dataSummary.click();
  await expect(page.getByRole("table").last()).toBeVisible();

  // Counts are non-negative integers like the real NATS counters — never
  // fractional or negative (a regression that once drew empty charts).
  for (const col of [4, 5]) {
    const cells = await page
      .locator(`table.trend-table tbody td:nth-child(${col})`)
      .allInnerTexts();
    for (const c of cells) expect(c).toMatch(/^\d+$/);
  }
  const legend = (await page.locator(".linechart-legend").innerText()).replace(/\s+/g, " ");
  expect(legend).toMatch(/pending \d+/);
  expect(legend).not.toMatch(/ -\d/);

  // Each line is labelled with its start value on the chart and
  // "start → now" in the legend.
  const ticks = await page
    .locator(".linechart-svg text.chart-tick")
    .evaluateAll((els) => els.map((e) => e.textContent ?? ""));
  expect(ticks.filter((t) => /^\d+$/.test(t)).length).toBeGreaterThanOrEqual(4);
  expect(legend).toMatch(/pending \d+ → \d+/);

  // Clicking "detail" on another row brings the panel into view.
  await page
    .locator("table.trend-table tbody tr")
    .nth(1)
    .getByRole("button", { name: "detail" })
    .click();
  await page.waitForTimeout(600);
  const box = await page.locator(".trend-detail").boundingBox();
  expect(box).not.toBeNull();
  if (box) expect(box.y).toBeLessThan(700);
});

test("trends keeps cluster context and documents traffic limits", async ({ page }) => {
  await page.goto("/#trends");
  await page.getByRole("button", { name: "Trends" }).click();

  // Cluster context stays visible in the coverage banner.
  await expect(page.getByText("e2e · 15-minute window")).toBeVisible({ timeout: 20_000 });

  // Server activity section documents that NATS traffic rates and
  // active connections are not available from overview snapshots.
  await expect(page.getByRole("heading", { name: "Server activity" })).toBeVisible();
  await expect(page.getByText("not in overview snapshots").first()).toBeVisible();
  await expect(
    page.getByText(/not part of the \$SYS\.REQ\.SERVER\.PING\.JSZ overview snapshot/),
  ).toBeVisible();
});

test("stream storage trend renders after picking a stream", async ({ page }) => {
  await page.goto("/#trends");
  await page.getByRole("button", { name: "Trends" }).click();
  await expect(page.getByText("minute window")).toBeVisible({ timeout: 20_000 });

  const picker = page.locator("main select").first();
  await picker.selectOption({ index: 1 });
  await expect(page.getByText(/— storage/)).toBeVisible({ timeout: 15_000 });
});

test("loading shows placeholders instead of zeros", async ({ page }) => {
  // Intercept the history endpoint with a slow response: the view must
  // show a loading state ("…") and no numeric zeros while waiting.
  await page.route("**/api/jsm/clusters/*/history", async (route) => {
    await new Promise((r) => setTimeout(r, 1500));
    await route.continue();
  });
  await page.goto("/#trends");
  await page.getByRole("button", { name: "Trends" }).click();
  await expect(page.getByText("collecting trend data…")).toBeVisible();
  await expect(page.getByText("Fastest-growing pending backlogs")).not.toBeVisible();
});
