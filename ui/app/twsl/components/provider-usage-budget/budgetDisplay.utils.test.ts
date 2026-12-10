import { describe, expect, it } from "vitest";
import {
	budgetKeyLabel,
	budgetStatusKind,
	hasResetTime,
	isBalanceWindow,
	usagePercentage,
	usageSeverity,
	windowUsageText,
} from "./budgetDisplay.utils";
import type { UsageWindow } from "./providerUsageBudgetApi";

const window = (overrides: Partial<UsageWindow> = {}): UsageWindow => ({
	name: "daily",
	used: 0,
	limit: 100,
	unit: "USD",
	status: "",
	reset_at: "0001-01-01T00:00:00Z",
	...overrides,
});

describe("usagePercentage", () => {
	it("returns the used share of the limit", () => {
		expect(usagePercentage(25, 100)).toBe(25);
	});

	it("clamps to 0-100", () => {
		expect(usagePercentage(150, 100)).toBe(100);
		expect(usagePercentage(-5, 100)).toBe(0);
	});

	it("returns 0 without a usable limit", () => {
		expect(usagePercentage(10, 0)).toBe(0);
		expect(usagePercentage(10, -1)).toBe(0);
		expect(usagePercentage(Number.NaN, 100)).toBe(0);
	});
});

describe("usageSeverity", () => {
	it("is normal below 80 percent", () => {
		expect(usageSeverity(79, 100)).toBe("normal");
	});

	it("is warning from 80 percent", () => {
		expect(usageSeverity(80, 100)).toBe("warning");
		expect(usageSeverity(99.9, 100)).toBe("warning");
	});

	it("is destructive from 100 percent", () => {
		expect(usageSeverity(100, 100)).toBe("destructive");
		expect(usageSeverity(120, 100)).toBe("destructive");
	});

	it("is normal without a limit", () => {
		expect(usageSeverity(500, 0)).toBe("normal");
	});
});

describe("isBalanceWindow and windowUsageText", () => {
	it("treats a balance window without a limit as remaining", () => {
		const balance = window({ name: "balance", used: 12.5, limit: 0, unit: "USD" });
		expect(isBalanceWindow(balance)).toBe(true);
		expect(windowUsageText(balance)).toEqual({ kind: "remaining", amount: 12.5, unit: "USD" });
	});

	it("keeps a balance window with a limit as usage", () => {
		const balance = window({ name: "balance", used: 3, limit: 10 });
		expect(isBalanceWindow(balance)).toBe(false);
		expect(windowUsageText(balance)).toEqual({ kind: "usage", used: 3, limit: 10, unit: "USD" });
	});

	it("reports usage for a normal window", () => {
		expect(windowUsageText(window({ used: 4, limit: 10, unit: "tokens" }))).toEqual({
			kind: "usage",
			used: 4,
			limit: 10,
			unit: "tokens",
		});
	});
});

describe("hasResetTime", () => {
	it("is false for the zero time", () => {
		expect(hasResetTime("0001-01-01T00:00:00Z")).toBe(false);
	});

	it("is true for a real reset time", () => {
		expect(hasResetTime("2026-12-08T00:00:00Z")).toBe(true);
	});

	it("is false for an unparseable value", () => {
		expect(hasResetTime("not a date")).toBe(false);
	});
});

describe("budgetStatusKind", () => {
	it("prefers exhausted over the other states", () => {
		expect(budgetStatusKind({ exhausted: true, refresh_failed: true, snapshot: undefined })).toBe("exhausted");
	});

	it("reports refresh failures next", () => {
		expect(budgetStatusKind({ refresh_failed: true, snapshot: undefined })).toBe("refreshFailed");
	});

	it("waits for usage until a snapshot exists", () => {
		expect(budgetStatusKind({ snapshot: undefined })).toBe("awaitingUsage");
	});

	it("is active with a snapshot", () => {
		expect(
			budgetStatusKind({
				snapshot: { source: "api", fetched_at: "2026-12-07T00:00:00Z", windows: [] },
			}),
		).toBe("active");
	});
});

describe("budgetKeyLabel", () => {
	it("uses the key name and falls back to the key id", () => {
		expect(budgetKeyLabel({ key_name: "primary", key_id: "k1" })).toBe("primary");
		expect(budgetKeyLabel({ key_name: "", key_id: "k1" })).toBe("k1");
	});
});