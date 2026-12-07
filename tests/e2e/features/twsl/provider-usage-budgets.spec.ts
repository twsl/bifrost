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
    let used = 1;
    let keyId = "";
    const status = () => ({
      available: true,
      editable: true,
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
    await page.route(
      /\/api\/provider-usage-budgets(?:\/[^?]+)?(?:\?.*)?$/,
      async (route) => {
        const url = new URL(route.request().url());
        if (url.pathname.endsWith("/provider-usage-budgets")) {
          await route.fulfill({
            json: [
              ...(enabled
                ? [{ ...status(), key_id: keyId, key_name: keyData.name }]
                : []),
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
        if (route.request().method() === "PUT") {
          enabled = route.request().postDataJSON().enabled;
          keyId = url.pathname.split("/").at(-1)!;
        }
        await route.fulfill({ json: status() });
      },
    );

    await providersPage.openKeyEditor(keyData.name);
    const toggle = page.getByRole("checkbox", { name: "Usage-synced budget" });
    await expect(toggle).not.toBeChecked();
    await toggle.click();
    await page.getByTestId("key-save-btn").click();
    await expect(providersPage.keyForm).not.toBeVisible();
    expect(enabled).toBe(true);

    const budgetsResponse = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === "/api/provider-usage-budgets",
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
  } finally {
    await providersPage.deleteKey(keyData.name);
  }
});
