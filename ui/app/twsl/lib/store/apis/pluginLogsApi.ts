import { baseApi } from "@/lib/store/apis/baseApi";
import type { GetPluginLogsResponse } from "../../types/pluginLogs";

// The endpoint is contributed by the twsl edition server. OSS builds never
// register it, so the page is edition-only and this query is imported only
// from the edition view. URLs are relative to getApiBaseUrl(), which ends in /api.
export const pluginLogsApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		getPluginLogs: builder.query<GetPluginLogsResponse, void>({
			query: () => ({ url: "/plugin-logs" }),
		}),
	}),
});

export const { useGetPluginLogsQuery } = pluginLogsApi;