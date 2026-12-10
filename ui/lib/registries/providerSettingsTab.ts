import { useMemo } from "react";
import type { ComponentType } from "react";

interface ProviderSettingsTab {
	id: string;
	useLabel: (provider: string, open: boolean) => string | undefined;
	Content: ComponentType<{ provider: string }>;
}

let editionTab: ProviderSettingsTab | undefined;

// Editions register this slot during store initialization, before settings can render.
export function registerProviderSettingsTab(tab: ProviderSettingsTab) {
	editionTab = tab;
}

const noLabel = () => undefined;

export function useProviderSettingsTab(provider: string, open: boolean) {
	const tab = editionTab;
	const useLabel = tab?.useLabel ?? noLabel;
	const label = useLabel(provider, open);
	return useMemo(() => (tab && label ? { ...tab, label } : undefined), [tab, label]);
}