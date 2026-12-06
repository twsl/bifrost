import type { ReactNode } from "react";

export function useProviderUsageBudget(
	_provider: string,
	_keyID: string,
	_creating: boolean,
	_canEdit: boolean,
): { panel: ReactNode; dirty: boolean; save: (id: string) => Promise<void> } {
	return { panel: null, dirty: false, save: async () => {} };
}