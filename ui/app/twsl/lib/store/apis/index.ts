// Injected edition API barrel. Imported for its side effects by the OSS store,
// so every edition endpoint is injected into baseApi before first use.
import "./circuitBreakerApi";
import "./rotationGroupsApi";
import "./pluginLogsApi";
import "./ssoApi";

export const scimApi = null;
export const guardrailsApi = null;
export const clusterApi = null;
export const rbacApi = null;
export const auditLogsApi = null;

export const apis = [];

export {
	useListCircuitBreakerPoliciesQuery,
	useGetCircuitBreakerStateQuery,
	useCreateCircuitBreakerPolicyMutation,
	useUpdateCircuitBreakerPolicyMutation,
	useDeleteCircuitBreakerPolicyMutation,
} from "./circuitBreakerApi";

export {
	useListRotationGroupsQuery,
	useCreateRotationGroupMutation,
	useUpdateRotationGroupMutation,
	useDeleteRotationGroupMutation,
} from "./rotationGroupsApi";

export { useGetPluginLogsQuery } from "./pluginLogsApi";

export {
	useGetSSOStatusQuery,
	useGetSSOConfigQuery,
	useUpdateSSOConfigMutation,
	useDiscoverSSOMutation,
	useRefreshSSOSessionMutation,
	useListSSOUsersQuery,
	useGetSSOUserQuery,
	useUpdateSSOUserMutation,
	useDeleteSSOUserMutation,
} from "./ssoApi";
