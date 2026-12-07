import { baseApi } from "@/lib/store/apis/baseApi";
import { RotationRule, RotationRulesResponse } from "@/lib/types/rotationGroups";

// URLs are relative to getApiBaseUrl(), which already ends in /api.
export const rotationGroupsApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		listRotationGroups: builder.query<RotationRulesResponse, void>({
			query: () => ({ url: "/rotation-groups" }),
			providesTags: ["RotationGroups"],
		}),
		createRotationGroup: builder.mutation<RotationRule, RotationRule>({
			query: (body) => ({ url: "/rotation-groups", method: "POST", body }),
			invalidatesTags: ["RotationGroups"],
		}),
		updateRotationGroup: builder.mutation<RotationRule, { model: string; data: RotationRule }>({
			query: ({ model, data }) => ({
				url: `/rotation-groups/${encodeURIComponent(model)}`,
				method: "PUT",
				body: data,
			}),
			invalidatesTags: ["RotationGroups"],
		}),
		deleteRotationGroup: builder.mutation<{ status: string }, string>({
			query: (model) => ({
				url: `/rotation-groups/${encodeURIComponent(model)}`,
				method: "DELETE",
			}),
			invalidatesTags: ["RotationGroups"],
		}),
	}),
});

export const {
	useListRotationGroupsQuery,
	useCreateRotationGroupMutation,
	useUpdateRotationGroupMutation,
	useDeleteRotationGroupMutation,
} = rotationGroupsApi;