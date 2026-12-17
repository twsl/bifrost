import { expect, test } from "../../core/fixtures/base.fixture";
import { createProviderKeyData } from "../providers/providers.data";

test("lists every key with its budget state and refreshes usage in the Budgets tab", async ({
  page,
  providersPage,
}) => {
  const keyData = createProviderKeyData({
    name: `Usage-Budget-Key-${Date.now()}`,
    value: "sk-test-usage-budget-key",
  });
  await providersPage.goto();
  await providersPage.selectProvider("openai");
  await providersPage.addKey(keyData);

  try {
    let enabled = false;
    let providerEnabled = true;
    let used = 1;
    let keyId = "";
    const status = () => ({
      provider: "openai",
      available: true,
      editable: true,
      supported: true,
      provider_enabled: providerEnabled,
      enabled,
      mode: "prepaid",
      snapshot: {
        source: "generic",
        fetched_at: "2026-01-01T00:00:00Z",
        windows: [
          {
            name: "requests",
            used,
            limit: 5,
            unit: "requests",
            status: "",
            reset_at: "0001-01-01T00:00:00Z",
          },
        ],
      },
    });
    await page.route(/\/api\/provider-usage-budgets(?:\/[^?]+)?(?:\?.*)?$/, async (route) => {
      const url = new URL(route.request().url());
      if (url.pathname.endsWith("/provider-usage-budgets")) {
        await route.fulfill({
          json: [
            ...(enabled ? [{ ...status(), key_id: keyId, key_name: keyData.name }] : []),
            {
              ...status(),
              enabled: false,
              mode: "",
              snapshot: undefined,
              key_id: "unbudgeted-key",
              key_name: "Unbudgeted Key",
            },
          ],
        });
        return;
      }
      if (route.request().method() === "POST" && url.pathname.endsWith("/refresh")) {
        used = 3;
      } else if (route.request().method() === "PUT") {
        if (url.pathname.includes("/providers/")) {
          providerEnabled = route.request().postDataJSON().enabled;
        } else {
          enabled = route.request().postDataJSON().enabled;
          keyId = url.pathname.split("/").at(-1)!;
        }
      } else if (route.request().method() === "DELETE") {
        enabled = false;
      }
      if (url.pathname.includes("/providers/")) {
        await route.fulfill({
          json: {
            provider: "openai",
            supported: true,
            available: true,
            editable: true,
            enabled: providerEnabled,
          },
        });
        return;
      }
      await route.fulfill({ json: status() });
    });

    await providersPage.openKeyEditor(keyData.name);
    const toggle = page.getByTestId("apikey-usage-budget-switch");
    await expect(toggle).not.toBeChecked();
    await toggle.click();
    await page.getByTestId("key-save-btn").click();
    await expect(providersPage.keyForm).not.toBeVisible();
    expect(enabled).toBe(true);

    const budgetsResponse = page.waitForResponse(
      (response) => new URL(response.url()).pathname === "/api/provider-usage-budgets",
    );
    await page.getByRole("button", { name: /Edit Provider Config/i }).click();
    await budgetsResponse;
    await page.getByTestId("provider-tab-budgets").click();
    const budgets = page.getByTestId("registered-provider-budgets");
    await expect(budgets).toContainText(keyData.name);
    await expect(budgets).toContainText("Prepaid");
    await expect(budgets).toContainText("Unbudgeted Key");
    await expect(budgets).toContainText("Not enabled");
    await expect(budgets).toContainText("1 / 5 requests");
    used = 2;
    await expect(budgets).toContainText("2 / 5 requests");
    await page.keyboard.press("Escape");

    await page.route("**/api/governance/model-configs*", (route) =>
      route.fulfill({ json: { model_configs: [], total_count: 0 } }),
    );
    await page.goto("/workspace/model-limits");
    // Automatic budgets are rows in the limits table under the toolbar, not a
    // section above it: the controls stay on top and no empty state renders.
    await expect(page.getByTestId("model-limits-search-input")).toBeVisible();
    await expect(
      page.getByTestId("model-limits-table").getByTestId("auto-budget-row").filter({ hasText: keyData.name }),
    ).toBeVisible();
    await expect(page.getByTestId("model-limits-button-create")).toHaveCount(1);
    const automaticBudget = page.getByTestId("auto-budget-row").filter({ hasText: keyData.name });
    // The model cell carries the one model name a wildcard limit shows; the
    // automatic origin is not repeated as a badge next to it.
    await expect(automaticBudget).toContainText("All Models");
    await expect(automaticBudget).not.toContainText("Automatic");
    await expect(automaticBudget).toContainText("2 / 5 requests");
    await expect(automaticBudget.getByTestId("auto-budget-resets-cell")).toBeVisible();
    await page.getByTestId("model-limits-search-input").fill("no-such-key");
    await expect(automaticBudget).toHaveCount(0);
    await page.getByTestId("model-limits-search-input").fill(keyData.name);
    await expect(automaticBudget).toBeVisible();
    await page.getByTestId("model-limits-search-input").fill("");
    // Actions live behind the overflow menu, like a regular model limit: the
    // delete item is not in the row until the menu opens, and Refresh fetches
    // the provider usage on demand.
    await expect(automaticBudget.getByTestId("auto-budget-delete-btn")).toHaveCount(0);
    await automaticBudget.getByTestId(/auto-budget-button-actions/).click();
    await automaticBudget.getByTestId("auto-budget-refresh-btn").click();
    await expect(automaticBudget).toContainText("3 / 5 requests");
    await automaticBudget.getByTestId(/auto-budget-button-actions/).click();
    await automaticBudget.getByTestId("auto-budget-delete-btn").click();
    await page.getByTestId("auto-budget-delete-confirm").click();
    await expect(automaticBudget).toHaveCount(0);
    expect(enabled).toBe(false);

    await providersPage.goto();
    await providersPage.selectProvider("openai");
    await providersPage.openKeyEditor(keyData.name);
    await expect(page.getByTestId("apikey-usage-budget-switch")).not.toBeChecked();
    await page.getByTestId("key-cancel-btn").click();
    await expect(providersPage.keyForm).not.toBeVisible();
  } finally {
    if (await providersPage.keyForm.isVisible()) {
      await page.getByTestId("key-cancel-btn").click();
      await expect(providersPage.keyForm).not.toBeVisible();
    }
    await providersPage.deleteKey(keyData.name);
  }
});
