import { Checkbox } from "@/components/ui/checkbox";
import { baseApi } from "@/lib/store/apis/baseApi";
import { getErrorMessage } from "@/lib/store";
import { useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

type UsageStatus = {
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

const api = baseApi.injectEndpoints({
	endpoints: (builder) => ({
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
		{ skip: !keyID, pollingInterval: creating ? 0 : 5000 },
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
				{status.snapshot?.windows.map((window) => (
					<div key={window.name} className="flex flex-wrap gap-x-3 text-sm">
						<span className="font-medium">{window.name}</span>
						<span>
							{window.used}
							{window.limit > 0 ? ` / ${window.limit}` : ""} {window.unit}
						</span>
						<span>{window.status}</span>
						{new Date(window.reset_at).getUTCFullYear() > 1 && <span>{new Date(window.reset_at).toLocaleString()}</span>}
					</div>
				))}
			</section>
		),
	};
}