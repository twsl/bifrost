// twsl build registration for the virtual-provider rotation store. Imported for
// its side effects by the page and by the edition registration index.
import { registerRotationGroupsStore } from "@/lib/registries/rotationGroups";
import {
	useCreateRotationGroupMutation,
	useDeleteRotationGroupMutation,
	useListRotationGroupsQuery,
	useUpdateRotationGroupMutation,
} from "@/app/twsl/lib/store/apis/rotationGroupsApi";

registerRotationGroupsStore({
	useListRotationGroupsQuery,
	useCreateRotationGroupMutation,
	useUpdateRotationGroupMutation,
	useDeleteRotationGroupMutation,
});