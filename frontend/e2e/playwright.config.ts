import { defineConfig } from "@playwright/test";

// Browser E2E against the local harness (`go test -tags e2e ./test/e2e`):
// the harness serves the built SPA and the real backend over an embedded
// NATS with a deterministic, time-varying workload, and passes its base
// URL via CHESHMHAYASH_E2E_BASE_URL. Uses the system Chrome — no browser
// download.
export default defineConfig({
  testDir: ".",
  timeout: 30_000,
  retries: 0,
  workers: 1,
  reporter: [["list"]],
  use: {
    baseURL: process.env.CHESHMHAYASH_E2E_BASE_URL ?? "http://127.0.0.1:18080",
    channel: "chrome",
    viewport: { width: 1280, height: 800 },
  },
});
