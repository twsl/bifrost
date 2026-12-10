// Fallback for builds without the usage budget feature: nothing is rendered and nothing is saved.
export function useProviderUsageBudget(_provider: string, _keyID: string, _creating: boolean, _canEdit: boolean) {
	return {
		dirty: false,
		save: async (_id: string) => {},
		panel: null,
	};
}

export function ProviderUsageBudgetToggle(_props: { provider: string }) {
	return null;
}

export function ProviderUsageBudgets(_props: { provider: string }) {
	return null;
}