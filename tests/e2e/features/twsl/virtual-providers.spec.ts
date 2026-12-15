import type { APIRequestContext, Locator, Page } from "@playwright/test";
import { expect, test } from "../../core/fixtures/base.fixture";

/** An entry as GET /api/virtual-providers returns it. */
type VirtualProviderMember = {
	provider: string;
	model: string;
	key_name?: string;
	weight: number;
	deployments?: { [requested: string]: string };
};
type VirtualProviderEntry = {
	id: string;
	type: "model" | "group";
	name?: string;
	weight: number;
	provider?: string;
	model?: string;
	members?: VirtualProviderMember[];
	deployments?: { [requested: string]: string };
	enabled?: boolean;
};
type VirtualProvider = { name: string; strategy: string; blueprint?: string; entries: VirtualProviderEntry[] };

const createdNames: string[] = [];

function uniqueName(prefix: string): string {
	const name = `${prefix}-${Date.now()}`;
	createdNames.push(name);
	return name;
}

async function listVirtualProviders(request: APIRequestContext): Promise<VirtualProvider[]> {
	const response = await request.get("/api/virtual-providers");
	expect(response.status(), await response.text()).toBe(200);
	const body: { providers: VirtualProvider[] } = await response.json();
	return body.providers;
}

async function findVirtualProvider(request: APIRequestContext, name: string): Promise<VirtualProvider | undefined> {
	return (await listVirtualProviders(request)).find((provider) => provider.name === name);
}

/** The detail column's header, shared by virtual and regular provider views. */
async function detailHeaderBox(page: Page, marker: Locator) {
	const header = page.locator('[data-slot="card-header"]').filter({ has: marker });
	await expect(header).toBeVisible();
	const box = await header.boundingBox();
	if (!box) throw new Error("detail header has no bounding box");
	return box;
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

/** Picks the OpenAI model matching a search term for the member row at index in the entry sheet. */
async function selectMember(page: Page, index: number, modelSearch: string): Promise<void> {
	await page.getByTestId(`vp-member-provider-${index}`).click();
	await page.getByRole("option", { name: "OpenAI", exact: true }).click();
	await page.getByTestId(`vp-member-model-${index}`).click();
	await page.getByPlaceholder("Search models").fill(modelSearch);
	await page.getByRole("option", { name: new RegExp(modelSearch) }).first().click();
}

async function createVirtualProviderViaApi(request: APIRequestContext, name: string): Promise<void> {
	const response = await request.post("/api/virtual-providers", {
		data: { name, strategy: "ordered", entries: [] },
	});
	expect(response.status(), await response.text()).toBe(200);
}

test.describe("Virtual providers", () => {
	test.afterEach(async ({ request }) => {
		for (const name of createdNames.splice(0)) {
			const response = await request.delete(`/api/virtual-providers/${encodeURIComponent(name)}`);
			// 404 means the test already deleted it.
			expect([200, 404], await response.text()).toContain(response.status());
		}
	});

	test("registers a virtual provider from the add-provider dropdown", async ({ page }) => {
		const name = uniqueName("team");

		await page.goto("/workspace/providers");
		await page.getByTestId("add-provider-btn").click();
		await page.getByTestId("add-provider-option-virtual").click();
		await expect(page.getByTestId("virtual-provider-add-sheet")).toBeVisible();
		await page.getByTestId("virtual-provider-name-input").fill(name);
		await page.getByTestId("virtual-provider-create-btn").click();

		await expect(page.getByTestId(`virtual-provider-item-${name}`)).toBeVisible();
		await expect(page.getByTestId("virtual-provider-add-btn")).toBeVisible();
		await expect(page.getByTestId("virtual-provider-entries-empty")).toBeVisible();
	});

	test("creates a provider from the auto blueprint", async ({ page, request }) => {
		const name = uniqueName("auto");

		// The proposal endpoint groups catalog models served under the same stripped name.
		const proposal = await request.get("/api/virtual-providers/proposal?blueprint=auto");
		expect(proposal.status(), await proposal.text()).toBe(200);
		const proposed: VirtualProvider = await proposal.json();
		expect(proposed.blueprint).toBe("auto");
		expect(proposed.strategy).toBe("round-robin");

		await page.goto("/workspace/providers");
		await page.getByTestId("add-provider-btn").click();
		await page.getByTestId("add-provider-option-virtual").click();
		await expect(page.getByTestId("virtual-provider-add-sheet")).toBeVisible();

		await page.getByTestId("virtual-provider-create-blueprint").click();
		await page.getByTestId("virtual-provider-create-blueprint-auto").click();
		// The blueprint proposes the name "auto" and defaults the strategy to
		// round-robin, which stays editable like any other provider's.
		await expect(page.getByTestId("virtual-provider-name-input")).toHaveValue("auto");
		await expect(page.getByTestId("virtual-provider-create-strategy")).toContainText("Round robin");
		await expect(page.getByTestId("virtual-provider-create-strategy")).toBeEnabled();

		const hint = page.getByTestId("virtual-provider-blueprint-hint");
		await expect(hint).not.toHaveText(/Looking up/, { timeout: 15_000 });

		if (proposed.entries.length === 0) {
			await expect(page.getByTestId("virtual-provider-create-btn")).toBeDisabled();
			await page.getByTestId("virtual-provider-add-cancel-btn").click();
			return;
		}

		await expect(hint).toContainText("targets");
		// The operator replaces the round-robin default with ordered.
		await page.getByTestId("virtual-provider-create-strategy").click();
		await page.getByTestId("virtual-provider-create-strategy-ordered").click();
		await page.getByTestId("virtual-provider-name-input").fill(name);
		await page.getByTestId("virtual-provider-create-btn").click();

		await expect(page.getByTestId(`virtual-provider-item-${name}`)).toBeVisible();
		await expect(page.getByTestId("virtual-provider-add-btn")).toBeVisible();
		await expect(page.getByTestId("virtual-provider-entries-table")).toBeVisible();

		const saved = await findVirtualProvider(request, name);
		expect(saved?.blueprint).toBe("auto");
		expect(saved?.strategy).toBe("ordered");
		expect(saved?.entries.length).toBeGreaterThan(0);
		for (const entry of saved?.entries ?? []) {
			// One group entry per stripped model name, holding every provider
			// that serves it; each member answers only that name.
			expect(entry.type).toBe("group");
			expect(entry.name).toBeTruthy();
			expect(entry.members?.length).toBeGreaterThanOrEqual(2);
			for (const member of entry.members ?? []) {
				expect(Object.keys(member.deployments ?? {})).toEqual([entry.name]);
			}
		}
	});

	test("refreshes an auto provider from the catalog, keeping a disabled entry disabled", async ({ page, request }) => {
		const name = uniqueName("auto-refresh");

		const proposal = await request.get("/api/virtual-providers/proposal?blueprint=auto");
		expect(proposal.status(), await proposal.text()).toBe(200);
		const proposed: VirtualProvider = await proposal.json();
		if (proposed.entries.length === 0) {
			// No model is shared between two providers in this environment, so
			// there are no auto entries to refresh (see the blueprint test).
			return;
		}
		const first = proposed.entries[0];
		const create = await request.post("/api/virtual-providers", {
			data: {
				name,
				strategy: "ordered",
				blueprint: "auto",
				entries: [{ ...first, id: "g1", enabled: false }],
			},
		});
		expect(create.status(), await create.text()).toBe(200);

		await page.goto(`/workspace/providers?provider=${encodeURIComponent(name)}`);
		const toggle = page.getByTestId("virtual-provider-entry-enabled-g1");
		await expect(toggle).toHaveAttribute("aria-checked", "false");

		const refreshed = page.waitForResponse(
			(response) => response.url().includes("/refresh-models") && response.request().method() === "POST",
		);
		await page.getByTestId("virtual-provider-refresh-models").click();
		const refreshResponse = await refreshed;
		expect(refreshResponse.status(), await refreshResponse.text()).toBe(200);

		const saved = await findVirtualProvider(request, name);
		const group = saved?.entries.find((entry) => entry.id === "g1");
		expect(group?.enabled).toBe(false);
		expect(group?.members?.length).toBeGreaterThanOrEqual(2);
		await expect(toggle).toHaveAttribute("aria-checked", "false");
	});

	test("aligns its detail header with the header other providers use", async ({ page, request }) => {
		const name = uniqueName("align");
		await createVirtualProviderViaApi(request, name);
		await page.goto(`/workspace/providers?provider=${encodeURIComponent(name)}`);
		const virtualBox = await detailHeaderBox(page, page.getByTestId("virtual-provider-add-btn"));

		await page.getByTestId("provider-item-openai").click();
		const providerBox = await detailHeaderBox(page, page.getByTestId("add-key-btn"));

		expect(Math.abs(virtualBox.x - providerBox.x), "header left edge").toBeLessThanOrEqual(1);
		expect(Math.abs(virtualBox.y - providerBox.y), "header top edge").toBeLessThanOrEqual(1);
	});

	test("orders its header buttons like a regular provider header", async ({ page, request }) => {
		const name = uniqueName("align-order");
		const proposal = await request.get("/api/virtual-providers/proposal?blueprint=auto");
		expect(proposal.status(), await proposal.text()).toBe(200);
		const proposed: VirtualProvider = await proposal.json();
		if (proposed.entries.length === 0) {
			// No model is shared between two providers in this environment, so
			// there is no auto provider with a refresh button to order (see the blueprint test).
			return;
		}
		const create = await request.post("/api/virtual-providers", {
			data: {
				name,
				strategy: "ordered",
				blueprint: "auto",
				entries: [{ ...proposed.entries[0], id: "g1" }],
			},
		});
		expect(create.status(), await create.text()).toBe(200);

		const xOf = async (locator: Locator) => {
			await expect(locator).toBeVisible();
			const box = await locator.boundingBox();
			if (!box) throw new Error("header button has no bounding box");
			return box.x;
		};

		await page.goto(`/workspace/providers?provider=${encodeURIComponent(name)}`);
		const settingsX = await xOf(page.getByTestId("virtual-provider-settings-btn"));
		const refreshX = await xOf(page.getByTestId("virtual-provider-refresh-models"));
		const addX = await xOf(page.getByTestId("virtual-provider-add-btn"));
		expect(settingsX, "settings before refresh").toBeLessThan(refreshX);
		expect(refreshX, "refresh before add").toBeLessThan(addX);

		await page.getByTestId("provider-item-openai").click();
		const editConfigX = await xOf(page.getByRole("button", { name: /Edit Provider Config/i }));
		const providerRefreshX = await xOf(page.getByTestId("provider-refresh-models"));
		const addKeyX = await xOf(page.getByTestId("add-key-btn"));
		expect(editConfigX, "edit config before refresh").toBeLessThan(providerRefreshX);
		expect(providerRefreshX, "refresh before add key").toBeLessThan(addKeyX);
	});

	test.describe("entries and settings", () => {
		let providerName = "";

		test.beforeEach(async ({ page, request }) => {
			providerName = uniqueName("vp");
			await createVirtualProviderViaApi(request, providerName);
			await page.goto(`/workspace/providers?provider=${encodeURIComponent(providerName)}`);
			await expect(page.getByTestId("virtual-provider-add-btn")).toBeVisible();
		});

		test("adds a model that is listed in the entries table", async ({ page, request }) => {
			// Add model is the only add action: it opens the named-model sheet directly.
			await page.getByTestId("virtual-provider-add-btn").click();
			await expect(page.getByTestId("vp-entry-sheet")).toBeVisible();

			await page.getByTestId("vp-group-name").fill("gpt-4o-mini");
			await selectMember(page, 0, "gpt-4o-mini");

			// The provider is ordered, so the entry weight is shown but disabled.
			await expect(page.getByTestId("vp-entry-weight")).toBeDisabled();

			await page.getByTestId("vp-entry-save-btn").click();
			await expect(page.getByTestId("vp-entry-sheet")).toHaveCount(0);
			await expect(page.getByTestId("virtual-provider-entries-table")).toContainText("gpt-4o-mini");

			const saved = await findVirtualProvider(request, providerName);
			expect(saved?.entries).toEqual([
				expect.objectContaining({
					type: "group",
					name: "gpt-4o-mini",
					members: [expect.objectContaining({ provider: "openai", model: "gpt-4o-mini" })],
				}),
			]);
		});

		test("adds a model group whose members keep the listed order", async ({ page, request }) => {
			await page.getByTestId("virtual-provider-add-btn").click();

			await page.getByTestId("vp-group-name").fill("subs");
			await page.getByTestId("vp-group-strategy").click();
			await page.getByRole("option", { name: "Ordered", exact: true }).click();

			await selectMember(page, 0, "first-model");

			await page.getByTestId("vp-add-member-btn").click();
			await selectMember(page, 1, "second-model");

			// Ordered group: member weights are shown but disabled.
			await expect(page.getByTestId("vp-member-weight-0")).toBeDisabled();
			await expect(page.getByTestId("vp-member-weight-1")).toBeDisabled();

			await page.getByTestId("vp-entry-save-btn").click();
			await expect(page.getByTestId("vp-entry-sheet")).toHaveCount(0);
			await expect(page.getByTestId("virtual-provider-entries-table")).toContainText("subs");

			const saved = await findVirtualProvider(request, providerName);
			const group = saved?.entries.find((entry) => entry.type === "group");
			expect(group?.name).toBe("subs");
			expect(group?.members?.map((member) => member.model)).toEqual(["first-model", "second-model"]);
		});

		test("enables entry weights only while the provider is weighted", async ({ page, request }) => {
			await page.getByTestId("virtual-provider-settings-btn").click();
			await expect(page.getByTestId("virtual-provider-settings-sheet")).toBeVisible();
			await page.getByTestId("virtual-provider-strategy-select").click();
			await page.getByTestId("virtual-provider-strategy-weighted").click();
			await page.getByTestId("virtual-provider-settings-save-btn").click();
			await expect(page.getByTestId("virtual-provider-settings-sheet")).toHaveCount(0);

			await page.getByTestId("virtual-provider-add-btn").click();
			await expect(page.getByTestId("vp-entry-weight")).toBeEnabled();
			await page.getByTestId("vp-entry-cancel-btn").click();

			await page.getByTestId("virtual-provider-settings-btn").click();
			await page.getByTestId("virtual-provider-strategy-select").click();
			await page.getByTestId("virtual-provider-strategy-ordered").click();
			await page.getByTestId("virtual-provider-settings-save-btn").click();
			await expect(page.getByTestId("virtual-provider-settings-sheet")).toHaveCount(0);

			await page.getByTestId("virtual-provider-add-btn").click();
			await expect(page.getByTestId("vp-entry-weight")).toBeDisabled();
			await page.getByTestId("vp-entry-cancel-btn").click();

			const saved = await findVirtualProvider(request, providerName);
			expect(saved?.strategy).toBe("ordered");
		});

		test("saves the round-robin, weighted-round-robin and fill-first strategies", async ({ page, request }) => {
			for (const strategy of ["round-robin", "weighted-round-robin", "fill-first"] as const) {
				await page.getByTestId("virtual-provider-settings-btn").click();
				await expect(page.getByTestId("virtual-provider-settings-sheet")).toBeVisible();
				await page.getByTestId("virtual-provider-strategy-select").click();
				await page.getByTestId(`virtual-provider-strategy-${strategy}`).click();
				await page.getByTestId("virtual-provider-settings-save-btn").click();
				await expect(page.getByTestId("virtual-provider-settings-sheet")).toHaveCount(0);
				const saved = await findVirtualProvider(request, providerName);
				expect(saved?.strategy).toBe(strategy);
			}
		});

		test("persists a deployment mapping on a model", async ({ page, request }) => {
			await page.getByTestId("virtual-provider-add-btn").click();

			await page.getByTestId("vp-group-name").fill("subs");
			await selectMember(page, 0, "gpt-4o");

			await page.getByTestId("vp-deployments-toggle").click();
			await page.getByTestId("vp-deployment-add-btn").click();
			await page.getByTestId("vp-deployment-requested-0").fill("fast-alias");
			await page.getByTestId("vp-deployment-upstream-0").fill("gpt-4o-mini");

			await page.getByTestId("vp-entry-save-btn").click();
			await expect(page.getByTestId("vp-entry-sheet")).toHaveCount(0);

			const saved = await findVirtualProvider(request, providerName);
			expect(saved?.entries[0]?.deployments).toEqual({ "fast-alias": "gpt-4o-mini" });
		});

		test("reorders deployment rows by dragging the grip", async ({ page, request }) => {
			await page.getByTestId("virtual-provider-add-btn").click();

			await page.getByTestId("vp-group-name").fill("subs");
			await selectMember(page, 0, "gpt-4o");

			await page.getByTestId("vp-deployments-toggle").click();
			await page.getByTestId("vp-deployment-add-btn").click();
			await page.getByTestId("vp-deployment-requested-0").fill("fast-alias");
			await page.getByTestId("vp-deployment-upstream-0").fill("gpt-4o-mini");
			await page.getByTestId("vp-deployment-add-btn").click();
			await page.getByTestId("vp-deployment-requested-1").fill("cheap-alias");
			await page.getByTestId("vp-deployment-upstream-1").fill("gpt-4o");

			await expect(page.getByTestId("vp-deployment-handle-0")).toBeVisible();
			await expect(page.getByTestId("vp-deployment-handle-1")).toBeVisible();
			await dragHandleOnto(page, page.getByTestId("vp-deployment-handle-0"), page.getByTestId("vp-deployment-handle-1"));

			await expect(page.getByTestId("vp-deployment-row-0").getByTestId("vp-deployment-requested-0")).toHaveValue("cheap-alias");
			await expect(page.getByTestId("vp-deployment-row-1").getByTestId("vp-deployment-requested-1")).toHaveValue("fast-alias");
			await expect(page.getByTestId("vp-deployment-row-0").getByTestId("vp-deployment-upstream-0")).toHaveValue("gpt-4o");
			await expect(page.getByTestId("vp-deployment-row-1").getByTestId("vp-deployment-upstream-1")).toHaveValue("gpt-4o-mini");

			await page.getByTestId("vp-entry-save-btn").click();
			await expect(page.getByTestId("vp-entry-sheet")).toHaveCount(0);

			const saved = await findVirtualProvider(request, providerName);
			expect(Object.keys(saved?.entries[0]?.deployments ?? {})).toEqual(["cheap-alias", "fast-alias"]);
		});

		test("shows drag handles and configured model counts only as ordered names", async ({ page, request }) => {
			const response = await request.put(`/api/virtual-providers/${encodeURIComponent(providerName)}`, {
				data: {
					name: providerName,
					strategy: "ordered",
					entries: [
						{
							id: "e-a",
							type: "group",
							name: "a-model",
							weight: 1,
							strategy: "ordered",
							members: [
								{ provider: "openai", model: "gpt-4o", weight: 1 },
								{ provider: "anthropic", model: "gpt-4o", weight: 1 },
							],
						},
						{
							id: "e-b",
							type: "group",
							name: "b-model",
							weight: 1,
							strategy: "ordered",
							members: [{ provider: "openai", model: "gpt-4o-mini", weight: 1 }],
						},
					],
				},
			});
			expect(response.status(), await response.text()).toBe(200);
			await page.reload();

			// Ordered: rows can be dragged, and each shows how many models are configured behind its name.
			await expect(page.getByTestId("virtual-provider-entry-handle-e-a")).toBeVisible();
			await expect(page.getByTestId("virtual-provider-entry-models-e-a")).toHaveText("2");
			await expect(page.getByTestId("virtual-provider-entry-models-e-b")).toHaveText("1");

			await page.getByTestId("virtual-provider-settings-btn").click();
			await page.getByTestId("virtual-provider-strategy-select").click();
			await page.getByTestId("virtual-provider-strategy-weighted").click();
			await page.getByTestId("virtual-provider-settings-save-btn").click();
			await expect(page.getByTestId("virtual-provider-settings-sheet")).toHaveCount(0);

			// Weighted: the drag handles go away.
			await expect(page.locator('[data-testid^="virtual-provider-entry-handle-"]')).toHaveCount(0);

			await page.getByTestId("virtual-provider-settings-btn").click();
			await page.getByTestId("virtual-provider-strategy-select").click();
			await page.getByTestId("virtual-provider-strategy-fill-first").click();
			await page.getByTestId("virtual-provider-settings-save-btn").click();
			await expect(page.getByTestId("virtual-provider-settings-sheet")).toHaveCount(0);

			// Fill-first also walks entries in listed order, so the handles return.
			await expect(page.getByTestId("virtual-provider-entry-handle-e-a")).toBeVisible();
		});

		test("does not offer to delete the last entry of an auto provider", async ({ page, request }) => {
			const response = await request.put(`/api/virtual-providers/${encodeURIComponent(providerName)}`, {
				data: {
					name: providerName,
					blueprint: "auto",
					strategy: "ordered",
					entries: [
						{
							id: "only",
							type: "group",
							name: "gpt-4o",
							weight: 1,
							strategy: "ordered",
							members: [{ provider: "openai", model: "gpt-4o", weight: 1 }],
						},
					],
				},
			});
			expect(response.status(), await response.text()).toBe(200);
			await page.reload();

			// Clearing an auto provider rebuilds it, so deleting its only entry is not offered.
			await page.getByTestId("virtual-provider-entry-actions-only").click();
			await expect(page.getByTestId("virtual-provider-entry-delete-only")).toBeDisabled();
		});

		test("marks an entry that has reached a limit", async ({ page, request }) => {
			const response = await request.put(`/api/virtual-providers/${encodeURIComponent(providerName)}`, {
				data: {
					name: providerName,
					strategy: "ordered",
					entries: [{ id: "e1", type: "model", weight: 1, provider: "openai", model: "gpt-4o-mini" }],
				},
			});
			expect(response.status(), await response.text()).toBe(200);
			// A real limit needs provider traffic, so the list answer carries one.
			await page.route("**/api/virtual-providers", async (route) => {
				const upstream = await route.fetch();
				const body = await upstream.json();
				body.limited = { [providerName]: [{ entry_id: "e1", limited: 1, total: 1, reason: "cooldown" }] };
				await route.fulfill({ response: upstream, json: body });
			});
			await page.reload();

			await expect(page.getByTestId("virtual-provider-entry-limit-e1")).toHaveText("Disabled: limit reached");
		});

		test("toggles an entry's enabled flag and stores it", async ({ page, request }) => {
			const response = await request.put(`/api/virtual-providers/${encodeURIComponent(providerName)}`, {
				data: {
					name: providerName,
					strategy: "ordered",
					entries: [{ id: "e1", type: "model", weight: 1, provider: "openai", model: "gpt-4o-mini" }],
				},
			});
			expect(response.status(), await response.text()).toBe(200);
			await page.reload();

			const toggle = page.getByTestId("virtual-provider-entry-enabled-e1");
			await expect(toggle).toHaveAttribute("aria-checked", "true");

			await toggle.click();
			await expect
				.poll(async () => (await findVirtualProvider(request, providerName))?.entries[0]?.enabled)
				.toBe(false);
			await expect(toggle).toHaveAttribute("aria-checked", "false");

			await toggle.click();
			await expect
				.poll(async () => (await findVirtualProvider(request, providerName))?.entries[0]?.enabled)
				.toBe(true);
			await expect(toggle).toHaveAttribute("aria-checked", "true");
		});

		test("deletes the virtual provider from its settings sheet", async ({ page, request }) => {
			await page.getByTestId("virtual-provider-settings-btn").click();
			await expect(page.getByTestId("virtual-provider-settings-sheet")).toBeVisible();
			await page.getByTestId("virtual-provider-delete-btn").click();
			await page.getByTestId("virtual-provider-delete-confirm-btn").click();

			await expect(page.getByTestId(`virtual-provider-item-${providerName}`)).toHaveCount(0);
			expect(await findVirtualProvider(request, providerName)).toBeUndefined();
		});
	});
});
