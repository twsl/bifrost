import { expect, test } from "../../core/fixtures/base.fixture";
import type { ProvidersPage } from "../providers/pages/providers.page";

// The subscription sign-in runs at the gateway's auth-providers endpoints; the
// provider OAuth flows themselves need a person approving in a browser, so the
// endpoints are mocked. These cases pin the form side: the Claude link and
// paste field, the Codex user code and polling, and that completing sign-in
// saves a provider key whose value references the account instead of a token.
test.describe("Subscription sign in for provider keys", () => {
  test.describe.configure({ mode: "serial" });

  const createdKeys: string[] = [];
  const addedProviders = new Set<string>();

  test.afterEach(async ({ providersPage }) => {
    for (const keyName of [...createdKeys]) {
      try {
        if (await providersPage.keyExists(keyName, 2000)) {
          await providersPage.deleteKey(keyName);
        }
      } catch (error) {
        console.error(
          `[CLEANUP ERROR] Failed to delete provider key ${keyName}: ${error instanceof Error ? error.message : String(error)}`,
        );
      }
    }
    createdKeys.length = 0;
  });

  test.afterAll(async ({ request }) => {
    for (const provider of addedProviders) {
      await request.delete(`/api/providers/${provider}`);
    }
  });

  async function ensureProvider(providersPage: ProvidersPage, name: string) {
    await providersPage.goto();
    if (!(await providersPage.providerExists(name))) {
      await providersPage.addKnownProviderFromDropdown(name);
      addedProviders.add(name);
    }
    await providersPage.selectProvider(name);
  }

  test("claude paste flow creates a key referencing the signed-in account", async ({ page, providersPage, request }) => {
    await page.route("**/api/auth-providers/claude/sign-in/complete", async (route) => {
      await route.fulfill({
        json: {
          id: "acct-e2e-claude",
          kind: "claude",
          provider: "anthropic",
          name: "claude-user@example.com",
          email: "claude-user@example.com",
          expires_at: "2026-01-01T00:00:00Z",
          enabled: true,
          status: "ready",
        },
      });
    });
    await page.route("**/api/auth-providers/claude/sign-in", async (route) => {
      await route.fulfill({
        json: {
          kind: "claude",
          provider: "anthropic",
          flow: "code",
          state: "state-e2e",
          authorize_url: "https://claude.ai/oauth/authorize?state=state-e2e",
        },
      });
    });
    await page.route("**/api/auth-providers/claude/accounts", async (route) => {
      await route.fulfill({
        json: {
          accounts: [
            {
              id: "acct-e2e-claude",
              kind: "claude",
              provider: "anthropic",
              name: "claude-user@example.com",
              email: "claude-user@example.com",
              expires_at: "2026-01-01T00:00:00Z",
              enabled: true,
              status: "ready",
            },
          ],
          count: 1,
        },
      });
    });

    await ensureProvider(providersPage, "anthropic");
    await providersPage.dismissToasts();
    await providersPage.addKeyBtn.click();
    await expect(providersPage.keyForm).toBeVisible();

    await page.getByTestId("subscription-sign-in-button").click();
    await expect(page.getByTestId("subscription-sign-in-authorize-link")).toHaveAttribute(
      "href",
      "https://claude.ai/oauth/authorize?state=state-e2e",
    );
    await expect(page.getByTestId("subscription-sign-in-authorize-link")).toContainText("the sign-in page");
    await page.getByTestId("subscription-code-input").fill("code-e2e#state-e2e");
    await page.getByTestId("subscription-complete-button").click();

    await expect(page.getByTestId("subscription-sign-in-status")).toContainText("claude-user@example.com", {
      timeout: 10000,
    });
    await expect(page.getByLabel("Name")).toHaveValue("claude-user@example.com");
    createdKeys.push("claude-user@example.com");

    await providersPage.keySaveBtn.click();
    await providersPage.waitForSuccessToast();
    await expect(providersPage.keyForm).not.toBeVisible({ timeout: 5000 });

    const response = await request.get("/api/providers/anthropic/keys");
    expect(response.ok(), await response.text()).toBeTruthy();
    const body = await response.json();
    const saved = (body.keys as Array<{ name: string; value?: { value?: string } }>).find(
      (k) => k.name === "claude-user@example.com",
    );
    expect(saved?.value?.value, "the saved key must reference the account, not carry a token").toBe(
      "twsl-auth:acct-e2e-claude",
    );
  });

  test("codex authorization-code flow creates a key referencing the signed-in account", async ({ page, providersPage, request }) => {
    await page.route("**/api/auth-providers/codex/sign-in/complete", async (route) => {
      await route.fulfill({
        json: {
          id: "acct-e2e-codex",
          kind: "codex",
          provider: "openai",
          name: "codex-user@example.com",
          email: "codex-user@example.com",
          expires_at: "2026-01-01T00:00:00Z",
          enabled: true,
          status: "ready",
        },
      });
    });
    await page.route("**/api/auth-providers/codex/sign-in", async (route) => {
      await route.fulfill({
        json: {
          kind: "codex",
          provider: "openai",
          flow: "code",
          state: "state-e2e-codex",
          authorize_url: "https://auth.openai.com/oauth/authorize?state=state-e2e-codex",
        },
      });
    });
    await page.route("**/api/auth-providers/codex/accounts", async (route) => {
      await route.fulfill({
        json: {
          accounts: [
            {
              id: "acct-e2e-codex",
              kind: "codex",
              provider: "openai",
              name: "codex-user@example.com",
              email: "codex-user@example.com",
              expires_at: "2026-01-01T00:00:00Z",
              enabled: true,
              status: "ready",
            },
          ],
          count: 1,
        },
      });
    });

    await ensureProvider(providersPage, "openai");
    await providersPage.dismissToasts();
    await providersPage.addKeyBtn.click();
    await expect(providersPage.keyForm).toBeVisible();

    await page.getByTestId("subscription-sign-in-button").click();
    await expect(page.getByTestId("subscription-sign-in-authorize-link")).toHaveAttribute(
      "href",
      "https://auth.openai.com/oauth/authorize?state=state-e2e-codex",
    );
    await expect(page.getByTestId("subscription-sign-in-authorize-link")).toContainText("the sign-in page");
    // Pasting the whole callback URL from the address bar must work too.
    await page
      .getByTestId("subscription-code-input")
      .fill("http://localhost:1455/auth/callback?code=code-e2e&state=state-e2e-codex");
    await page.getByTestId("subscription-complete-button").click();
    await expect(page.getByTestId("subscription-sign-in-status")).toContainText("codex-user@example.com", {
      timeout: 10000,
    });
    await expect(page.getByLabel("Name")).toHaveValue("codex-user@example.com");
    createdKeys.push("codex-user@example.com");

    await providersPage.keySaveBtn.click();
    await providersPage.waitForSuccessToast();
    await expect(providersPage.keyForm).not.toBeVisible({ timeout: 5000 });

    const response = await request.get("/api/providers/openai/keys");
    expect(response.ok(), await response.text()).toBeTruthy();
    const body = await response.json();
    const saved = (body.keys as Array<{ name: string; value?: { value?: string } }>).find(
      (k) => k.name === "codex-user@example.com",
    );
    expect(saved?.value?.value, "the saved key must reference the account, not carry a token").toBe(
      "twsl-auth:acct-e2e-codex",
    );
  });
});
