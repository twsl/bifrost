import type { UseFormReturn } from "react-hook-form";
import type { AuthKind } from "./authProvidersApi";

// A provider key created by subscription sign-in carries this marker instead of
// a credential: the gateway holds the account's rotating tokens server-side and
// resolves the reference at request time, so the saved key never expires.
export const SUBSCRIPTION_MARKER_PREFIX = "twsl-auth:";

export function subscriptionMarker(accountID: string): string {
	return `${SUBSCRIPTION_MARKER_PREFIX}${accountID}`;
}

// subscriptionAccountID reads the account a key value references, or null when
// the value is an ordinary credential.
export function subscriptionAccountID(value: unknown): string | null {
	const raw = typeof value === "string" ? value : (value as { value?: string } | undefined)?.value;
	if (typeof raw !== "string") return null;
	const trimmed = raw.trim();
	if (!trimmed.startsWith(SUBSCRIPTION_MARKER_PREFIX)) return null;
	const id = trimmed.slice(SUBSCRIPTION_MARKER_PREFIX.length).trim();
	return id === "" ? null : id;
}

export function kindForBaseProvider(baseProvider: string): AuthKind | null {
	switch (baseProvider) {
		case "anthropic":
		case "claude":
			return "claude";
		case "openai":
		case "codex":
			return "codex";
		default:
			return null;
	}
}

// authTypeField names the key block whose UI-only discriminator the submit
// shaping reads for this base provider: marking it "subscription" drops the
// block and keeps the marker value.
function authTypeField(baseProvider: string): string | null {
	if (baseProvider === "anthropic" || baseProvider === "claude") return "key.anthropic_key_config._auth_type";
	if (baseProvider === "openai" || baseProvider === "codex") return "key.oauth_key_config._auth_type";
	return null;
}

type KeyForm = Pick<UseFormReturn<any>, "getValues" | "setValue">;

// markSubscriptionAuthType flags the form's auth block as the subscription
// method without touching its value, for a key that already references an
// account. dirty stays false: merely opening the key must not dirty the form.
export function markSubscriptionAuthType(form: KeyForm, baseProvider: string) {
	const field = authTypeField(baseProvider);
	if (!field) return;
	form.setValue(field, "subscription", { shouldDirty: false });
}

// applySubscriptionToForm records a completed sign-in on the key being created:
// the marker as its value, the account's email as its name when the operator
// has not named the key, and the subscription discriminator so the submit
// shaping drops the provider's other auth block instead of requiring it.
export function applySubscriptionToForm(form: KeyForm, baseProvider: string, account: { id: string; email?: string; name?: string }) {
	form.setValue("key.value", { value: subscriptionMarker(account.id), ref: "" }, { shouldDirty: true, shouldValidate: true });
	const field = authTypeField(baseProvider);
	if (field) {
		form.setValue(field, "subscription", { shouldDirty: true, shouldValidate: true });
	}
	const currentName = form.getValues("key.name");
	if (typeof currentName !== "string" || currentName.trim() === "") {
		const name = account.email?.trim() || account.name?.trim() || account.id;
		form.setValue("key.name", name, { shouldDirty: true, shouldValidate: true });
	}
}