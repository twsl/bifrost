import FullPageLoader from "@/components/fullPageLoader";
import PageTitle from "@/components/pageTitle";
import { LoadErrorView } from "@/components/loadErrorView";
import {
	AlertDialog,
	AlertDialogAction,
	AlertDialogCancel,
	AlertDialogContent,
	AlertDialogDescription,
	AlertDialogFooter,
	AlertDialogHeader,
	AlertDialogTitle,
} from "@/components/ui/alertDialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdownMenu";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { getLocale } from "@/lib/i18n";
import { getRotationGroupsStore, type RotationGroupsStore } from "@/lib/registries/rotationGroups";
import { getErrorMessage } from "@/lib/store";
import type { RotationRule } from "@/lib/types/rotationGroups";
import { showLoadError } from "@/lib/utils/loadError";
import { useActionParam } from "@/hooks/useActionParam";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { Link } from "@tanstack/react-router";
import { MoreHorizontal, Pencil, Trash2 } from "lucide-react";
import { useMemo, useState } from "react";
import { Trans, useTranslation } from "react-i18next";
import { toast } from "sonner";
import { RotationGroupsSheet } from "./rotationGroupsSheet";

export default function RotationGroupsView() {
	const store = getRotationGroupsStore();
	return store ? <RotationGroupsViewWithStore store={store} /> : null;
}

function RotationGroupsViewWithStore({ store }: { store: RotationGroupsStore }) {
	const { t } = useTranslation("twsl");
	const { t: tCommon } = useTranslation("common");
	const { t: tShell } = useTranslation("shell");
	const { data, isLoading, error } = store.useListRotationGroupsQuery(undefined);
	const [deleteRule] = store.useDeleteRotationGroupMutation();
	const [sheetOpen, setSheetOpen] = useState(false);
	const [editing, setEditing] = useState<RotationRule | null>(null);
	const [deleteTarget, setDeleteTarget] = useState<RotationRule | null>(null);
	const [deleting, setDeleting] = useState(false);

	const canCreate = useRbac(RbacResource.RoutingRules, RbacOperation.Create);
	const canUpdate = useRbac(RbacResource.RoutingRules, RbacOperation.Update);
	const canDelete = useRbac(RbacResource.RoutingRules, RbacOperation.Delete);

	const rules = useMemo(() => data?.rules ?? [], [data]);
	const openCreate = () => {
		setEditing(null);
		setSheetOpen(true);
	};
	useActionParam("create", openCreate, { isOpen: sheetOpen, enabled: canCreate });

	const handleDelete = async () => {
		if (!deleteTarget) return;
		setDeleting(true);
		try {
			await deleteRule(deleteTarget.model).unwrap();
			toast.success(t("rotationGroups.deleted"));
			setDeleteTarget(null);
		} catch (err) {
			toast.error(getErrorMessage(err));
		} finally {
			setDeleting(false);
		}
	};

	return (
		<div className="space-y-4">
			<PageTitle title={t("rotationGroups.title")}>{t("rotationGroups.description")}</PageTitle>
			{showLoadError(error, data) && <LoadErrorView entity={t("rotationGroups.title")} error={error} />}
			{isLoading && <FullPageLoader />}
			{!isLoading && !showLoadError(error, data) && (
				<>
					<div className="flex justify-end">
						<Button onClick={openCreate} disabled={!canCreate} data-testid="create-rotation-group-btn">
							{t("rotationGroups.add")}
						</Button>
					</div>
					{rules.length === 0 ? (
						<p className="text-muted-foreground text-sm" data-testid="rotation-groups-empty">
							{t("rotationGroups.empty")}
						</p>
					) : (
						<div className="overflow-auto rounded-sm border">
							<Table data-testid="rotation-groups-table">
								<TableHeader className="bg-muted sticky top-0 z-10">
									<TableRow>
										<TableHead>{t("rotationGroups.columns.alias")}</TableHead>
										<TableHead>{t("rotationGroups.columns.ruleStrategy")}</TableHead>
										<TableHead>{t("rotationGroups.columns.groups")}</TableHead>
										<TableHead>{t("rotationGroups.columns.members")}</TableHead>
										<TableHead>{t("rotationGroups.columns.rotation")}</TableHead>
										<TableHead className="text-right">{t("rotationGroups.columns.actions")}</TableHead>
									</TableRow>
								</TableHeader>
								<TableBody>
									{rules.map((rule) => (
										<TableRow key={rule.model} data-testid={`rotation-groups-row-${rule.model}`}>
											<TableCell className="font-medium">{rule.model}</TableCell>
											<TableCell>
												<Badge variant="secondary">
													{rule.strategy === "weighted" ? t("rotationGroups.weighted") : t("rotationGroups.ordered")}
												</Badge>
											</TableCell>
											<TableCell>{rule.groups.length}</TableCell>
											<TableCell>{rule.groups.reduce((sum, group) => sum + group.members.length, 0)}</TableCell>
											<TableCell>
												<div className="flex flex-wrap gap-1.5">
													{rule.groups
														.flatMap((group) => group.members)
														.slice(0, 6)
														.map((member, index) => (
															<Badge
																key={`${member.provider}-${member.model}-${member.key_name ?? ""}-${index}`}
																variant="outline"
																data-testid={`rotation-chain-${rule.model}-${index}`}
															>
																{member.provider} / {member.model}
																{member.key_name ? ` · ${member.key_name}` : ""}
															</Badge>
														))}
												</div>
											</TableCell>
											<TableCell className="text-right">
												<DropdownMenu>
													<DropdownMenuTrigger asChild>
														<Button
															variant="ghost"
															size="icon"
															aria-label={t("rotationGroups.actionsAria")}
															data-testid={`rotation-actions-${rule.model}`}
														>
															<MoreHorizontal className="h-4 w-4" />
														</Button>
													</DropdownMenuTrigger>
													<DropdownMenuContent align="end">
														<DropdownMenuItem
															className="cursor-pointer"
															disabled={!canUpdate}
															onClick={() => {
																setEditing(rule);
																setSheetOpen(true);
															}}
															data-testid={`rotation-edit-${rule.model}`}
														>
															<Pencil className="mr-2 h-4 w-4" />
															{tCommon("edit")}
														</DropdownMenuItem>
														<DropdownMenuItem
															className="text-destructive cursor-pointer"
															disabled={!canDelete}
															onClick={() => setDeleteTarget(rule)}
															data-testid={`rotation-delete-${rule.model}`}
														>
															<Trash2 className="mr-2 h-4 w-4" />
															{tCommon("delete")}
														</DropdownMenuItem>
													</DropdownMenuContent>
												</DropdownMenu>
											</TableCell>
										</TableRow>
									))}
								</TableBody>
							</Table>
						</div>
					)}
					<p className="text-muted-foreground text-xs">{t("rotationGroups.hint", { at: new Date().toLocaleString(getLocale()) })}</p>
					{/* Related settings stay in their own sections; this page only combines the rotation view. */}
					<div className="flex flex-wrap gap-2" data-testid="rotation-related-links">
						<Button variant="outline" size="sm" asChild>
							<Link to="/workspace/providers">{tShell("nav.modelProviders")}</Link>
						</Button>
						<Button variant="outline" size="sm" asChild>
							<Link to="/workspace/model-limits">{tShell("nav.budgetsLimits")}</Link>
						</Button>
						<Button variant="outline" size="sm" asChild>
							<Link to="/workspace/routing-rules">{tShell("nav.routingRules")}</Link>
						</Button>
						<Button variant="outline" size="sm" asChild>
							<Link to="/workspace/circuit-breaker">{tShell("nav.circuitBreaker")}</Link>
						</Button>
					</div>
				</>
			)}

			<RotationGroupsSheet open={sheetOpen} rule={editing} onClose={() => setSheetOpen(false)} />

			<AlertDialog open={!!deleteTarget} onOpenChange={(open) => !open && setDeleteTarget(null)}>
				<AlertDialogContent data-testid="rotation-delete-dialog">
					<AlertDialogHeader>
						<AlertDialogTitle>{t("rotationGroups.deleteTitle")}</AlertDialogTitle>
						<AlertDialogDescription>
							<Trans t={t} i18nKey="rotationGroups.deleteDescription" values={{ name: deleteTarget?.model }} components={{ b0: <b /> }} />
						</AlertDialogDescription>
					</AlertDialogHeader>
					<AlertDialogFooter>
						<AlertDialogCancel data-testid="rotation-delete-cancel-btn">{tCommon("cancel")}</AlertDialogCancel>
						<AlertDialogAction onClick={() => void handleDelete()} disabled={deleting} data-testid="rotation-delete-confirm-btn">
							{deleting ? t("rotationGroups.deleting") : tCommon("delete")}
						</AlertDialogAction>
					</AlertDialogFooter>
				</AlertDialogContent>
			</AlertDialog>
		</div>
	);
}