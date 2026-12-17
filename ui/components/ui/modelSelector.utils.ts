// Pure helpers for ModelSelector, kept out of modelSelector.tsx so they can be tested
// without pulling in the providers API and the store.

import type { ModelSelectorOption } from "./modelSelector";

/**
 * A getOptionState rule that makes virtual models non-selectable with the given reason.
 * Real models get no override, so the default (deprecated) rule still applies to them.
 */
export function disableVirtualModels(
	disabledReason: string,
): (option: ModelSelectorOption) => { disabled: boolean; disabledReason: string } | undefined {
	return (option) => (option.isVirtual ? { disabled: true, disabledReason } : undefined);
}