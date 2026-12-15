import { Badge } from "@/components/ui/badge";
import { Progress } from "@/components/ui/progress";
import { TableCell, TableRow } from "@/components/ui/table";
import { PIN_SHADOW_RIGHT } from "@/components/table/columnPinning";
import { getLocale } from "@/lib/i18n";
import { dateFnsLocale } from "@/lib/i18n/dateLocale";
import { ProviderIconType, RenderProviderIcon } from "@/lib/constants/icons";
import { ProviderLabels, ProviderName } from "@/lib/constants/logs";
import { cn } from "@/lib/utils";
import { formatDistanceToNow } from "date-fns";
import { useTranslation } from "react-i18next";
import { BudgetDeleteButton } from "./budgetWindows";
import {
	budgetKeyLabel,
	budgetStatusKind,
	formatBudgetNumber,
	hasResetTime,
	usagePercentage,
	usageSeverity,
	windowUsageText,
	type BudgetStatusKind,
} from "./budgetDisplay.utils";
import { useListAutoBudgetsQuery, type RegisteredBudget, type UsageWindow } from "./providerUsageBudgetApi";

export { filterAutoBudgets } from "./budgetDisplay.utils";

const AUTO_BUDGETS_POLL_MS = 5000;

const modeLabelKeys = {
	mirror: "modeMirror",
	usage: "modeUsage",
	remaining: "modeRemaining",
	prepaid: "modePrepaid",
} as const;

const statusBadge: Record<
	Exclude<BudgetStatusKind, "active">,
	{
		variant: "destructive" | "warning" | "secondary";
		labelKey: "statusExhausted" | "statusRefreshFailed" | "statusAwaitingUsage";
	}
> = {
	exhausted: { variant: "destructive", labelKey: "statusExhausted" },
	refreshFailed: { variant: "warning", labelKey: "statusRefreshFailed" },
	awaitingUsage: { variant: "secondary", labelKey: "statusAwaitingUsage" },
};

// Enabled automatic budgets across every provider, refreshed on the same cadence the
// model-limits table polls its own rows. Loading and error are reported separately so
// the table can tell "no automatic budgets" from "not known yet".
export function useAutoBudgets() {
	const { currentData, isError, isLoading } = useListAutoBudgetsQuery(undefined, {
		pollingInterval: AUTO_BUDGETS_POLL_MS,
		refetchOnMountOrArgChange: true,
	});
	return { budgets: currentData ?? [], isLoading, isError };
}

// One table row per automatic budget, threaded through the model-limits table like any
// other limit: the budget covers every model the key serves, scoped to the key itself.
export function AutoBudgetRows({ budgets }: { budgets: RegisteredBudget[] }) {
	return (
		<>
			{budgets.map((budget) => (
				<AutoBudgetRow key={budget.key_id} budget={budget} />
			))}
		</>
	);
}

function AutoBudgetRow({ budget }: { budget: RegisteredBudget }) {
	const { t } = useTranslation("twsl");
	const { t: tm } = useTranslation("models");
	const locale = getLocale();
	const kind = budgetStatusKind(budget);
	const status = kind === "active" ? null : statusBadge[kind];
	const providerLabel = ProviderLabels[budget.provider as ProviderName] ?? budget.provider;
	const source = budget.source || budget.snapshot?.source;
	const fetchedAt = budget.snapshot?.fetched_at;
	const relative = (value: string) => formatDistanceToNow(new Date(value), { addSuffix: true, locale: dateFnsLocale(locale) });
	const hasRefreshMeta =
		(!!fetchedAt && hasResetTime(fetchedAt)) ||
		(!!budget.refresh_interval_seconds && budget.refresh_interval_seconds > 0) ||
		(!!budget.refresh_after_requests && budget.refresh_after_requests > 0);

	return (
		<TableRow
			data-testid="auto-budget-row"
			data-key-id={budget.key_id}
			className={cn("group transition-colors", budget.exhausted && "bg-red-500/5 hover:bg-red-500/10")}
		>
			<TableCell className="max-w-[280px] py-3">
				<div className="flex flex-col gap-1">
					<div className="flex flex-wrap items-center gap-2">
						<span className="truncate font-mono text-sm font-medium">{tm("modelLimits.allModels")}</span>
						<Badge variant="outline" className="shrink-0 text-[10px]" data-testid="auto-budget-badge">
							{t("automaticBadge")}
						</Badge>
					</div>
					{status && (
						<Badge variant={status.variant} className="w-fit text-xs" data-testid="auto-budget-status">
							{t(status.labelKey)}
						</Badge>
					)}
					{(budget.mode || budget.usage_type || source) && (
						<div className="text-muted-foreground flex flex-wrap gap-x-2 text-xs">
							{budget.mode && <span>{t(modeLabelKeys[budget.mode])}</span>}
							{budget.usage_type && <span>{t("usageTypeLabel", { type: budget.usage_type })}</span>}
							{source && <span>{t("sourceLabel", { source })}</span>}
						</div>
					)}
				</div>
			</TableCell>
			<TableCell>
				<div className="flex items-center gap-2">
					<RenderProviderIcon provider={budget.provider as ProviderIconType} size="sm" className="h-4 w-4" />
					<span className="text-sm">{providerLabel}</span>
				</div>
			</TableCell>
			<TableCell>
				<Badge variant="secondary">{t("scopeProviderKey")}</Badge>
			</TableCell>
			<TableCell>
				<Badge variant="secondary" className="flex max-w-[160px] items-center" title={budgetKeyLabel(budget)}>
					<span className="truncate">{budgetKeyLabel(budget)}</span>
				</Badge>
			</TableCell>
			<TableCell className="min-w-[240px] whitespace-normal">
				<AutoBudgetCell budget={budget} />
				{hasRefreshMeta && (
					<div className="text-muted-foreground mt-1.5 flex flex-wrap gap-x-3 gap-y-0.5 text-[11px]">
						{fetchedAt && hasResetTime(fetchedAt) && <span>{t("fetchedAgo", { time: relative(fetchedAt) })}</span>}
						{!!budget.refresh_interval_seconds && budget.refresh_interval_seconds > 0 && (
							<span>{t("refreshEvery", { seconds: budget.refresh_interval_seconds })}</span>
						)}
						{!!budget.refresh_after_requests && budget.refresh_after_requests > 0 && (
							<span>{t("refreshAfterRequests", { count: budget.refresh_after_requests })}</span>
						)}
					</div>
				)}
			</TableCell>
			<TableCell>
				<span className="text-muted-foreground text-sm">-</span>
			</TableCell>
			<TableCell
				className={cn(
					"group-hover:bg-muted dark:bg-card dark:group-hover:bg-muted sticky right-0 z-20 bg-white text-right",
					PIN_SHADOW_RIGHT,
				)}
				onClick={(e) => e.stopPropagation()}
			>
				<div className="flex items-center justify-center">
					<BudgetDeleteButton budget={budget} />
				</div>
			</TableCell>
		</TableRow>
	);
}

function AutoBudgetCell({ budget }: { budget: RegisteredBudget }) {
	const { t } = useTranslation("twsl");
	const windows = budget.snapshot?.windows ?? [];
	if (windows.length === 0) {
		return <span className="text-muted-foreground text-sm">{budget.refresh_failed ? t("refreshFailed") : t("awaitingUsage")}</span>;
	}
	return (
		<div className="flex flex-col gap-1.5">
			{windows.map((window, index) => (
				<AutoBudgetWindow key={`${window.name}-${window.unit}-${index}`} window={window} />
			))}
		</div>
	);
}

const severityBarClass = {
	normal: "[&>div]:bg-emerald-500/70",
	warning: "[&>div]:bg-amber-500/70",
	destructive: "[&>div]:bg-red-500/70",
} as const;

function AutoBudgetWindow({ window }: { window: UsageWindow }) {
	const { t } = useTranslation("twsl");
	const locale = getLocale();
	const usage = windowUsageText(window);
	const hasLimit = usage.kind === "usage" && usage.limit > 0;
	const percent = usage.kind === "usage" ? usagePercentage(usage.used, usage.limit) : 0;
	const severity = usage.kind === "usage" ? usageSeverity(usage.used, usage.limit) : "normal";

	let usageText: string;
	if (usage.kind === "remaining") {
		usageText = t("remainingBalance", { amount: formatBudgetNumber(usage.amount, locale), unit: usage.unit });
	} else if (usage.limit > 0) {
		usageText = t("windowUsage", {
			used: formatBudgetNumber(usage.used, locale),
			limit: formatBudgetNumber(usage.limit, locale),
			unit: usage.unit,
		}).trim();
	} else {
		usageText = t("windowUsageNoLimit", { used: formatBudgetNumber(usage.used, locale), unit: usage.unit }).trim();
	}

	const showReset = hasResetTime(window.reset_at);
	const resetDate = new Date(window.reset_at);

	return (
		<div className="space-y-1" title={showReset ? resetDate.toLocaleString(locale) : undefined}>
			<div className="flex flex-wrap items-baseline justify-between gap-x-3 text-xs">
				<span className="font-medium">{window.name}</span>
				<span className="flex flex-wrap items-baseline gap-x-2">
					<span className="tabular-nums">{usageText}</span>
					{showReset && (
						<span className="text-muted-foreground">
							{t("windowResetsAt", { time: formatDistanceToNow(resetDate, { addSuffix: true, locale: dateFnsLocale(locale) }) })}
						</span>
					)}
				</span>
			</div>
			{hasLimit && (
				<Progress aria-label={window.name} value={percent} className={cn("bg-muted/70 dark:bg-muted/30 h-1", severityBarClass[severity])} />
			)}
		</div>
	);
}