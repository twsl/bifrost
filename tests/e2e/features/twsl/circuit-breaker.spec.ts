import type { APIRequestContext, Locator, Page } from "@playwright/test";
import { expect, test } from "../../core/fixtures/base.fixture";

/** A signal as GET /api/circuit-breaker/policies returns it. */
type CircuitBreakerSignal = { source: string; header_name?: string };
type CircuitBreakerPolicy = {
	name: string;
	fallback_provider?: string;
	fallback_model?: string;
	condition: { operator: string; signals: CircuitBreakerSignal[] };
};

const createdNames: string[] = [];

function uniqueName(prefix: string): string {
	const name = `${prefix}-${Date.now()}`;
	createdNames.push(name);
	return name;
}

async function listPolicies(request: APIRequestContext): Promise<CircuitBreakerPolicy[]> {
	const response = await request.get("/api/circuit-breaker/policies");
	expect(response.status(), await response.text()).toBe(200);
	const body: { policies: CircuitBreakerPolicy[] } = await response.json();
	return body.policies;
}

/** Drags one grip handle onto another, then releases the pointer so the drag overlay is removed. */
async function dragHandleOnto(page: Page, source: Locator, target: Locator): Promise<void> {
	await source.dragTo(target);
	await page.mouse.up();
	await page.evaluate(() => {
		window.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerId: 1 }));
		document.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerId: 1 }));
	});
}

test.describe("Circuit breaker", () => {
	test.afterEach(async ({ request }) => {
		for (const name of createdNames.splice(0)) {
			const response = await request.delete(`/api/circuit-breaker/policies/${encodeURIComponent(name)}`);
			// 404 means the test already deleted it.
			expect([200, 404], await response.text()).toContain(response.status());
		}
	});

	test("reorders signals by dragging the grip in the policy sheet", async ({ page, request }) => {
		const name = uniqueName("cb");
		const created = await request.post("/api/circuit-breaker/policies", {
			data: {
				name,
				enabled: true,
				primary_provider: "openai",
				primary_model: "gpt-4o",
				primary_key_ids: [],
				fallback_provider: "openai",
				fallback_model: "gpt-4o-mini",
				condition: {
					operator: "OR",
					signals: [
						{ source: "response_header", header_name: "X-First" },
						{ source: "response_header", header_name: "X-Second" },
					],
				},
				default_cooldown: "30s",
			},
		});
		expect(created.status(), await created.text()).toBe(200);

		await page.goto("/workspace/circuit-breaker");
		await expect(page.getByTestId(`circuit-breaker-row-${name}`)).toBeVisible();
		await page.getByTestId(`circuit-breaker-actions-${name}`).click();
		await page.getByTestId(`circuit-breaker-edit-${name}`).click();
		await expect(page.getByTestId("circuit-breaker-sheet-content")).toBeVisible();

		await expect(page.getByTestId("circuit-breaker-signal-0-header-input")).toHaveValue("X-First");
		await expect(page.getByTestId("circuit-breaker-signal-1-header-input")).toHaveValue("X-Second");
		await dragHandleOnto(page, page.getByTestId("circuit-breaker-signal-0-handle"), page.getByTestId("circuit-breaker-signal-1-handle"));

		await expect(page.getByTestId("circuit-breaker-signal-0").getByTestId("circuit-breaker-signal-0-header-input")).toHaveValue("X-Second");
		await expect(page.getByTestId("circuit-breaker-signal-1").getByTestId("circuit-breaker-signal-1-header-input")).toHaveValue("X-First");

		await page.getByTestId("circuit-breaker-save-btn").click();
		await expect(page.getByTestId("circuit-breaker-sheet-content")).toHaveCount(0);

		const saved = (await listPolicies(request)).find((policy) => policy.name === name);
		expect(saved?.condition.signals.map((signal) => signal.header_name)).toEqual(["X-Second", "X-First"]);
	});

	test("accepts a policy with no fallback route for virtual provider advancement", async ({ page, request }) => {
		const name = uniqueName("cb");
		const created = await request.post("/api/circuit-breaker/policies", {
			data: {
				name,
				enabled: true,
				primary_provider: "openai",
				primary_model: "gpt-4o",
				primary_key_ids: [],
				condition: {
					operator: "OR",
					signals: [{ source: "response_status", status_code: 429 }],
				},
				default_cooldown: "30s",
			},
		});
		expect(created.status(), await created.text()).toBe(200);

		const saved = (await listPolicies(request)).find((policy) => policy.name === name);
		expect(saved?.fallback_provider ?? "").toBe("");
		expect(saved?.fallback_model ?? "").toBe("");

		await page.goto("/workspace/circuit-breaker");
		await expect(page.getByTestId(`circuit-breaker-row-${name}`)).toContainText("—");

		const partial = await request.post("/api/circuit-breaker/policies", {
			data: {
				name: uniqueName("cb"),
				enabled: true,
				primary_provider: "openai",
				primary_model: "gpt-4o",
				primary_key_ids: [],
				fallback_provider: "openai",
				condition: {
					operator: "OR",
					signals: [{ source: "response_status", status_code: 429 }],
				},
				default_cooldown: "30s",
			},
		});
		expect(partial.status(), await partial.text()).toBe(400);
	});
});
