// twsl build registration for the virtual provider store. Imported for its side
// effects by the providers page and by the edition registration index.
import { registerVirtualProvidersStore } from "@/lib/registries/virtualProviders";
import {
	useCreateVirtualProviderMutation,
	useDeleteVirtualProviderMutation,
	useListVirtualProvidersQuery,
	useProposeVirtualProviderQuery,
	useRefreshVirtualProviderModelsMutation,
	useUpdateVirtualProviderMutation,
} from "@/app/twsl/lib/store/apis/virtualProvidersApi";

registerVirtualProvidersStore({
	useListVirtualProvidersQuery,
	useProposeVirtualProviderQuery,
	useCreateVirtualProviderMutation,
	useUpdateVirtualProviderMutation,
	useRefreshVirtualProviderModelsMutation,
	useDeleteVirtualProviderMutation,
});