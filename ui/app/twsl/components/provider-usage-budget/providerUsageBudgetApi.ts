import { baseApi } from "@/lib/store/apis/baseApi";

export type UsageWindow = {
	name: string;
	used: number;
	limit: number;
	unit: string;
	status: string;
	reset_at: string;
};

export type UsageStatus = {
	mode: "" | "mirror" | "usage" | "remaining" | "prepaid";
	usage_type?: string;
	source?: string;
	exhausted?: boolean;
	supported: boolean;
	provider_enabled: boolean;
	available: boolean;
	editable: boolean;
	enabled: boolean;
	refresh_failed?: boolean;
	refresh_interval_seconds?: number;
	refresh_after_requests?: number;
	last_attempt_at?: string;
	snapshot?: {
		source: string;
		fetched_at: string;
		windows: UsageWindow[];
	};
	cooldown?: {
		provider: string;
		model?: string;
		key_id: string;
		until: string;
		duration_ms: number;
		source: string;
		status_code?: number;
		observed_at: string;
		failure_class?: string;
	};
};

export type RegisteredBudget = UsageStatus & { provider: string; key_id: string; key_name: string };

export type ProviderUsageBudgetSettings = {
	provider: string;
	supported: boolean;
	available: boolean;
	editable: boolean;
	enabled: boolean;
};

export const providerUsageBudgetApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		listProviderUsageBudgets: builder.query<RegisteredBudget[], string>({
			query: (provider) => ({ url: "/provider-usage-budgets", params: { provider } }),
			providesTags: ["ProviderUsageBudget"],
		}),
		listAutoBudgets: builder.query<RegisteredBudget[], void>({
			query: () => ({ url: "/provider-usage-budgets", params: { enabled: true } }),
			providesTags: ["ProviderUsageBudget"],
		}),
		getProviderUsageBudget: builder.query<UsageStatus, { id: string; provider?: string }>({
			query: ({ id, provider }) => ({
				url: `/provider-usage-budgets/${encodeURIComponent(id)}`,
				params: provider ? { provider } : undefined,
			}),
			providesTags: ["ProviderUsageBudget"],
		}),
		setProviderUsageBudget: builder.mutation<UsageStatus, { id: string; enabled: boolean }>({
			query: ({ id, enabled }) => ({
				url: `/provider-usage-budgets/${encodeURIComponent(id)}`,
				method: "PUT",
				body: { enabled },
			}),
			invalidatesTags: ["ProviderUsageBudget"],
		}),
		refreshProviderUsageBudget: builder.mutation<UsageStatus, string>({
			query: (keyID) => ({
				url: `/provider-usage-budgets/${encodeURIComponent(keyID)}/refresh`,
				method: "POST",
			}),
			invalidatesTags: ["ProviderUsageBudget"],
		}),
		deleteProviderUsageBudget: builder.mutation<UsageStatus, string>({
			query: (keyID) => ({
				url: `/provider-usage-budgets/${encodeURIComponent(keyID)}`,
				method: "DELETE",
			}),
			invalidatesTags: ["ProviderUsageBudget"],
		}),
		getProviderUsageBudgetSettings: builder.query<ProviderUsageBudgetSettings, string>({
			query: (provider) => ({ url: `/provider-usage-budgets/providers/${encodeURIComponent(provider)}` }),
			providesTags: ["ProviderUsageBudget"],
		}),
		setProviderUsageBudgetSettings: builder.mutation<ProviderUsageBudgetSettings, { provider: string; enabled: boolean }>({
			query: ({ provider, enabled }) => ({
				url: `/provider-usage-budgets/providers/${encodeURIComponent(provider)}`,
				method: "PUT",
				body: { enabled },
			}),
			invalidatesTags: ["ProviderUsageBudget"],
		}),
	}),
});

export const {
	useListProviderUsageBudgetsQuery,
	useListAutoBudgetsQuery,
	useGetProviderUsageBudgetQuery,
	useSetProviderUsageBudgetMutation,
	useRefreshProviderUsageBudgetMutation,
	useDeleteProviderUsageBudgetMutation,
	useGetProviderUsageBudgetSettingsQuery,
	useSetProviderUsageBudgetSettingsMutation,
} = providerUsageBudgetApi;