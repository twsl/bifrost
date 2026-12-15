// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import i18n from "@/lib/i18n";
import twslEn from "../../locales/en/twsl.json";
import { SubscriptionSignIn } from "./subscriptionSignIn";

const startSignIn = vi.hoisted(() =>
	vi.fn((kind: "claude" | "codex") => ({
		unwrap: () =>
			Promise.resolve({
				kind,
				provider: kind === "codex" ? "openai" : "anthropic",
				flow: "code",
				state: "state-1",
				authorize_url:
					kind === "codex"
						? "https://auth.openai.com/oauth/authorize?state=state-2"
						: "https://claude.ai/oauth/authorize?code=true&state=state-1",
			}),
	})),
);
vi.mock("./authProvidersApi", () => ({
	useStartAuthSignInMutation: () => [startSignIn, { isLoading: false }],
	useCompleteAuthSignInMutation: () => [vi.fn(), { isLoading: false }],
	useListAuthAccountsQuery: () => ({ currentData: undefined }),
}));

let root: Root;
let container: HTMLDivElement;

beforeEach(async () => {
	vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
	i18n.addResourceBundle("en", "twsl", twslEn);
	await i18n.changeLanguage("en");
	container = document.createElement("div");
	root = createRoot(container);
	startSignIn.mockClear();
});

afterEach(() => {
	act(() => root.unmount());
	vi.unstubAllGlobals();
});

function fakeForm() {
	return {
		watch: () => undefined,
		getValues: () => undefined,
		setValue: vi.fn(),
	} as never;
}

describe("SubscriptionSignIn authorize link", () => {
	it.each([
		{ provider: "anthropic", authorizeURL: "https://claude.ai/oauth/authorize?code=true&state=state-1" },
		{ provider: "openai", authorizeURL: "https://auth.openai.com/oauth/authorize?state=state-2" },
	])("renders the sign-in page text inside the authorize anchor for $provider", async ({ provider, authorizeURL }) => {
		await act(async () => {
			root.render(<SubscriptionSignIn provider={provider} baseProvider={provider} form={fakeForm()} />);
		});
		await act(async () => {
			container.querySelector<HTMLButtonElement>('[data-testid="subscription-sign-in-button"]')!.click();
		});
		const link = container.querySelector<HTMLAnchorElement>('[data-testid="subscription-sign-in-authorize-link"]');
		expect(link).not.toBeNull();
		expect(link!.getAttribute("href")).toBe(authorizeURL);
		// The visible link label must be the anchor's content, not plain text after an empty anchor.
		expect(link!.textContent).toContain("the sign-in page");
		expect(link!.querySelector("svg")).not.toBeNull();
	});
});