// Side-effect import through the edition alias: fills the rotation registry
// before the view first renders.
import "@enterprise/lib/registrations/rotationGroups";
import RotationGroupsView from "@enterprise/components/rotation-groups/rotationGroupsView";

export default function RotationGroupsPage() {
	return (
		<div className="no-padding-parent w-full p-4">
			<RotationGroupsView />
		</div>
	);
}