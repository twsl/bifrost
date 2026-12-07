import { expect, test } from "../../core/fixtures/base.fixture";

const rule = (model: string, strategy = "ordered") => ({
	model,
	strategy,
	groups: [
		{
			name: "opencode",
			strategy: "ordered",
			weight: 0.9,
			members: [{ provider: "opencode-go", model: "flash", key_name: "sub-1", weight: 1 }],
		},
		{
			name: "deepseek",
			strategy: "weighted",
			weight: 0.1,
			members: [{ provider: "deepseek", model: "deepseek-chat", key_name: "prepaid-1", weight: 1 }],
		},
	],
});

test("defines and edits a virtual provider in the dashboard", async ({ page }) => {
	const rules = [rule("team-flash")];
	await page.route(/\/api\/rotation-groups(?:\/[^?]+)?(?:\?.*)?$/, async (route) => {
		const url = new URL(route.request().url());
		if (route.request().method() === "GET") {
			await route.fulfill({ json: { rules, count: rules.length } });
			return;
		}
		if (route.request().method() === "POST") {
			const created = route.request().postDataJSON() as typeof rules[number];
			rules.push(created);
			await route.fulfill({ json: created });
			return;
		}
		if (route.request().method() === "DELETE") {
			const model = decodeURIComponent(url.pathname.split("/").at(-1)!);
			const index = rules.findIndex((entry) => entry.model === model);
			if (index >= 0) rules.splice(index, 1);
			await route.fulfill({ json: { status: "deleted" } });
			return;
		}
		const model = decodeURIComponent(url.pathname.split("/").at(-1)!);
		const updated = (route.request().postDataJSON() as typeof rules[number]);
		const index = rules.findIndex((entry) => entry.model === model);
		if (index >= 0) rules[index] = { ...updated, model };
		await route.fulfill({ json: rules[index] });
	});

	await page.goto("/workspace/rotation-groups");
	const table = page.getByTestId("rotation-groups-table");
	await expect(table).toBeVisible();
	await expect(page.getByTestId("rotation-groups-row-team-flash")).toContainText("team-flash");
	await expect(page.getByTestId("rotation-groups-row-team-flash")).toContainText("Ordered");
	await expect(page.getByTestId("rotation-groups-row-team-flash")).toContainText("opencode-go / flash · sub-1");
	await expect(page.getByTestId("rotation-related-links")).toContainText("Model Providers");
	await expect(page.getByTestId("rotation-related-links")).toContainText("Budgets & Limits");
	await expect(page.getByTestId("rotation-related-links")).toContainText("Routing Rules");
	await expect(page.getByTestId("rotation-related-links")).toContainText("Circuit Breaker");

	const alias = `virtual-${Date.now()}`;
	await page.getByTestId("create-rotation-group-btn").click();
	await page.getByTestId("rotation-alias-input").fill(alias);
	await page.getByTestId("rotation-group-name-0").fill("opencode");
	await page.getByTestId("rotation-provider-0-0").click();
	await page.getByRole("option", { name: /OpenCode Go/i }).click();
	await page.getByTestId("rotation-model-0-0").click();
	await page.getByRole("option", { name: /flash/i }).first().click();
	await page.getByTestId("rotation-key-0-0").click();
	await page.getByRole("option", { name: "sub-1" }).click();
	await page.getByTestId("rotation-save-btn").click();
	await expect(page.getByTestId(`rotation-groups-row-${alias}`)).toBeVisible();

	await page.getByTestId(`rotation-actions-${alias}`).click();
	await page.getByTestId(`rotation-delete-${alias}`).click();
	await page.getByTestId("rotation-delete-confirm-btn").click();
	await expect(page.getByTestId(`rotation-groups-row-${alias}`)).toHaveCount(0);
});
