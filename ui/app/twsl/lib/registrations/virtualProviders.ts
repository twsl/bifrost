// twsl build registration for the virtual provider store. Imported for its side
// effects by the providers page and by the edition registration index.
import { registerVirtualProvidersStore } from "@/lib/registries/virtualProviders";
import {
	useCreateVirtualProviderMutation,
	useDeleteVirtualProviderMutation,
	useListVirtualProvidersQuery,
	useUpdateVirtualProviderMutation,
} from "@/app/twsl/lib/store/apis/virtualProvidersApi";

registerVirtualProvidersStore({
	useListVirtualProvidersQuery,
	useCreateVirtualProviderMutation,
	useUpdateVirtualProviderMutation,
	useDeleteVirtualProviderMutation,
});