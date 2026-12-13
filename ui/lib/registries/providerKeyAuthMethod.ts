import type { ComponentType } from "react";
import type { UseFormReturn } from "react-hook-form";

// One edition-supplied sign-in section for a provider key, registered during
// store initialization before any key form can render. The OSS key form shows
// it only for the base providers the edition lists, and renders nothing when
// no edition registered one, so the OSS build's key form is unchanged.
export interface ProviderKeyAuthMethodProps {
	// The provider being configured: the real name, which is a custom name for
	// custom providers.
	provider: string;
	// The underlying base provider the credential fields key off (for example
	// "anthropic" for a custom provider built on it).
	baseProvider: string;
	// The key form itself. A sign-in writes the credential it created into the
	// form (key.value, key.name) so saving the key keeps it.
	form: UseFormReturn<any>;
}

export interface ProviderKeyAuthMethod {
	id: string;
	providers: readonly string[];
	Content: ComponentType<ProviderKeyAuthMethodProps>;
}

let editionMethod: ProviderKeyAuthMethod | undefined;

// Editions register this slot during store initialization, before the key form renders.
export function registerProviderKeyAuthMethod(method: ProviderKeyAuthMethod) {
	editionMethod = method;
}

export function useProviderKeyAuthMethod(baseProvider: string) {
	return editionMethod && editionMethod.providers.includes(baseProvider) ? editionMethod : undefined;
}