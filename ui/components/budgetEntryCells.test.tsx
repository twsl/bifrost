import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import { BudgetEntriesCell, BudgetResetsCell, type BudgetEntry } from "./budgetEntryCells";

const entries: BudgetEntry[] = [
	{
		id: "monthly",
		name: "monthly",
		usageText: "9 / 100 percent",
		percent: 9,
		severity: "normal",
		resetText: "in 22 days",
		resetTitle: "Mon, Jan 6, 2027, 12:00:00 AM",
	},
	{ id: "balance", name: "balance", usageText: "Remaining: 3.17 USD", percent: null, resetText: "" },
];

const count = (html: string, needle: string) => html.split(needle).length - 1;

describe("BudgetEntriesCell", () => {
	it("draws the name, the right-aligned usage and a bar for a limited entry", () => {
		const html = renderToStaticMarkup(<BudgetEntriesCell entries={entries} />);
		expect(html).toContain("monthly");
		expect(html).toContain("9 / 100 percent");
		expect(html).toContain('data-slot="progress"');
		expect(count(html, 'data-testid="budget-entry"')).toBe(2);
	});

	it("reserves the bar slot for an entry without a limit instead of a bar", () => {
		const html = renderToStaticMarkup(<BudgetEntriesCell entries={entries} />);
		expect(html).toContain("balance");
		expect(html).toContain("Remaining: 3.17 USD");
		// Only the limited entry draws a progress bar; the other keeps the slot.
		expect(count(html, 'data-slot="progress"')).toBe(1);
		expect(count(html, 'aria-hidden="true" class="h-1.5"')).toBe(1);
	});

	it("draws a dash when there are no entries", () => {
		expect(renderToStaticMarkup(<BudgetEntriesCell entries={[]} />)).toContain(">-<");
	});
});

describe("BudgetResetsCell", () => {
	it("draws one reset line per entry, with the absolute stamp as the title", () => {
		const html = renderToStaticMarkup(<BudgetResetsCell entries={entries} />);
		expect(html).toContain("in 22 days");
		expect(html).toContain('title="Mon, Jan 6, 2027, 12:00:00 AM"');
		expect(count(html, 'data-testid="budget-reset-entry"')).toBe(2);
	});

	it("draws a dash for an entry with no reset", () => {
		const html = renderToStaticMarkup(<BudgetResetsCell entries={entries} />);
		expect(html).toContain(">-<");
	});

	it("draws a dash when there are no entries", () => {
		expect(renderToStaticMarkup(<BudgetResetsCell entries={[]} />)).toContain(">-<");
	});
});