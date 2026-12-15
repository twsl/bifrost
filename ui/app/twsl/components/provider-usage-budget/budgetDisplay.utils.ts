import type { RegisteredBudget, UsageStatus, UsageWindow } from "./providerUsageBudgetApi";

export const USAGE_WARNING_PERCENT = 80;

export type UsageSeverity = "normal" | "warning" | "destructive";

export type BudgetStatusKind = "exhausted" | "refreshFailed" | "awaitingUsage" | "active";

export type WindowUsageText =
	| { kind: "remaining"; amount: number; unit: string }
	| { kind: "usage"; used: number; limit: number; unit: string };

// Formats a budget amount for display. Amounts are floats, not counts: a
// fractional credit balance shows its fraction (0.7, 1,499.3), a whole amount
// shows no decimal places, and trailing zeros are trimmed (1,500, not
// 1,500.00). The fraction cap also keeps float noise from derived arithmetic
// (1500 - 1499.3) from showing past the digits that matter.
export function formatBudgetNumber(value: number, locale: string): string {
	return new Intl.NumberFormat(locale, { maximumFractionDigits: 8 }).format(value);
}

function isFiniteLimit(limit: number): boolean {
	return Number.isFinite(limit) && limit > 0;
}

// Share of a window's limit that is used, clamped to 0-100. A window without a limit has no share.
export function usagePercentage(used: number, limit: number): number {
	if (!Number.isFinite(used) || !isFiniteLimit(limit)) return 0;
	return Math.min(Math.max((used / limit) * 100, 0), 100);
}

// Warning from USAGE_WARNING_PERCENT, destructive once the limit is reached.
export function usageSeverity(used: number, limit: number): UsageSeverity {
	if (!Number.isFinite(used) || !isFiniteLimit(limit)) return "normal";
	const ratio = (used / limit) * 100;
	if (ratio >= 100) return "destructive";
	if (ratio >= USAGE_WARNING_PERCENT) return "warning";
	return "normal";
}

// A balance window with no limit reports what is left rather than a used share.
export function isBalanceWindow(window: UsageWindow): boolean {
	return window.name === "balance" && window.limit === 0;
}

export function windowUsageText(window: UsageWindow): WindowUsageText {
	if (isBalanceWindow(window)) return { kind: "remaining", amount: window.used, unit: window.unit };
	return { kind: "usage", used: window.used, limit: window.limit, unit: window.unit };
}

// Provider reset times are zero-valued (year 1) when the window has no reset.
export function hasResetTime(resetAt: string): boolean {
	const date = new Date(resetAt);
	return !Number.isNaN(date.getTime()) && date.getUTCFullYear() > 1;
}

export function budgetStatusKind(budget: Pick<UsageStatus, "exhausted" | "refresh_failed" | "snapshot">): BudgetStatusKind {
	if (budget.exhausted) return "exhausted";
	if (budget.refresh_failed) return "refreshFailed";
	if (!budget.snapshot) return "awaitingUsage";
	return "active";
}

export function budgetKeyLabel(budget: Pick<RegisteredBudget, "key_name" | "key_id">): string {
	return budget.key_name || budget.key_id;
}

export type AutoBudgetFilters = { provider?: string; search?: string; scope?: string };

// The model-limits filters threaded through automatic budgets. They are
// per-provider-key limits, so an active scope filter never matches them, and
// only enabled budgets render as rows.
export function filterAutoBudgets(budgets: RegisteredBudget[], filters: AutoBudgetFilters = {}): RegisteredBudget[] {
	if (filters.scope) return [];
	const search = filters.search?.trim().toLowerCase();
	return budgets.filter((budget) => {
		if (!budget.enabled) return false;
		if (filters.provider && budget.provider !== filters.provider) return false;
		if (!search) return true;
		const source = budget.source || budget.snapshot?.source || "";
		const haystacks = [
			budget.key_name,
			budget.key_id,
			budget.provider,
			source,
			...(budget.snapshot?.windows.map((window) => window.name) ?? []),
		];
		return haystacks.some((value) => value?.toLowerCase().includes(search));
	});
}