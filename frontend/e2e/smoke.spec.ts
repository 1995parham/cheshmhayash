import { expect, test } from "@playwright/test";

// Smoke tests for the shell against the local harness backend (embedded
// NATS + scripted workload, see test/e2e). They pin the basics every
// feature view builds on: the app boots, the cluster context is present,
// and the overview-backed views render real workload data.

test("shell boots with cluster context", async ({ page }) => {
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "cheshmhayash" })).toBeVisible();

  // Cluster picker shows the harness cluster and stays visible — the
  // cluster context is retained across tabs.
  const picker = page.locator("#cluster");
  await expect(picker).toBeVisible();
  await expect(picker.locator("option", { hasText: "e2e" })).toHaveCount(1);

  for (const tab of ["Servers", "JetStream", "Health", "Topology", "Tap"]) {
    await expect(page.getByRole("tab", { name: tab })).toBeVisible();
  }
});

test("tabs follow the ARIA tabs pattern", async ({ page }) => {
  await page.goto("/#servers");
  const servers = page.getByRole("tab", { name: "Servers" });
  await expect(servers).toHaveAttribute("aria-selected", "true");
  await expect(page.getByRole("tabpanel")).toHaveAttribute("aria-labelledby", "tab-servers");

  // Left from the first tab wraps to the last; Right moves on; Home and
  // End jump. Moving selects the tab, focuses it and updates the hash.
  await servers.focus();
  await page.keyboard.press("ArrowLeft");
  const tap = page.getByRole("tab", { name: "Tap" });
  await expect(tap).toHaveAttribute("aria-selected", "true");
  await expect(tap).toBeFocused();
  await expect(page).toHaveURL(/#tap$/);
  await page.keyboard.press("ArrowRight");
  await expect(servers).toBeFocused();
  await page.keyboard.press("ArrowRight");
  await expect(page.getByRole("tab", { name: "Accounts" })).toHaveAttribute(
    "aria-selected",
    "true",
  );
  await page.keyboard.press("End");
  await expect(tap).toBeFocused();
  await page.keyboard.press("Home");
  await expect(servers).toBeFocused();

  // Only the selected tab is in the tab order.
  await expect(page.locator('[role="tab"][tabindex="0"]')).toHaveCount(1);
});

test("jetstream view shows the workload streams", async ({ page }) => {
  await page.goto("/#jetstream");
  await page.getByRole("tab", { name: "JetStream" }).click();
  // orders and audit are created by the harness workload.
  await expect(page.getByText("orders").first()).toBeVisible({ timeout: 15_000 });
  await expect(page.getByText("audit").first()).toBeVisible();
});

test("health and topology views load without errors", async ({ page }) => {
  await page.goto("/#health");
  await page.getByRole("tab", { name: "Health" }).click();
  await expect(page.locator("main")).not.toBeEmpty();

  await page.goto("/#topology");
  await page.getByRole("tab", { name: "Topology" }).click();
  await expect(page.locator("main")).not.toBeEmpty();
});

test("narrow screens do not horizontally scroll", async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 700 });
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "cheshmhayash" })).toBeVisible();
  const overflow = async () =>
    page.evaluate(
      () => document.documentElement.scrollWidth - document.documentElement.clientWidth,
    );
  expect(await overflow()).toBeLessThanOrEqual(1);

  // The new feature views must fit too (tables scroll inside their
  // containers, never the page).
  for (const tab of ["trends", "topology"]) {
    await page.goto(`/#${tab}`);
    await page.waitForTimeout(1200);
    expect(await overflow(), `overflow on #${tab}`).toBeLessThanOrEqual(1);
  }
});

// The server sends a Content-Security-Policy (internal/handler). Every
// view, and the CodeMirror stream editor, must work under it.
test("the content security policy blocks nothing the panel uses", async ({ page }) => {
  await page.addInitScript(() => {
    const seen: string[] = [];
    (window as unknown as { cspViolations: string[] }).cspViolations = seen;
    document.addEventListener("securitypolicyviolation", (e) => {
      seen.push(`${e.violatedDirective} ${e.blockedURI}`);
    });
  });
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "cheshmhayash" })).toBeVisible();
  for (const tab of ["Servers", "Health", "Topology", "Trends", "Tap", "JetStream"]) {
    await page.getByRole("button", { name: tab }).click();
    await page.waitForTimeout(500);
  }
  await page.locator("tr", { hasText: "orders" }).first().click();
  await page.getByRole("button", { name: "Edit" }).click();
  await expect(page.locator(".cm-editor")).toBeVisible();

  const violations = await page.evaluate(
    () => (window as unknown as { cspViolations: string[] }).cspViolations,
  );
  expect(violations).toEqual([]);
});
