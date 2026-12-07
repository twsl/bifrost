import { baseApi } from "@/lib/store/apis/baseApi";
import { ListSSOUsersResponse, SSOConfig, SSODiscovery, SSOStatus, SSOUser } from "@enterprise/lib/types/sso";

// URLs are relative to getApiBaseUrl(), which already ends in /api.
export const ssoApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		getSSOStatus: builder.query<SSOStatus, void>({
			query: () => ({ url: "/sso/status" }),
			providesTags: ["AuthType"],
		}),
		getSSOConfig: builder.query<SSOConfig, void>({
			query: () => ({ url: "/sso/config" }),
			providesTags: ["Config"],
		}),
		updateSSOConfig: builder.mutation<SSOConfig, SSOConfig>({
			query: (body) => ({ url: "/sso/config", method: "PUT", body }),
			invalidatesTags: ["Config", "AuthType"],
		}),
		discoverSSO: builder.mutation<SSODiscovery, { issuer_url: string; trusted_networks?: string[] }>({
			query: (body) => ({ url: "/sso/discover", method: "POST", body }),
		}),
		refreshSSOSession: builder.mutation<{ refreshed: boolean }, void>({
			query: () => ({ url: "/sso/refresh", method: "POST" }),
		}),
		listSSOUsers: builder.query<ListSSOUsersResponse, void>({
			query: () => ({ url: "/users" }),
			providesTags: ["Users"],
		}),
		getSSOUser: builder.query<SSOUser, number>({
			query: (id) => ({ url: `/users/${id}` }),
			providesTags: (_result, _error, id) => [{ type: "User", id }],
		}),
		updateSSOUser: builder.mutation<SSOUser, { id: number; role?: string; active?: boolean; name?: string }>({
			query: ({ id, ...body }) => ({ url: `/users/${id}`, method: "PATCH", body }),
			invalidatesTags: (_result, _error, { id }) => ["Users", { type: "User", id }],
		}),
		deleteSSOUser: builder.mutation<{ message: string }, number>({
			query: (id) => ({ url: `/users/${id}`, method: "DELETE" }),
			invalidatesTags: ["Users"],
		}),
	}),
});

export const {
	useGetSSOStatusQuery,
	useGetSSOConfigQuery,
	useUpdateSSOConfigMutation,
	useDiscoverSSOMutation,
	useRefreshSSOSessionMutation,
	useListSSOUsersQuery,
	useGetSSOUserQuery,
	useUpdateSSOUserMutation,
	useDeleteSSOUserMutation,
} = ssoApi;