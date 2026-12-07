import type { RotationRule } from "@/lib/types/rotationGroups";
import { describe, expect, it } from "vitest";
import { formDefaults, toRequest } from "./rotationGroupsSheet.utils";

const rule: RotationRule = {
	model: "team-flash",
	strategy: "ordered",
	groups: [
		{
			name: "opencode",
			strategy: "ordered",
			weight: 0.9,
			members: [{ provider: "opencode-go", model: "flash", key_name: "sub-1", weight: 1 }],
		},
	],
};

describe("rotation groups form conversions", () => {
	it("round trips a rule through the form", () => {
		expect(toRequest(formDefaults(rule))).toEqual(rule);
	});

	it("omits an empty key name so the member uses the provider pool", () => {
		const form = formDefaults(rule);
		form.groups[0].members[0].keyName = "";
		expect(toRequest(form).groups[0].members[0]).toEqual({
			provider: "opencode-go",
			model: "flash",
			weight: 1,
		});
	});

	it("starts a new rule with one group and one member", () => {
		const form = formDefaults(null);
		expect(form.groups).toHaveLength(1);
		expect(form.groups[0].members).toHaveLength(1);
		expect(form.strategy).toBe("ordered");
	});
});
