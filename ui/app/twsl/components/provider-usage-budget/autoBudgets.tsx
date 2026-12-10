import { Badge } from "@/components/ui/badge";
import { getLocale } from "@/lib/i18n";
import { dateFnsLocale } from "@/lib/i18n/dateLocale";
import { ProviderIconType, RenderProviderIcon } from "@/lib/constants/icons";
import { ProviderLabels, ProviderName } from "@/lib/constants/logs";
import { formatDistanceToNow } from "date-fns";
import { useTranslation } from "react-i18next";
import { BudgetDeleteButton, BudgetWindows } from "./budgetWindows";
import { budgetKeyLabel, budgetStatusKind, hasResetTime, type BudgetStatusKind } from "./budgetDisplay.utils";
import { useListAutoBudgetsQuery, type RegisteredBudget } from "./providerUsageBudgetApi";

const AUTO_BUDGETS_POLL_MS = 5000;

const modeLabelKeys = {
	mirror: "modeMirror",
	usage: "modeUsage",
	remaining: "modeRemaining",
	prepaid: "modePrepaid",
} as const;

const statusBadge: Record<
	BudgetStatusKind,
	{
		variant: "destructive" | "warning" | "secondary" | "success";
		labelKey: "statusExhausted" | "statusRefreshFailed" | "statusAwaitingUsage" | "statusActive";
	}
> = {
	exhausted: { variant: "destructive", labelKey: "statusExhausted" },
	refreshFailed: { variant: "warning", labelKey: "statusRefreshFailed" },
	awaitingUsage: { variant: "secondary", labelKey: "statusAwaitingUsage" },
	active: { variant: "success", labelKey: "statusActive" },
};

// Budgets registered from provider-reported usage. Renders nothing while loading, on error, or when empty.
export function AutoBudgetsSection() {
	const { t } = useTranslation("twsl");
	const { currentData, isError } = useListAutoBudgetsQuery(undefined, {
		pollingInterval: AUTO_BUDGETS_POLL_MS,
		refetchOnMountOrArgChange: true,
	});
	if (isError || !currentData || currentData.length === 0) return null;
	return (
		<section data-testid="auto-budgets-section" aria-labelledby="auto-budgets-title" className="mb-4 shrink-0 space-y-3">
			<div className="space-y-1">
				<h2 id="auto-budgets-title" className="text-base font-medium">
					{t("autoBudgetsTitle")}
				</h2>
				<p className="text-muted-foreground text-sm">{t("autoBudgetsDescription")}</p>
			</div>
			<div className="grid gap-3">
				{currentData.map((budget) => (
					<AutoBudgetCard key={budget.key_id} budget={budget} />
				))}
			</div>
		</section>
	);
}

function AutoBudgetCard({ budget }: { budget: RegisteredBudget }) {
	const { t } = useTranslation("twsl");
	const locale = getLocale();
	const status = statusBadge[budgetStatusKind(budget)];
	const providerLabel = ProviderLabels[budget.provider as ProviderName] ?? budget.provider;
	const source = budget.source || budget.snapshot?.source;
	const fetchedAt = budget.snapshot?.fetched_at;
	const relative = (value: string) => formatDistanceToNow(new Date(value), { addSuffix: true, locale: dateFnsLocale(locale) });

	return (
		<article data-testid="auto-budget-row" data-key-id={budget.key_id} className="space-y-3 rounded-md border p-4">
			<header className="flex flex-wrap items-start justify-between gap-3">
				<div className="flex min-w-0 flex-col gap-1.5">
					<div className="text-muted-foreground flex items-center gap-2 text-xs">
						<RenderProviderIcon provider={budget.provider as ProviderIconType} size="sm" className="h-4 w-4" />
						<span>{providerLabel}</span>
					</div>
					<div className="flex flex-wrap items-center gap-2">
						<h3 className="truncate font-medium">{budgetKeyLabel(budget)}</h3>
						<Badge variant="outline" data-testid="auto-budget-badge">
							{t("automaticBadge")}
						</Badge>
					</div>
					<div className="text-muted-foreground flex flex-wrap gap-x-3 text-xs">
						{budget.mode && <span>{t(modeLabelKeys[budget.mode])}</span>}
						{budget.usage_type && <span>{t("usageTypeLabel", { type: budget.usage_type })}</span>}
						{source && <span>{t("sourceLabel", { source })}</span>}
					</div>
				</div>
				<div className="flex items-center gap-2">
					<Badge variant={status.variant} data-testid="auto-budget-status">
						{t(status.labelKey)}
					</Badge>
					<BudgetDeleteButton budget={budget} />
				</div>
			</header>

			{budget.refresh_failed && <p className="text-muted-foreground text-sm">{t("refreshFailed")}</p>}
			{!budget.snapshot && !budget.refresh_failed && <p className="text-muted-foreground text-sm">{t("awaitingUsage")}</p>}
			<BudgetWindows status={budget} />

			<footer className="text-muted-foreground flex flex-wrap gap-x-4 gap-y-1 border-t pt-2 text-xs">
				{fetchedAt && hasResetTime(fetchedAt) && <span>{t("fetchedAgo", { time: relative(fetchedAt) })}</span>}
				{!!budget.refresh_interval_seconds && budget.refresh_interval_seconds > 0 && (
					<span>{t("refreshEvery", { seconds: budget.refresh_interval_seconds })}</span>
				)}
				{!!budget.refresh_after_requests && budget.refresh_after_requests > 0 && (
					<span>{t("refreshAfterRequests", { count: budget.refresh_after_requests })}</span>
				)}
			</footer>
		</article>
	);
}