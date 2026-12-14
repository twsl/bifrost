import { describe, expect, it } from "vitest";
import { registerProviderKeyAuthMethod, useProviderKeyAuthMethod } from "./providerKeyAuthMethod";

const Content = () => null;

describe("ProviderKeyAuthMethod registry", () => {
	it("answers nothing before an edition registers a method", () => {
		expect(useProviderKeyAuthMethod("anthropic")).toBeUndefined();
		expect(useProviderKeyAuthMethod("openai")).toBeUndefined();
	});

	it("answers the registered method only for its base providers", () => {
		const method = { id: "subscription", providers: ["anthropic", "openai"], Content };
		registerProviderKeyAuthMethod(method);
		expect(useProviderKeyAuthMethod("anthropic")).toBe(method);
		expect(useProviderKeyAuthMethod("openai")).toBe(method);
		expect(useProviderKeyAuthMethod("gemini")).toBeUndefined();
	});
});