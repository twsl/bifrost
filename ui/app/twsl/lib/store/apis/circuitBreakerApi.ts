import {
	CircuitBreakerPolicy,
	CircuitBreakerPolicyRequest,
	GetCircuitBreakerPoliciesResponse,
	GetCircuitBreakerRecentHeadersResponse,
	GetCircuitBreakerStateResponse,
} from "@/lib/types/circuitBreaker";
import { baseApi } from "@/lib/store/apis/baseApi";

// URLs are relative to getApiBaseUrl(), which already ends in /api.
export const circuitBreakerApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		listCircuitBreakerPolicies: builder.query<GetCircuitBreakerPoliciesResponse, void>({
			query: () => ({ url: "/circuit-breaker/policies" }),
			providesTags: ["CircuitBreakerPolicies"],
		}),
		getCircuitBreakerState: builder.query<GetCircuitBreakerStateResponse, void>({
			query: () => ({ url: "/circuit-breaker/state" }),
			providesTags: ["CircuitBreakerState"],
		}),
		// Response headers are observed as requests flow, so this is never cached
		// between sheet openings: the editor wants what the model returned lately.
		getCircuitBreakerRecentHeaders: builder.query<GetCircuitBreakerRecentHeadersResponse, { provider: string; model: string }>({
			query: ({ provider, model }) => ({
				url: "/circuit-breaker/recent-headers",
				params: { provider, model },
			}),
			keepUnusedDataFor: 0,
		}),
		createCircuitBreakerPolicy: builder.mutation<CircuitBreakerPolicy, CircuitBreakerPolicyRequest>({
			query: (body) => ({ url: "/circuit-breaker/policies", method: "POST", body }),
			invalidatesTags: ["CircuitBreakerPolicies", "CircuitBreakerState"],
		}),
		updateCircuitBreakerPolicy: builder.mutation<CircuitBreakerPolicy, { name: string; data: CircuitBreakerPolicyRequest }>({
			query: ({ name, data }) => ({
				url: `/circuit-breaker/policies/${encodeURIComponent(name)}`,
				method: "PUT",
				body: data,
			}),
			invalidatesTags: ["CircuitBreakerPolicies", "CircuitBreakerState"],
		}),
		deleteCircuitBreakerPolicy: builder.mutation<{ status: string }, string>({
			query: (name) => ({
				url: `/circuit-breaker/policies/${encodeURIComponent(name)}`,
				method: "DELETE",
			}),
			invalidatesTags: ["CircuitBreakerPolicies", "CircuitBreakerState"],
		}),
	}),
});

export const {
	useListCircuitBreakerPoliciesQuery,
	useGetCircuitBreakerStateQuery,
	useGetCircuitBreakerRecentHeadersQuery,
	useCreateCircuitBreakerPolicyMutation,
	useUpdateCircuitBreakerPolicyMutation,
	useDeleteCircuitBreakerPolicyMutation,
} = circuitBreakerApi;