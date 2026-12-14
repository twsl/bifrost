import { describe, expect, it, vi } from "vitest";
import {
	applySubscriptionToForm,
	kindForBaseProvider,
	markSubscriptionAuthType,
	subscriptionAccountID,
	subscriptionMarker,
} from "./subscriptionSignIn.utils";

function fakeForm(values: Record<string, unknown> = {}) {
	const store: Record<string, unknown> = { ...values };
	return {
		getValues: vi.fn((path?: string) => (path ? store[path] : store)),
		setValue: vi.fn((path: string, value: unknown) => {
			store[path] = value;
		}),
		store,
	};
}

describe("subscription marker", () => {
	it("round-trips the account id", () => {
		expect(subscriptionMarker("acct-1")).toBe("twsl-auth:acct-1");
		expect(subscriptionAccountID("twsl-auth:acct-1")).toBe("acct-1");
		expect(subscriptionAccountID({ value: "twsl-auth:acct-1" })).toBe("acct-1");
	});

	it("does not match ordinary credentials", () => {
		expect(subscriptionAccountID("sk-ant-api03-x")).toBeNull();
		expect(subscriptionAccountID("twsl-auth:")).toBeNull();
		expect(subscriptionAccountID(undefined)).toBeNull();
		expect(subscriptionAccountID({ value: "" })).toBeNull();
	});
});

describe("kindForBaseProvider", () => {
	it("maps base providers and passes kinds through", () => {
		expect(kindForBaseProvider("anthropic")).toBe("claude");
		expect(kindForBaseProvider("openai")).toBe("codex");
		expect(kindForBaseProvider("claude")).toBe("claude");
		expect(kindForBaseProvider("codex")).toBe("codex");
		expect(kindForBaseProvider("gemini")).toBeNull();
	});
});

describe("applySubscriptionToForm", () => {
	it("records the marker, the discriminator, and the account name on an anthropic key", () => {
		const form = fakeForm({ "key.name": "" });
		applySubscriptionToForm(form as never, "anthropic", { id: "acct-1", email: "a@example.com", name: "a@example.com" });
		expect(form.store["key.value"]).toEqual({ value: "twsl-auth:acct-1", ref: "" });
		expect(form.store["key.anthropic_key_config._auth_type"]).toBe("subscription");
		expect(form.store["key.name"]).toBe("a@example.com");
	});

	it("uses the oauth block discriminator on an openai key and keeps an operator-chosen name", () => {
		const form = fakeForm({ "key.name": "team codex" });
		applySubscriptionToForm(form as never, "openai", { id: "acct-2", email: "b@example.com", name: "b@example.com" });
		expect(form.store["key.value"]).toEqual({ value: "twsl-auth:acct-2", ref: "" });
		expect(form.store["key.oauth_key_config._auth_type"]).toBe("subscription");
		expect(form.store["key.name"]).toBe("team codex");
	});
});

describe("markSubscriptionAuthType", () => {
	it("flags the discriminator without dirtying the form", () => {
		const form = fakeForm();
		markSubscriptionAuthType(form as never, "anthropic");
		expect(form.setValue).toHaveBeenCalledWith("key.anthropic_key_config._auth_type", "subscription", { shouldDirty: false });
	});
});