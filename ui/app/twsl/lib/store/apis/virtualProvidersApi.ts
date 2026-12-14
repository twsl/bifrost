import { baseApi } from "@/lib/store/apis/baseApi";
import type { VirtualProvider, VirtualProvidersResponse } from "@/lib/types/virtualProviders";

// URLs are relative to getApiBaseUrl(), which already ends in /api.
export const virtualProvidersApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		listVirtualProviders: builder.query<VirtualProvidersResponse, void>({
			query: () => ({ url: "/virtual-providers" }),
			providesTags: ["VirtualProviders"],
		}),
		proposeVirtualProvider: builder.query<VirtualProvider, string>({
			query: (blueprint) => ({ url: `/virtual-providers/proposal?blueprint=${encodeURIComponent(blueprint)}` }),
		}),
		createVirtualProvider: builder.mutation<VirtualProvider, VirtualProvider>({
			query: (body) => ({ url: "/virtual-providers", method: "POST", body }),
			invalidatesTags: ["VirtualProviders"],
		}),
		updateVirtualProvider: builder.mutation<VirtualProvider, { name: string; data: VirtualProvider }>({
			query: ({ name, data }) => ({
				url: `/virtual-providers/${encodeURIComponent(name)}`,
				method: "PUT",
				body: data,
			}),
			invalidatesTags: ["VirtualProviders"],
		}),
		deleteVirtualProvider: builder.mutation<{ status: string }, string>({
			query: (name) => ({
				url: `/virtual-providers/${encodeURIComponent(name)}`,
				method: "DELETE",
			}),
			invalidatesTags: ["VirtualProviders"],
		}),
	}),
});

export const {
	useListVirtualProvidersQuery,
	useProposeVirtualProviderQuery,
	useCreateVirtualProviderMutation,
	useUpdateVirtualProviderMutation,
	useDeleteVirtualProviderMutation,
} = virtualProvidersApi;