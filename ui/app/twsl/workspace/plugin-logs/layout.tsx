import { createFileRoute } from "@tanstack/react-router";
import { NoPermissionView } from "@/components/noPermissionView";
import { RbacOperation, RbacResource, useRbac } from "../../lib";
import PluginLogsPage from "./page";

function RouteComponent() {
	const hasAccess = useRbac(RbacResource.Plugins, RbacOperation.View);
	if (!hasAccess) return <NoPermissionView entity="plugin logs" />;
	return <PluginLogsPage />;
}

export const Route = createFileRoute("/twsl/workspace/plugin-logs")({
	component: RouteComponent,
});