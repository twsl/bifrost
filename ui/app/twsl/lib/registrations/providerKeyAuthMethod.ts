import { SubscriptionSignIn } from "@/app/twsl/components/auth-providers/subscriptionSignIn";
import { registerProviderKeyAuthMethod } from "@/lib/registries/providerKeyAuthMethod";

// The subscription sign-in section in the provider key form. It applies to keys
// built on the anthropic and openai base providers: signing in with a Claude or
// ChatGPT/Codex subscription creates the account the new key references.
registerProviderKeyAuthMethod({
	id: "subscription",
	providers: ["anthropic", "openai"],
	Content: SubscriptionSignIn,
});