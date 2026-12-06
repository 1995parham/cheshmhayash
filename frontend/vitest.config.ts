import { defineConfig } from "vitest/config";

// Unit tests for the pure frontend code (api.ts helpers, fmt.ts). They run
// in Node with no DOM; the Playwright specs in e2e/ are not unit tests and
// stay out of this run.
export default defineConfig({
  test: {
    include: ["src/**/*.test.ts"],
    environment: "node",
  },
});
