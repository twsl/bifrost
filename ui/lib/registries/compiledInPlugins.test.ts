import { describe, expect, it } from "vitest";
import { isCompiledInPlugin, registerCompiledInPlugins } from "./compiledInPlugins";

describe("compiled-in plugin registry", () => {
	it("reports no compiled-in plugins by default", () => {
		expect(isCompiledInPlugin("opencode-session")).toBe(false);
	});

	it("shows registered names and ignores unknown ones", () => {
		registerCompiledInPlugins(["opencode-session"]);
		expect(isCompiledInPlugin("opencode-session")).toBe(true);
		expect(isCompiledInPlugin("governance")).toBe(false);
	});
});