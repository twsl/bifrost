import {
	AlertDialog,
	AlertDialogAction,
	AlertDialogCancel,
	AlertDialogContent,
	AlertDialogDescription,
	AlertDialogFooter,
	AlertDialogHeader,
	AlertDialogTitle,
} from "@/components/ui/alertDialog";
import { Button } from "@/components/ui/button";
import { getLocale } from "@/lib/i18n";
import { dateFnsLocale } from "@/lib/i18n/dateLocale";
import { getErrorMessage } from "@/lib/store/apis/baseApi";
import { cn } from "@/lib/utils";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { formatDistanceToNow } from "date-fns";
import { Trash2 } from "lucide-react";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import {
	budgetKeyLabel,
	formatBudgetNumber,
	hasResetTime,
	usagePercentage,
	usageSeverity,
	windowUsageText,
	type UsageSeverity,
} from "./budgetDisplay.utils";
import { providerUsageBudgetApi, type RegisteredBudget, type UsageStatus, type UsageWindow } from "./providerUsageBudgetApi";

const severityBarClass: Record<UsageSeverity, string> = {
	normal: "bg-primary",
	warning: "bg-yellow-500",
	destructive: "bg-red-600",
};

export function BudgetWindows({ status }: { status: UsageStatus }) {
	const windows = status.snapshot?.windows ?? [];
	if (windows.length === 0) return null;
	return (
		<ul className="space-y-3" data-testid="budget-windows">
			{windows.map((window, index) => (
				<BudgetWindowRow key={`${window.name}-${window.unit}-${index}`} window={window} />
			))}
		</ul>
	);
}

function BudgetWindowRow({ window }: { window: UsageWindow }) {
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

	const resetDate = new Date(window.reset_at);
	const showReset = hasResetTime(window.reset_at);

	return (
		<li data-testid="budget-window" className="space-y-1.5 text-sm">
			<div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
				<span className="font-medium">{window.name}</span>
				<span className="tabular-nums">{usageText}</span>
			</div>
			{hasLimit && (
				<div
					role="progressbar"
					aria-label={window.name}
					aria-valuemin={0}
					aria-valuemax={100}
					aria-valuenow={Math.round(percent)}
					data-testid="budget-window-progress"
					className="bg-primary/20 relative h-2 w-full overflow-hidden rounded-full"
				>
					<div className={cn("h-full rounded-full transition-all", severityBarClass[severity])} style={{ width: `${percent}%` }} />
				</div>
			)}
			{(window.status || showReset) && (
				<div className="text-muted-foreground flex flex-wrap gap-x-3 text-xs">
					{window.status && <span>{window.status}</span>}
					{showReset && (
						<span title={resetDate.toLocaleString(locale)}>
							{t("windowResetsAt", { time: formatDistanceToNow(resetDate, { addSuffix: true, locale: dateFnsLocale(locale) }) })}
						</span>
					)}
				</div>
			)}
		</li>
	);
}

type BudgetDeleteButtonProps = {
	budget: Pick<RegisteredBudget, "key_id" | "key_name" | "editable">;
	testId?: string;
};

// The confirmation for turning off a key's usage-synced budget switch, driven
// by the caller so a dropdown menu item can open it the same way the standalone
// delete button does.
export function BudgetDeleteDialog({
	budget,
	open,
	onOpenChange,
}: {
	budget: Pick<RegisteredBudget, "key_id" | "key_name" | "editable">;
	open: boolean;
	onOpenChange: (open: boolean) => void;
}) {
	const { t } = useTranslation("twsl");
	const hasUpdateAccess = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const [deleteBudget, { isLoading }] = providerUsageBudgetApi.useDeleteProviderUsageBudgetMutation();
	const canDelete = hasUpdateAccess && budget.editable && !isLoading;
	const name = budgetKeyLabel(budget);

	const handleConfirm = async () => {
		try {
			await deleteBudget(budget.key_id).unwrap();
			toast.success(t("budgetDeleted"));
			onOpenChange(false);
		} catch (error) {
			toast.error(t("deleteFailed"), { description: getErrorMessage(error) });
		}
	};

	return (
		<AlertDialog open={open} onOpenChange={onOpenChange}>
			<AlertDialogContent>
				<AlertDialogHeader>
					<AlertDialogTitle>{t("deleteBudgetTitle")}</AlertDialogTitle>
					<AlertDialogDescription>{t("deleteBudgetDescription", { name })}</AlertDialogDescription>
				</AlertDialogHeader>
				<AlertDialogFooter>
					<AlertDialogCancel>{t("deleteBudgetCancel")}</AlertDialogCancel>
					<AlertDialogAction
						data-testid="auto-budget-delete-confirm"
						onClick={() => void handleConfirm()}
						disabled={!canDelete}
						className="bg-red-600 hover:bg-red-700"
					>
						{isLoading ? t("deleteBudgetDeleting") : t("deleteBudgetConfirm")}
					</AlertDialogAction>
				</AlertDialogFooter>
			</AlertDialogContent>
		</AlertDialog>
	);
}

// Turns off the key's usage-synced budget switch after confirmation.
export function BudgetDeleteButton({ budget, testId = "auto-budget-delete-btn" }: BudgetDeleteButtonProps) {
	const { t } = useTranslation("twsl");
	const hasUpdateAccess = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const [open, setOpen] = useState(false);
	const canDelete = hasUpdateAccess && budget.editable;

	return (
		<>
			<Button
				variant="ghost"
				size="icon"
				aria-label={t("deleteBudget")}
				data-testid={testId}
				disabled={!canDelete}
				className="text-muted-foreground hover:text-destructive h-8 w-8"
				onClick={() => setOpen(true)}
			>
				<Trash2 className="h-4 w-4" />
			</Button>
			<BudgetDeleteDialog budget={budget} open={open} onOpenChange={setOpen} />
		</>
	);
}