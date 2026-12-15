import { BudgetEntriesCell, BudgetResetsCell, type BudgetEntry } from "@/components/budgetEntryCells";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdownMenu";
import { TableCell, TableRow } from "@/components/ui/table";
import { PIN_SHADOW_RIGHT } from "@/components/table/columnPinning";
import { getLocale } from "@/lib/i18n";
import { dateFnsLocale } from "@/lib/i18n/dateLocale";
import { ProviderIconType, RenderProviderIcon } from "@/lib/constants/icons";
import { ProviderLabels, ProviderName } from "@/lib/constants/logs";
import { getErrorMessage } from "@/lib/store/apis/baseApi";
import { cn } from "@/lib/utils";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { formatDistanceToNow } from "date-fns";
import { MoreHorizontal, RefreshCw, Trash2 } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { BudgetDeleteDialog } from "./budgetWindows";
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
import { useListAutoBudgetsQuery, useRefreshProviderUsageBudgetMutation, type RegisteredBudget } from "./providerUsageBudgetApi";

export { filterAutoBudgets } from "./budgetDisplay.utils";

const AUTO_BUDGETS_POLL_MS = 5000;

const toTestIdPart = (value: string) =>
	value
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, "-")
		.replace(/^-|-$/g, "");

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
	const kind = budgetStatusKind(budget);
	const status = kind === "active" ? null : statusBadge[kind];
	const providerLabel = ProviderLabels[budget.provider as ProviderName] ?? budget.provider;

	return (
		<TableRow
			data-testid="auto-budget-row"
			data-key-id={budget.key_id}
			className={cn("group transition-colors", budget.exhausted && "bg-red-500/5 hover:bg-red-500/10")}
		>
			<TableCell className="max-w-[280px] py-3">
				<div className="flex flex-col gap-2">
					<span className="truncate font-mono text-sm font-medium">{tm("modelLimits.allModels")}</span>
					{status && (
						<Badge variant={status.variant} className="w-fit text-xs" data-testid="auto-budget-status">
							{t(status.labelKey)}
						</Badge>
					)}
					{(budget.mode || budget.usage_type) && (
						<div className="text-muted-foreground flex flex-wrap gap-x-2 text-xs">
							{budget.mode && <span>{t(modeLabelKeys[budget.mode])}</span>}
							{budget.usage_type && <span>{t("usageTypeLabel", { type: budget.usage_type })}</span>}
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
			<AutoBudgetBudgetCells budget={budget} />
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
					<AutoBudgetActionsMenu budget={budget} />
				</div>
			</TableCell>
		</TableRow>
	);
}

// The row's actions, behind the same overflow menu as a regular model limit:
// refresh the provider usage now, or turn the automatic budget off.
function AutoBudgetActionsMenu({ budget }: { budget: RegisteredBudget }) {
	const { t } = useTranslation("twsl");
	const { t: tm } = useTranslation("models");
	const hasUpdateAccess = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const [isOpen, setIsOpen] = useState(false);
	const [deleteOpen, setDeleteOpen] = useState(false);
	const [refreshBudget, { isLoading: isRefreshing }] = useRefreshProviderUsageBudgetMutation();
	const canDelete = hasUpdateAccess && budget.editable;
	const canRefresh = budget.available && !isRefreshing;

	const handleRefresh = async () => {
		setIsOpen(false);
		try {
			const status = await refreshBudget(budget.key_id).unwrap();
			if (status.refresh_failed) {
				toast.error(t("refreshFailed"));
			} else {
				toast.success(t("budgetRefreshed"));
			}
		} catch (error) {
			toast.error(t("refreshFailed"), { description: getErrorMessage(error) });
		}
	};

	return (
		<>
			<DropdownMenu open={isOpen} onOpenChange={setIsOpen}>
				<DropdownMenuTrigger asChild onClick={(e) => e.stopPropagation()}>
					<Button
						variant="ghost"
						size="icon"
						className="h-8 w-8"
						aria-label={tm("modelLimits.actionsAria", { name: budgetKeyLabel(budget) })}
						data-testid={`auto-budget-button-actions-${toTestIdPart(budgetKeyLabel(budget))}-${toTestIdPart(budget.provider || "all")}`}
					>
						<MoreHorizontal className="h-4 w-4" />
					</Button>
				</DropdownMenuTrigger>
				<DropdownMenuContent align="end">
					<DropdownMenuItem
						className="cursor-pointer"
						data-testid="auto-budget-refresh-btn"
						disabled={!canRefresh}
						onSelect={(e) => {
							e.preventDefault();
							void handleRefresh();
						}}
					>
						<RefreshCw className={cn("h-4 w-4", isRefreshing && "animate-spin")} />
						{t("refreshBudget")}
					</DropdownMenuItem>
					<DropdownMenuItem
						variant="destructive"
						className="cursor-pointer"
						data-testid="auto-budget-delete-btn"
						disabled={!canDelete}
						onSelect={(e) => {
							e.preventDefault();
							setIsOpen(false);
							setDeleteOpen(true);
						}}
					>
						<Trash2 className="h-4 w-4" />
						{t("deleteBudget")}
					</DropdownMenuItem>
				</DropdownMenuContent>
			</DropdownMenu>
			<BudgetDeleteDialog budget={budget} open={deleteOpen} onOpenChange={setDeleteOpen} />
		</>
	);
}

// The budget and resets cells, built from one entry per provider window so each
// line's reset sits in the resets column on the same baseline as its usage. A
// window with no limit or no reset still takes its line in both cells.
function AutoBudgetBudgetCells({ budget }: { budget: RegisteredBudget }) {
	const { t } = useTranslation("twsl");
	const locale = getLocale();
	const windows = budget.snapshot?.windows ?? [];
	if (windows.length === 0) {
		return (
			<>
				<TableCell className="min-w-[260px]">
					<span className="text-muted-foreground text-sm">{budget.refresh_failed ? t("refreshFailed") : t("awaitingUsage")}</span>
				</TableCell>
				<TableCell>
					<BudgetResetsCell entries={[]} />
				</TableCell>
			</>
		);
	}
	const entries: BudgetEntry[] = windows.map((window, index) => {
		const usage = windowUsageText(window);
		const hasLimit = usage.kind === "usage" && usage.limit > 0;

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

		return {
			id: `${window.name}-${window.unit}-${index}`,
			name: window.name,
			usageText,
			percent: hasLimit ? usagePercentage(usage.used, usage.limit) : null,
			severity: hasLimit ? usageSeverity(usage.used, usage.limit) : "normal",
			resetText: showReset ? formatDistanceToNow(resetDate, { addSuffix: true, locale: dateFnsLocale(locale) }) : "",
			resetTitle: showReset ? resetDate.toLocaleString(locale) : undefined,
		};
	});
	return (
		<>
			<TableCell className="min-w-[260px]">
				<BudgetEntriesCell entries={entries} testId="auto-budget-cell" />
			</TableCell>
			<TableCell>
				<BudgetResetsCell entries={entries} testId="auto-budget-resets-cell" />
			</TableCell>
		</>
	);
}