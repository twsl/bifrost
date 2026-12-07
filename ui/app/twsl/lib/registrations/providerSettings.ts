import { ProviderUsageBudgets, useListProviderUsageBudgetsQuery } from "@/app/twsl/components/provider-usage-budget/useProviderUsageBudget";
import { registerProviderSettingsTab } from "@/lib/registries/providerSettingsTab";
import { useTranslation } from "react-i18next";

registerProviderSettingsTab({
	id: "budgets",
	Content: ProviderUsageBudgets,
	useLabel(provider, open) {
		const { t } = useTranslation("twsl.dev");
		const { currentData } = useListProviderUsageBudgetsQuery(provider, { skip: !open, refetchOnMountOrArgChange: true });
		return currentData === undefined ? undefined : t("budgetsTab");
	},
});