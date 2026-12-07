import { Checkbox } from "@/components/ui/checkbox";
import { baseApi, getErrorMessage } from "@/lib/store/apis/baseApi";
import { getLocale } from "@/lib/i18n";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

type UsageStatus = {
	mode: "" | "mirror" | "usage" | "remaining" | "prepaid";
	exhausted?: boolean;
	available: boolean;
	editable: boolean;
	enabled: boolean;
	refresh_failed?: boolean;
	snapshot?: {
		source: string;
		fetched_at: string;
		windows: {
			name: string;
			used: number;
			limit: number;
			unit: string;
			status: string;
			reset_at: string;
		}[];
	};
};

type RegisteredBudget = UsageStatus & { key_id: string; key_name: string };

const api = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		listProviderUsageBudgets: builder.query<RegisteredBudget[], string>({
			query: (provider) => ({ url: "/provider-usage-budgets", params: { provider } }),
		}),
		getProviderUsageBudget: builder.query<UsageStatus, { id: string; provider?: string }>({
			query: ({ id, provider }) => ({
				url: `/provider-usage-budgets/${encodeURIComponent(id)}`,
				params: provider ? { provider } : undefined,
			}),
		}),
		setProviderUsageBudget: builder.mutation<UsageStatus, { id: string; enabled: boolean }>({
			query: ({ id, enabled }) => ({
				url: `/provider-usage-budgets/${encodeURIComponent(id)}`,
				method: "PUT",
				body: { enabled },
			}),
		}),
	}),
});

export function useProviderUsageBudget(provider: string, keyID: string, creating: boolean, canEdit: boolean) {
	const { t } = useTranslation("twsl.dev");
	const [choice, setChoice] = useState<{ id: string; enabled: boolean }>();
	const { currentData: status, refetch } = api.useGetProviderUsageBudgetQuery(
		{ id: keyID, provider: creating ? provider : undefined },
		{ skip: !keyID, pollingInterval: creating ? 0 : 2000, refetchOnMountOrArgChange: true },
	);
	const [savePreference] = api.useSetProviderUsageBudgetMutation();
	const enabled = (choice?.id === keyID ? choice.enabled : undefined) ?? status?.enabled ?? false;
	const canToggle = canEdit && status?.editable === true && status.available;
	const dirty = canToggle && enabled !== status.enabled;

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
		panel: status && (
			<section className="mt-4 space-y-2 rounded-md border p-4">
				<label className="flex items-center gap-2 font-medium">
					<Checkbox
						checked={enabled}
						disabled={!canToggle}
						onCheckedChange={(checked) => setChoice({ id: keyID, enabled: checked === true })}
					/>
					{t("title")}
				</label>
				<p className="text-muted-foreground text-sm">{t("help")}</p>
				{status.refresh_failed && <p className="text-muted-foreground text-sm">{t("refreshFailed")}</p>}
				{enabled && <BudgetWindows status={status} />}
			</section>
		),
	};
}

export const useListProviderUsageBudgetsQuery = api.useListProviderUsageBudgetsQuery;

export function ProviderUsageBudgets({ provider }: { provider: string }) {
	const { t } = useTranslation("twsl.dev");
	const { currentData, isError } = useListProviderUsageBudgetsQuery(provider, { pollingInterval: 2000, refetchOnMountOrArgChange: true });
	if (isError && !currentData) return <p role="alert">{t("refreshFailed")}</p>;
	if (!currentData) return null;
	if (currentData.length === 0) return <p className="text-muted-foreground text-sm">{t("noProviderKeys")}</p>;
	return (
		<div data-testid="registered-provider-budgets" className="space-y-3">
			{currentData.map((budget) => (
				<section key={budget.key_id} data-testid="provider-budget-row" className="space-y-2 rounded-md border p-4">
					<div className="flex flex-wrap items-center justify-between gap-2">
						<h3 className="font-medium">{budget.key_name || budget.key_id}</h3>
						<span className="text-muted-foreground text-sm">
							{budget.enabled
								? budget.mode === "prepaid"
									? t("prepaid")
									: t("title")
								: budget.available
									? t("notEnabled")
									: t("noSource")}
						</span>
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

function BudgetWindows({ status }: { status: UsageStatus }) {
	const { t } = useTranslation("twsl.dev");
	const locale = getLocale();
	const number = new Intl.NumberFormat(locale, { maximumFractionDigits: 8 });
	return status.snapshot?.windows.map((window, index) => (
		<div key={`${window.name}-${window.unit}-${index}`} className="flex flex-wrap gap-x-3 text-sm">
			<span className="font-medium">{window.name}</span>
			<span>
				{window.name === "balance" && window.limit === 0
					? t("remainingBalance", { amount: number.format(window.used), unit: window.unit })
					: `${number.format(window.used)}${window.limit > 0 ? ` / ${number.format(window.limit)}` : ""} ${window.unit}`}
			</span>
			{window.status && <span>{window.status}</span>}
			{new Date(window.reset_at).getUTCFullYear() > 1 && <span>{new Date(window.reset_at).toLocaleString(locale)}</span>}
		</div>
	));
}