import { Label } from "@/components/ui/label";
import { Switch } from "@/components/ui/switch";
import { getErrorMessage } from "@/lib/store/apis/baseApi";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { BudgetDeleteButton, BudgetWindows } from "./budgetWindows";
import { budgetKeyLabel } from "./budgetDisplay.utils";
import { providerUsageBudgetApi, type UsageStatus } from "./providerUsageBudgetApi";

export type { RegisteredBudget, UsageStatus, UsageWindow } from "./providerUsageBudgetApi";
export { useListProviderUsageBudgetsQuery } from "./providerUsageBudgetApi";

const api = providerUsageBudgetApi;

export function useProviderUsageBudget(provider: string, keyID: string, creating: boolean, canEdit: boolean) {
	const { t } = useTranslation("twsl");
	const [choice, setChoice] = useState<{ id: string; enabled: boolean }>();
	const { currentData: status, refetch } = api.useGetProviderUsageBudgetQuery(
		{ id: keyID, provider: creating ? provider : undefined },
		{ skip: !keyID, pollingInterval: creating ? 0 : 2000, refetchOnMountOrArgChange: true },
	);
	const [savePreference] = api.useSetProviderUsageBudgetMutation();
	const enabled = (choice?.id === keyID ? choice.enabled : undefined) ?? status?.enabled ?? false;
	const canToggle = canEdit && status?.editable === true && status.available && status.provider_enabled === true;
	const dirty = canToggle && enabled !== status.enabled;
	const description = !status
		? ""
		: !status.provider_enabled
			? t("keyNeedsProviderEnabled")
			: !status.available
				? t("noSourceDetail")
				: t("help");

	return {
		dirty,
		save: async (id: string) => {
			if (!dirty) return;
			try {
				await savePreference({ id, enabled }).unwrap();
				setChoice(undefined);
				if (!creating) void refetch();
			} catch (error) {
				toast.error(t("saveFailed"), { description: getErrorMessage(error) });
				throw error;
			}
		},
		panel: status?.supported ? (
			<div className="space-y-3">
				<div className="flex flex-row items-center justify-between gap-4 rounded-sm border p-2">
					<div className="space-y-1.5">
						<Label htmlFor="apikey-usage-budget-switch">{t("title")}</Label>
						<p className="text-muted-foreground text-sm">{description}</p>
					</div>
					<Switch
						id="apikey-usage-budget-switch"
						data-testid="apikey-usage-budget-switch"
						checked={enabled}
						disabled={!canToggle}
						onCheckedChange={(checked) => setChoice({ id: keyID, enabled: checked })}
					/>
				</div>
				{status.refresh_failed && <p className="text-muted-foreground text-sm">{t("refreshFailed")}</p>}
				{enabled && <BudgetWindows status={status} />}
			</div>
		) : null,
	};
}

export function ProviderUsageBudgetToggle({ provider }: { provider: string }) {
	const { t } = useTranslation("twsl");
	const hasUpdateProviderAccess = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const { currentData: settings, isError } = api.useGetProviderUsageBudgetSettingsQuery(provider, { refetchOnMountOrArgChange: true });
	const [saveSettings, { isLoading }] = api.useSetProviderUsageBudgetSettingsMutation();
	if (!settings || isError || !settings.supported) return null;

	const canToggle = hasUpdateProviderAccess && settings.editable && !isLoading;
	const onCheckedChange = async (enabled: boolean) => {
		try {
			await saveSettings({ provider, enabled }).unwrap();
			toast.success(t("providerSettingsSaved"));
		} catch (error) {
			toast.error(t("saveFailed"), { description: getErrorMessage(error) });
		}
	};

	return (
		<div className="space-y-2 rounded-md border p-4">
			<div className="flex items-center justify-between gap-4">
				<div className="space-y-1">
					<Label htmlFor="provider-usage-budget-toggle" className="text-sm font-medium">
						{t("providerTitle")}
					</Label>
					<p className="text-muted-foreground text-xs">{t("providerHelp")}</p>
				</div>
				<Switch
					id="provider-usage-budget-toggle"
					data-testid="provider-usage-budget-toggle"
					checked={settings.enabled}
					disabled={!canToggle}
					onCheckedChange={onCheckedChange}
				/>
			</div>
			{settings.enabled && !settings.available && <p className="text-muted-foreground text-xs">{t("noSourceDetail")}</p>}
		</div>
	);
}

export function ProviderUsageBudgets({ provider }: { provider: string }) {
	const { t } = useTranslation("twsl");
	const { currentData, isError } = api.useListProviderUsageBudgetsQuery(provider, {
		pollingInterval: 2000,
		refetchOnMountOrArgChange: true,
	});
	if (isError && !currentData) return <p role="alert">{t("refreshFailed")}</p>;
	if (!currentData) return null;
	if (currentData.length === 0) return <p className="text-muted-foreground text-sm">{t("noProviderKeys")}</p>;
	return (
		<div data-testid="registered-provider-budgets" className="space-y-3">
			{currentData.map((budget) => (
				<section key={budget.key_id} data-testid="provider-budget-row" className="space-y-2 rounded-md border p-4">
					<div className="flex flex-wrap items-center justify-between gap-2">
						<h3 className="font-medium">{budgetKeyLabel(budget)}</h3>
						<div className="flex items-center gap-2">
							<span className="text-muted-foreground text-sm">
								{budget.enabled && budget.available
									? budget.mode === "prepaid"
										? t("prepaid")
										: t("title")
									: budget.enabled
										? t("noSource")
										: budget.available
											? t("notEnabled")
											: t("noSource")}
							</span>
							{budget.enabled && <BudgetDeleteButton budget={budget} testId="provider-budget-delete-btn" />}
						</div>
					</div>
					{budget.refresh_failed && <p className="text-muted-foreground text-sm">{t("refreshFailed")}</p>}
					{budget.enabled && !budget.snapshot && !budget.refresh_failed && (
						<p className="text-muted-foreground text-sm">{t("awaitingUsage")}</p>
					)}
					{budget.enabled && <BudgetWindows status={budget} />}
				</section>
			))}
		</div>
	);
}