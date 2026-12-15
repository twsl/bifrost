import type { VirtualProvider, VirtualProviderEntry } from "@/lib/types/virtualProviders";
import { describe, expect, it } from "vitest";
import {
	buildEntryFromForm,
	buildProviderUpdate,
	configuredModelCount,
	deploymentCount,
	deploymentsTitle,
	deploymentsToRows,
	entryLabel,
	entryToFormValues,
	groupMemberCount,
	isEntryEnabled,
	isEntryReorderable,
	removeEntry,
	reorderEntries,
	reorderMembers,
	rowsToDeployments,
	setEntryEnabled,
	showWeightColumn,
	strategyHintKey,
	strategyLabelKey,
	upsertEntry,
	virtualProviderStrategies,
} from "./virtualProviderView.utils";

const modelEntry: VirtualProviderEntry = {
	id: "e1",
	type: "model",
	weight: 1,
	provider: "openai",
	model: "gpt-4o",
	deployments: { fast: "gpt-4o-mini", cheap: "gpt-4.1-nano" },
};

const groupEntry: VirtualProviderEntry = {
	id: "e2",
	type: "group",
	name: "subs",
	weight: 2,
	strategy: "weighted",
	members: [
		{ provider: "deepseek", model: "deepseek-chat", weight: 2 },
		{ provider: "opencode-go", model: "flash", key_name: "sub-1", weight: 1 },
	],
};

const provider: VirtualProvider = { name: "team", strategy: "ordered", entries: [modelEntry, groupEntry] };

describe("reorderEntries", () => {
	it("moves an entry down", () => {
		const next = reorderEntries([modelEntry, groupEntry], 0, 1);
		expect(next.map((e) => e.id)).toEqual(["e2", "e1"]);
	});

	it("moves an entry up", () => {
		const next = reorderEntries([modelEntry, groupEntry], 1, 0);
		expect(next.map((e) => e.id)).toEqual(["e2", "e1"]);
	});

	it("returns the same array for a no-op or out-of-range move", () => {
		const entries = [modelEntry, groupEntry];
		expect(reorderEntries(entries, 0, 0)).toBe(entries);
		expect(reorderEntries(entries, -1, 1)).toBe(entries);
		expect(reorderEntries(entries, 0, 5)).toBe(entries);
	});

	it("does not mutate the input", () => {
		const entries = [modelEntry, groupEntry];
		reorderEntries(entries, 0, 1);
		expect(entries.map((e) => e.id)).toEqual(["e1", "e2"]);
	});
});

describe("entryLabel", () => {
	it("shows a model entry as provider/model", () => {
		expect(entryLabel(modelEntry)).toBe("openai/gpt-4o");
	});

	it("shows a group entry by its name", () => {
		expect(entryLabel(groupEntry)).toBe("subs");
	});
});

describe("counts", () => {
	it("counts group members and ignores model entries", () => {
		expect(groupMemberCount(groupEntry)).toBe(2);
		expect(groupMemberCount(modelEntry)).toBe(0);
	});

	it("counts deployments, treating a missing map as empty", () => {
		expect(deploymentCount(modelEntry)).toBe(2);
		expect(deploymentCount(groupEntry)).toBe(0);
	});

	it("lists a group's member deployment mappings by requested name", () => {
		const autoGroup: VirtualProviderEntry = {
			...groupEntry,
			members: [
				{ provider: "anthropic", model: "gpt-4o-free", weight: 1, deployments: { "gpt-4o": "gpt-4o-free" } },
				{ provider: "openai", model: "gpt-4o", weight: 1, deployments: { "gpt-4o": "gpt-4o" } },
			],
		};
		expect(deploymentCount(autoGroup)).toBe(1);
		expect(deploymentsTitle(autoGroup)).toBe("gpt-4o → gpt-4o-free; gpt-4o → gpt-4o");
	});

	it("lists deployment mappings for the cell tooltip, empty when none", () => {
		expect(deploymentsTitle(modelEntry)).toBe("fast → gpt-4o-mini; cheap → gpt-4.1-nano");
		expect(deploymentsTitle(groupEntry)).toBe("");
	});

	it("counts the configured models behind a registered name", () => {
		expect(configuredModelCount(groupEntry)).toBe(2);
		expect(configuredModelCount({ ...groupEntry, members: [] })).toBe(0);
		expect(configuredModelCount(modelEntry)).toBe(1);
	});
});

describe("strategy-dependent controls", () => {
	it("shows weights only for the weighted strategies", () => {
		expect(showWeightColumn("weighted")).toBe(true);
		expect(showWeightColumn("weighted-round-robin")).toBe(true);
		expect(showWeightColumn("ordered")).toBe(false);
		expect(showWeightColumn("round-robin")).toBe(false);
		expect(showWeightColumn("fill-first")).toBe(false);
	});

	it("allows reordering only while the provider is ordered", () => {
		expect(isEntryReorderable("ordered")).toBe(true);
		expect(isEntryReorderable("fill-first")).toBe(false);
		expect(isEntryReorderable("weighted")).toBe(false);
		expect(isEntryReorderable("round-robin")).toBe(false);
		expect(isEntryReorderable("weighted-round-robin")).toBe(false);
	});

	it("labels and hints every strategy the API accepts", () => {
		expect(virtualProviderStrategies).toHaveLength(5);
		for (const strategy of virtualProviderStrategies) {
			expect(strategyLabelKey(strategy)).toContain("strategy");
			expect(strategyHintKey(strategy)).toContain("Hint");
		}
		expect(strategyLabelKey("round-robin")).toBe("virtualProviders.strategyRoundRobin");
		expect(strategyHintKey("fill-first")).toBe("virtualProviders.strategyFillFirstHint");
	});
});

describe("entry enabled flag", () => {
	it("treats an unset flag as enabled and an explicit false as disabled", () => {
		expect(isEntryEnabled(modelEntry)).toBe(true);
		expect(isEntryEnabled({ ...modelEntry, enabled: true })).toBe(true);
		expect(isEntryEnabled({ ...modelEntry, enabled: false })).toBe(false);
	});

	it("sets one entry's flag and leaves the others untouched", () => {
		const next = setEntryEnabled([modelEntry, groupEntry], "e2", false);
		expect(next[1].enabled).toBe(false);
		expect(next[0]).toBe(modelEntry);
		expect(groupEntry.enabled).toBeUndefined();
	});

	it("returns the same list when no entry has the id", () => {
		const entries = [modelEntry];
		expect(setEntryEnabled(entries, "missing", false)).toBe(entries);
	});

	it("carries the flag through the entry form", () => {
		const values = entryToFormValues("model", { ...modelEntry, enabled: false });
		expect(values.enabled).toBe(false);
		expect(buildEntryFromForm(modelEntry.id, "model", values).enabled).toBe(false);

		const groupValues = entryToFormValues("group", { ...groupEntry, enabled: false });
		expect(buildEntryFromForm(groupEntry.id, "group", groupValues).enabled).toBe(false);
	});

	it("leaves the flag out of a built entry when it is enabled", () => {
		const entry = buildEntryFromForm("e", "model", entryToFormValues("model", modelEntry));
		expect(entry).not.toHaveProperty("enabled");
	});
});

describe("removeEntry", () => {
	it("drops the entry with the given id", () => {
		expect(removeEntry([modelEntry, groupEntry], "e1")).toEqual([groupEntry]);
	});
});

describe("buildProviderUpdate", () => {
	it("keeps the name and the unchanged fields", () => {
		expect(buildProviderUpdate(provider, { strategy: "weighted" })).toEqual({
			name: "team",
			strategy: "weighted",
			entries: [modelEntry, groupEntry],
		});
	});

	it("replaces the entries when given", () => {
		expect(buildProviderUpdate(provider, { entries: [groupEntry] }).entries).toEqual([groupEntry]);
	});

	it("keeps the blueprint of an auto provider", () => {
		const auto = { ...provider, blueprint: "auto" as const };
		expect(buildProviderUpdate(auto, { strategy: "ordered" }).blueprint).toBe("auto");
	});

	it("sends an empty entry list when the provider has none", () => {
		const bare = { name: "team", strategy: "ordered", entries: undefined } as unknown as VirtualProvider;
		expect(buildProviderUpdate(bare, {}).entries).toEqual([]);
	});
});
describe("upsertEntry", () => {
	it("replaces the entry with the same id in place", () => {
		const updated = { ...modelEntry, weight: 5 };
		const next = upsertEntry([modelEntry, groupEntry], updated);
		expect(next.map((e) => e.id)).toEqual(["e1", "e2"]);
		expect(next[0].weight).toBe(5);
	});

	it("appends an entry whose id is new", () => {
		const added = { ...modelEntry, id: "e9" };
		expect(upsertEntry([modelEntry], added).map((e) => e.id)).toEqual(["e1", "e9"]);
	});

	it("does not mutate the input", () => {
		const entries = [modelEntry];
		upsertEntry(entries, { ...modelEntry, weight: 3 });
		expect(entries[0].weight).toBe(1);
	});
});

describe("reorderMembers", () => {
	it("moves a member and keeps the others in order", () => {
		const members = [{ model: "a" }, { model: "b" }, { model: "c" }];
		expect(reorderMembers(members, 2, 0).map((m) => m.model)).toEqual(["c", "a", "b"]);
	});

	it("returns the same array for a no-op move", () => {
		const members = [{ model: "a" }, { model: "b" }];
		expect(reorderMembers(members, 1, 1)).toBe(members);
	});
});

describe("deployments rows", () => {
	it("turns a map into rows in map order", () => {
		expect(deploymentsToRows({ fast: "gpt-4o-mini", cheap: "gpt-4.1-nano" })).toEqual([
			{ requested: "fast", upstream: "gpt-4o-mini" },
			{ requested: "cheap", upstream: "gpt-4.1-nano" },
		]);
	});

	it("drops blank rows and trims, and leaves the map out when nothing is left", () => {
		expect(
			rowsToDeployments([
				{ requested: " fast ", upstream: " gpt-4o-mini " },
				{ requested: "", upstream: "" },
				{ requested: "   ", upstream: "  " },
			]),
		).toEqual({ fast: "gpt-4o-mini" });
		expect(rowsToDeployments([{ requested: "", upstream: "" }])).toBeUndefined();
	});

	it("round-trips a map", () => {
		const map = { fast: "gpt-4o-mini" };
		expect(rowsToDeployments(deploymentsToRows(map))).toEqual(map);
	});
});

describe("entryToFormValues", () => {
	it("starts an empty model entry with weight 1 and no deployments", () => {
		const values = entryToFormValues("model");
		expect(values).toMatchObject({ provider: "", model: "", key_name: "", weight: "1", deployments: [] });
	});

	it("reads an existing model entry", () => {
		const values = entryToFormValues("model", { ...modelEntry, key_name: "main", key_id: "k1", weight: 2.5 });
		expect(values).toMatchObject({ provider: "openai", model: "gpt-4o", key_name: "main", key_id: "k1", weight: "2.5" });
		expect(values.deployments).toHaveLength(2);
	});

	it("reads an existing group entry, with its members as rows", () => {
		const values = entryToFormValues("group", groupEntry);
		expect(values.name).toBe("subs");
		expect(values.strategy).toBe("weighted");
		expect(values.members).toEqual([
			{ provider: "deepseek", model: "deepseek-chat", key_name: "", key_id: "", weight: "2", deployments: [] },
			{ provider: "opencode-go", model: "flash", key_name: "sub-1", key_id: "", weight: "1", deployments: [] },
		]);
	});

	it("starts a group with one empty member row", () => {
		const values = entryToFormValues("group");
		expect(values.members).toEqual([{ provider: "", model: "", key_name: "", key_id: "", weight: "1", deployments: [] }]);
	});

	it("carries a member's deployments into the form rows", () => {
		const values = entryToFormValues("group", {
			...groupEntry,
			members: [{ provider: "anthropic", model: "gpt-4o-free", weight: 1, deployments: { "gpt-4o": "gpt-4o-free" } }],
		});
		expect(values.members[0].deployments).toEqual([{ requested: "gpt-4o", upstream: "gpt-4o-free" }]);
	});
});

describe("buildEntryFromForm", () => {
	const base = entryToFormValues("model");

	it("builds a model entry with its key and deployments", () => {
		const entry = buildEntryFromForm("new-id", "model", {
			...base,
			provider: "openai",
			model: "gpt-4o",
			key_name: "main",
			key_id: "k1",
			weight: "3",
			deployments: [{ requested: "fast", upstream: "gpt-4o-mini" }],
		});
		expect(entry).toEqual({
			id: "new-id",
			type: "model",
			weight: 3,
			provider: "openai",
			model: "gpt-4o",
			key_name: "main",
			key_id: "k1",
			deployments: { fast: "gpt-4o-mini" },
		});
	});

	it("leaves the key and deployments out when none is set", () => {
		const entry = buildEntryFromForm("e", "model", { ...base, provider: "openai", model: "gpt-4o" });
		expect(entry).not.toHaveProperty("key_name");
		expect(entry).not.toHaveProperty("key_id");
		expect(entry.deployments).toBeUndefined();
	});

	it("builds a group entry with its members in the order given", () => {
		const entry = buildEntryFromForm("g", "group", {
			...base,
			name: " subs ",
			weight: "1",
			strategy: "ordered",
			members: [
				{ provider: "opencode-go", model: "flash", key_name: "sub-1", key_id: "k9", weight: "1" },
				{ provider: "deepseek", model: "deepseek-chat", key_name: "", key_id: "", weight: "2" },
			],
		});
		expect(entry.name).toBe("subs");
		expect(entry.strategy).toBe("ordered");
		expect(entry.members).toEqual([
			{ provider: "opencode-go", model: "flash", key_name: "sub-1", key_id: "k9", weight: 1 },
			{ provider: "deepseek", model: "deepseek-chat", weight: 2 },
		]);
	});

	it("keeps a member's deployments on the built member", () => {
		const entry = buildEntryFromForm("g", "group", {
			...base,
			name: "gpt-4o",
			members: [
				{
					provider: "anthropic",
					model: "gpt-4o-free",
					key_name: "",
					key_id: "",
					weight: "1",
					deployments: [{ requested: "gpt-4o", upstream: "gpt-4o-free" }],
				},
			],
		});
		expect(entry.members).toEqual([{ provider: "anthropic", model: "gpt-4o-free", weight: 1, deployments: { "gpt-4o": "gpt-4o-free" } }]);
	});
});