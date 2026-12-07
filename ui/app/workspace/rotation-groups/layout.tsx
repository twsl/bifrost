import { createFileRoute, Outlet, useChildMatches } from "@tanstack/react-router";
import { NoPermissionView } from "@/components/noPermissionView";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import RotationGroupsPage from "./page";

function RouteComponent() {
	const hasAccess = useRbac(RbacResource.RoutingRules, RbacOperation.View);
	const childMatches = useChildMatches();
	if (!hasAccess) {
		return <NoPermissionView entity="virtual providers" />;
	}
	return childMatches.length === 0 ? <RotationGroupsPage /> : <Outlet />;
}

export const Route = createFileRoute("/workspace/rotation-groups")({
	component: RouteComponent,
});