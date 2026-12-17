import { expect, test } from "../../core/fixtures/base.fixture";
import { LOGS_RESPONSE, PLUGIN_LOGS_RESPONSE } from "./pluginLogs.data";

test.describe("Plugin Logs", () => {
  test.use({ viewport: { width: 1440, height: 900 } });

  test.beforeEach(async ({ page, pluginLogsPage }) => {
    await page.route((url) => url.pathname === "/api/plugin-logs", async (route) => {
      await route.fulfill({ json: PLUGIN_LOGS_RESPONSE });
    });
    await page.route((url) => url.pathname === "/api/logs", async (route) => {
      if (route.request().method() !== "GET") return route.continue();
      await route.fulfill({ json: LOGS_RESPONSE });
    });
    await pluginLogsPage.goto();
  });

  test("shows captured output grouped by plugin", async ({ page }) => {
    await expect(page.getByTestId("plugin-logs-captured-models-dev-pricing")).toBeVisible();
    await expect(page.getByTestId("plugin-logs-captured-circuit-breaker")).toBeVisible();

    await page.getByTestId("plugin-logs-captured-models-dev-pricing-toggle").click();
    await expect(page.getByTestId("plugin-logs-captured-models-dev-pricing-entry-0")).toContainText(
      "models.dev pricing sync: 1 created, 0 updated, 0 removed",
    );
  });

  test("marks edition plugins as custom and hides built-ins when filtered", async ({ page }) => {
    await expect(page.getByTestId("plugin-logs-captured-circuit-breaker")).toContainText("Custom");

    await page.getByTestId("plugin-logs-custom-only-input").check();
    await expect(page.getByTestId("plugin-logs-captured-circuit-breaker")).toBeVisible();
    await expect(page.getByTestId("plugin-logs-captured-models-dev-pricing")).toHaveCount(0);
  });

  test("filters entries by level and message", async ({ page }) => {
    await page.getByTestId("plugin-logs-page-level-filter-error").click();
    await expect(page.getByTestId("plugin-logs-empty")).toBeVisible();

    await page.getByTestId("plugin-logs-page-level-filter-debug").click();
    await page.getByTestId("plugin-logs-search").fill("circuit open");
    await expect(page.getByTestId("plugin-logs-captured-models-dev-pricing")).toHaveCount(0);
    await expect(page.getByTestId("plugin-logs-captured-circuit-breaker")).toBeVisible();
  });

  test("shows per-request plugin log entries from the log store", async ({ page }) => {
    await expect(page.getByTestId("plugin-logs-requests-governance")).toBeVisible();
    await page.getByTestId("plugin-logs-requests-governance-toggle").click();
    await expect(page.getByTestId("plugin-logs-requests-governance-entry-0")).toContainText(
      "virtual key budget check passed",
    );
  });
});
