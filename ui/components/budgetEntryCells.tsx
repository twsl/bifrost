import { Progress } from "@/components/ui/progress";
import { cn } from "@/lib/utils";

export type BudgetEntrySeverity = "normal" | "warning" | "destructive";

/**
 * One budget line, drawn the same way by every modality that lists budgets in a
 * table (an operator-set budget or a provider-reported usage window): an optional
 * name on the left, the usage figure right-aligned, and a severity bar underneath.
 * `percent` is null for a window with no limit (a prepaid balance, an unlimited
 * count): it draws no bar, but the bar's slot is still reserved so every entry in
 * a cell — and the matching line in the resets cell — keeps the same height.
 */
export interface BudgetEntry {
	id: string;
	/** Names what the budget is on (a provider window name). Manual budgets are unnamed. */
	name?: string;
	/** The usage figure, right-aligned so figures line up across rows. */
	usageText: string;
	/** Share of the limit used, 0-100. Null (or omitted) when the entry has no limit. */
	percent?: number | null;
	severity?: BudgetEntrySeverity;
	/** Draws the usage figure in the exhausted color, matching a full bar. */
	usageExhausted?: boolean;
	ariaLabel?: string;
	/** When this entry resets, bare (the resets column header carries the word): a period like "Monthly" or a relative time like "in 17 days". Empty draws "-". */
	resetText?: string;
	/** Full reset stamp for the title tooltip, e.g. the absolute date behind a relative reset. */
	resetTitle?: string;
}

const severityBarClass: Record<BudgetEntrySeverity, string> = {
	normal: "[&>div]:bg-emerald-500/70",
	warning: "[&>div]:bg-amber-500/70",
	destructive: "[&>div]:bg-red-500/70",
};

// The entry block both cells share: a one-line text row (text-xs at leading-4)
// over a bar slot (mt-1.5 + h-1.5). Keeping the block identical in the budget
// cell and the resets cell is what aligns each budget line with its reset.
const entryTextClass = "text-xs leading-4";
const entryBarSlotClass = "mt-1.5 h-1.5";

export function BudgetEntriesCell({ entries, testId }: { entries: BudgetEntry[]; testId?: string }) {
	if (entries.length === 0) {
		return (
			<span className="text-muted-foreground text-sm" data-testid={testId}>
				-
			</span>
		);
	}
	return (
		<div className="min-w-[260px] space-y-2.5" data-testid={testId}>
			{entries.map((entry) => (
				<div key={entry.id} data-testid="budget-entry">
					<div className={cn("flex items-baseline justify-between gap-3", entryTextClass)}>
						<span className="min-w-0 truncate font-medium">{entry.name}</span>
						<span className={cn("shrink-0 tabular-nums", entry.usageExhausted && "text-red-400")}>{entry.usageText}</span>
					</div>
					<div className={entryBarSlotClass}>
						{entry.percent != null ? (
							<Progress
								aria-label={entry.ariaLabel ?? entry.name}
								value={entry.percent}
								className={cn("bg-muted/70 dark:bg-muted/30 h-1.5", severityBarClass[entry.severity ?? "normal"])}
							/>
						) : (
							<div aria-hidden className="h-1.5" />
						)}
					</div>
				</div>
			))}
		</div>
	);
}

export function BudgetResetsCell({ entries, testId }: { entries: BudgetEntry[]; testId?: string }) {
	if (entries.length === 0) {
		return (
			<span className="text-muted-foreground text-sm" data-testid={testId}>
				-
			</span>
		);
	}
	return (
		<div className="space-y-2.5" data-testid={testId}>
			{entries.map((entry) => (
				<div key={entry.id} data-testid="budget-reset-entry">
					<div className={cn("text-muted-foreground truncate", entryTextClass)} title={entry.resetTitle}>
						{entry.resetText ? entry.resetText : "-"}
					</div>
					<div aria-hidden className={entryBarSlotClass} />
				</div>
			))}
		</div>
	);
}