// Fallback for builds without the usage budget feature: no automatic budgets are
// listed and no automatic budget rows are rendered.
export function useAutoBudgets() {
	return { budgets: [] as never[], isLoading: false, isError: false };
}

export function filterAutoBudgets<T>(budgets: T[]): T[] {
	return budgets;
}

export function AutoBudgetRows(_props: { budgets: unknown[] }) {
	return null;
}