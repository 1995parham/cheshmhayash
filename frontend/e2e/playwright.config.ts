import { defineConfig } from "@playwright/test";

// Browser E2E against the local harness (`go test -tags e2e ./test/e2e`):
// the harness serves the built SPA and the real backend over an embedded
// NATS with a deterministic, time-varying workload, and passes its base
// URL via CHESHMHAYASH_E2E_BASE_URL. Uses the system Chrome — no browser
// download. A failed test keeps its trace in e2e/test-results; on CI an
// HTML report is also written to e2e/playwright-report (CI uploads both).
export default defineConfig({
  testDir: ".",
  timeout: 30_000,
  retries: 0,
  workers: 1,
  outputDir: "test-results",
  reporter: process.env.CI
    ? [["list"], ["html", { open: "never", outputFolder: "playwright-report" }]]
    : [["list"]],
  use: {
    baseURL: process.env.CHESHMHAYASH_E2E_BASE_URL ?? "http://127.0.0.1:18080",
    channel: "chrome",
    trace: "retain-on-failure",
    viewport: { width: 1280, height: 800 },
  },
});
