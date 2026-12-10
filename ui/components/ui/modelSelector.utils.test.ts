import { describe, expect, it } from "vitest";
import type { ModelSelectorOption } from "./modelSelector";
import { disableVirtualModels } from "./modelSelector.utils";

const option = (overrides: Partial<ModelSelectorOption>): ModelSelectorOption => ({ value: "gpt-4o", label: "gpt-4o", ...overrides });

describe("disableVirtualModels", () => {
	const rule = disableVirtualModels("Virtual models cannot be targets");

	it("disables a virtual model with the given reason", () => {
		expect(rule(option({ isVirtual: true }))).toEqual({ disabled: true, disabledReason: "Virtual models cannot be targets" });
	});

	// A real model must be left alone so the default deprecated rule still applies to it.
	it("leaves a real model alone", () => {
		expect(rule(option({ isVirtual: false }))).toBeUndefined();
		expect(rule(option({}))).toBeUndefined();
	});
});