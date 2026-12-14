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
import { CardHeader, CardTitle } from "@/components/ui/card";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdownMenu";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { getLocale } from "@/lib/i18n";
import { useVirtualProviderList, useVirtualProviderUpdate } from "@/lib/registries/virtualProviders";
import { getErrorMessage } from "@/lib/store";
import type {
	VirtualProvider,
	VirtualProviderEntry,
	VirtualProviderEntryLimit,
	VirtualProviderEntryType,
} from "@/lib/types/virtualProviders";
import { cn } from "@/lib/utils";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { DragDropProvider } from "@dnd-kit/react";
import { useSortable } from "@dnd-kit/react/sortable";
import { EllipsisIcon, GripVertical, PencilIcon, PlusIcon, SettingsIcon, Trash2Icon, Waypoints } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { VirtualProviderEntrySheet } from "../dialogs/virtualProviderEntrySheet";
import { VirtualProviderSettingsSheet } from "../dialogs/virtualProviderSettingsSheet";
import {
	buildProviderUpdate,
	deploymentCount,
	deploymentsTitle,
	entryLabel,
	groupMemberCount,
	isEntryReorderable,
	removeEntry,
	reorderEntries,
	showWeightColumn,
	strategyLabelKey,
} from "./virtualProviderView.utils";

/** The entry sheet to show: adding a new entry of a kind, or editing one. Null when closed. */
export type VirtualProviderEntrySheetState = { kind: VirtualProviderEntryType; entryId: string | null } | null;

interface VirtualProviderViewProps {
	provider: VirtualProvider;
	/** Called after the provider is deleted, so the page can select another one. */
	onDeleted: () => void;
}

export default function VirtualProviderView({ provider, onDeleted }: VirtualProviderViewProps) {
	const { t } = useTranslation("models");
	const { t: tCommon } = useTranslation("common");
	const canUpdate = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const canDelete = useRbac(RbacResource.ModelProvider, RbacOperation.Delete);
	const [updateVirtualProvider] = useVirtualProviderUpdate();
	// Limits come and go with traffic, so they are polled while the page is open.
	const { data: list } = useVirtualProviderList({ pollingInterval: 10_000 });
	const limits = list?.limited?.[provider.name];
	const limitOf = (entry: VirtualProviderEntry) => limits?.find((limit) => limit.entry_id === entry.id);

	const [showSettings, setShowSettings] = useState(false);
	const [entrySheet, setEntrySheet] = useState<VirtualProviderEntrySheetState>(null);
	const [deleteEntryTarget, setDeleteEntryTarget] = useState<VirtualProviderEntry | null>(null);
	const [deletingEntry, setDeletingEntry] = useState(false);
	// Order shown while a drag is in progress or being saved. Dropped once the provider is reloaded.
	const [draft, setDraft] = useState<VirtualProviderEntry[] | null>(null);
	const draftRef = useRef<VirtualProviderEntry[] | null>(null);

	useEffect(() => {
		draftRef.current = null;
		setDraft(null);
	}, [provider]);

	const entries = draft ?? provider.entries ?? [];
	const reorderable = isEntryReorderable(provider.strategy) && canUpdate;
	const showWeight = showWeightColumn(provider.strategy);

	const saveEntries = async (next: VirtualProviderEntry[]) => {
		try {
			await updateVirtualProvider({
				name: provider.name,
				data: buildProviderUpdate(provider, { entries: next }),
			}).unwrap();
			return true;
		} catch (err) {
			toast.error(t("virtualProviders.updateFailed"), { description: getErrorMessage(err) });
			return false;
		}
	};

	const handleDragOver = (source: string | number, target: string | number) => {
		const base = draftRef.current ?? provider.entries ?? [];
		const from = base.findIndex((entry) => entry.id === String(source));
		const to = base.findIndex((entry) => entry.id === String(target));
		if (from < 0 || to < 0) return;
		const next = reorderEntries(base, from, to);
		if (next === base) return;
		draftRef.current = next;
		setDraft(next);
	};

	const handleDragEnd = async (canceled: boolean) => {
		const next = draftRef.current;
		if (canceled || !next) {
			draftRef.current = null;
			setDraft(null);
			return;
		}
		const saved = await saveEntries(next);
		if (!saved) {
			draftRef.current = null;
			setDraft(null);
		}
	};

	const handleDeleteEntry = async () => {
		if (!deleteEntryTarget) return;
		setDeletingEntry(true);
		const saved = await saveEntries(removeEntry(provider.entries ?? [], deleteEntryTarget.id));
		setDeletingEntry(false);
		if (saved) {
			toast.success(t("virtualProviders.entryDeleted"));
			setDeleteEntryTarget(null);
		}
	};

	const openEntrySheet = (kind: VirtualProviderEntryType, entryId: string | null) => setEntrySheet({ kind, entryId });

	const renderRow = (entry: VirtualProviderEntry, index: number) => {
		if (reorderable) {
			return (
				<SortableEntryRow key={entry.id} entry={entry} index={index}>
					{(handleRef) => (
						<EntryRowCells
							entry={entry}
							limit={limitOf(entry)}
							showWeight={showWeight}
							handleRef={handleRef}
							canUpdate={canUpdate}
							canDelete={canDelete}
							onEdit={() => openEntrySheet(entry.type, entry.id)}
							onDelete={() => setDeleteEntryTarget(entry)}
						/>
					)}
				</SortableEntryRow>
			);
		}
		return (
			<TableRow key={entry.id} data-testid={`virtual-provider-entry-row-${entry.id}`}>
				<EntryRowCells
					entry={entry}
					limit={limitOf(entry)}
					showWeight={showWeight}
					handleRef={null}
					canUpdate={canUpdate}
					canDelete={canDelete}
					onEdit={() => openEntrySheet(entry.type, entry.id)}
					onDelete={() => setDeleteEntryTarget(entry)}
				/>
			</TableRow>
		);
	};

	return (
		<div className="flex w-full flex-col gap-2">
			<CardHeader className="mb-4 px-0">
				<CardTitle className="flex flex-col items-stretch gap-3 md:flex-row md:items-center md:justify-between">
					<div className="flex items-center gap-2">
						<Waypoints className="h-4 w-4" />
						<span data-testid="virtual-provider-name">{provider.name}</span>
						<Badge variant="secondary" data-testid="virtual-provider-strategy-badge">
							{t(strategyLabelKey(provider.strategy))}
						</Badge>
						{provider.blueprint === "auto" && (
							<Badge variant="outline" data-testid="virtual-provider-blueprint-badge">
								{t("virtualProviders.blueprintAuto")}
							</Badge>
						)}
					</div>
					<div className="flex min-w-0 flex-wrap items-center gap-2">
						<Tooltip>
							<TooltipTrigger asChild>
								<Button
									variant="outline"
									className="size-9 px-0 @3xl/card-header:h-9 @3xl/card-header:w-auto @3xl/card-header:px-4"
									onClick={() => setShowSettings(true)}
									aria-label={t("virtualProviders.settingsAria")}
									data-testid="virtual-provider-settings-btn"
								>
									<SettingsIcon className="h-4 w-4" />
									<span className="hidden @3xl/card-header:inline">{t("virtualProviders.settings")}</span>
								</Button>
							</TooltipTrigger>
							<TooltipContent>{t("virtualProviders.settingsAria")}</TooltipContent>
						</Tooltip>
					</div>
				</CardTitle>
			</CardHeader>
			<div className="flex flex-col gap-4">
				<div className="flex items-center justify-between gap-2">
					<div className="text-sm font-medium">{t("virtualProviders.entries")}</div>
					<DropdownMenu>
						<DropdownMenuTrigger asChild>
							<Button variant="outline" size="sm" disabled={!canUpdate} data-testid="virtual-provider-add-btn">
								<PlusIcon className="h-4 w-4" />
								{t("virtualProviders.add")}
							</Button>
						</DropdownMenuTrigger>
						<DropdownMenuContent
							align="end"
							onCloseAutoFocus={(event) => {
								if (entrySheet) event.preventDefault();
							}}
						>
							<DropdownMenuItem onSelect={() => openEntrySheet("model", null)} data-testid="virtual-provider-add-model">
								{t("virtualProviders.addModel")}
							</DropdownMenuItem>
							<DropdownMenuItem onSelect={() => openEntrySheet("group", null)} data-testid="virtual-provider-add-group">
								{t("virtualProviders.addGroup")}
							</DropdownMenuItem>
						</DropdownMenuContent>
					</DropdownMenu>
				</div>

				{entries.length === 0 ? (
					<div
						className="flex flex-col items-center justify-center gap-2 rounded-sm border border-dashed px-4 py-8 text-center"
						data-testid="virtual-provider-entries-empty"
					>
						<Waypoints className="text-muted-foreground h-8 w-8" strokeWidth={1} />
						<p className="text-muted-foreground text-sm">{t("virtualProviders.emptyEntries")}</p>
					</div>
				) : (
					<DragDropProvider
						onDragOver={(event) => {
							const { source, target } = event.operation;
							if (!reorderable || !source || !target) return;
							handleDragOver(source.id, target.id);
						}}
						onDragEnd={(event) => void handleDragEnd(event.canceled)}
					>
						<Table data-testid="virtual-provider-entries-table" containerClassName="max-h-[60vh] overflow-auto rounded-sm border">
							<TableHeader>
								<TableRow>
									{reorderable && (
										<TableHead className="bg-muted sticky top-0 z-10 w-8" aria-label={t("virtualProviders.dragHandleAria")} />
									)}
									<TableHead className="bg-muted sticky top-0 z-10">{t("virtualProviders.columns.type")}</TableHead>
									<TableHead className="bg-muted sticky top-0 z-10">{t("virtualProviders.columns.target")}</TableHead>
									{showWeight && <TableHead className="bg-muted sticky top-0 z-10">{t("virtualProviders.columns.weight")}</TableHead>}
									<TableHead className="bg-muted sticky top-0 z-10">{t("virtualProviders.columns.deployments")}</TableHead>
									<TableHead className="bg-muted sticky top-0 z-10 text-right">{tCommon("actions")}</TableHead>
								</TableRow>
							</TableHeader>
							<TableBody>{entries.map((entry, index) => renderRow(entry, index))}</TableBody>
						</Table>
					</DragDropProvider>
				)}
			</div>

			{showSettings && (
				<VirtualProviderSettingsSheet
					open={showSettings}
					onClose={() => setShowSettings(false)}
					provider={provider}
					onDeleted={onDeleted}
				/>
			)}

			{entrySheet && (
				<VirtualProviderEntrySheet
					provider={provider}
					kind={entrySheet.kind}
					entryId={entrySheet.entryId}
					onClose={() => setEntrySheet(null)}
				/>
			)}

			<AlertDialog open={!!deleteEntryTarget} onOpenChange={(open) => !open && setDeleteEntryTarget(null)}>
				<AlertDialogContent data-testid="virtual-provider-entry-delete-dialog">
					<AlertDialogHeader>
						<AlertDialogTitle>{t("virtualProviders.deleteEntryTitle")}</AlertDialogTitle>
						<AlertDialogDescription>
							{t("virtualProviders.deleteEntryDescription", { name: deleteEntryTarget ? entryLabel(deleteEntryTarget) : "" })}
						</AlertDialogDescription>
					</AlertDialogHeader>
					<AlertDialogFooter>
						<AlertDialogCancel data-testid="virtual-provider-entry-delete-cancel-btn">{tCommon("cancel")}</AlertDialogCancel>
						<AlertDialogAction
							onClick={() => void handleDeleteEntry()}
							disabled={deletingEntry || !canDelete}
							data-testid="virtual-provider-entry-delete-confirm-btn"
						>
							{tCommon("delete")}
						</AlertDialogAction>
					</AlertDialogFooter>
				</AlertDialogContent>
			</AlertDialog>
		</div>
	);
}

function SortableEntryRow({
	entry,
	index,
	children,
}: {
	entry: VirtualProviderEntry;
	index: number;
	children: (handleRef: (element: Element | null) => void) => ReactNode;
}) {
	const { ref, handleRef, isDragging } = useSortable({ id: entry.id, index });
	return (
		<TableRow ref={ref} data-testid={`virtual-provider-entry-row-${entry.id}`} className={cn(isDragging && "opacity-50")}>
			{children(handleRef)}
		</TableRow>
	);
}

function EntryRowCells({
	entry,
	limit,
	showWeight,
	handleRef,
	canUpdate,
	canDelete,
	onEdit,
	onDelete,
}: {
	entry: VirtualProviderEntry;
	limit: VirtualProviderEntryLimit | undefined;
	showWeight: boolean;
	handleRef: ((element: Element | null) => void) | null;
	canUpdate: boolean;
	canDelete: boolean;
	onEdit: () => void;
	onDelete: () => void;
}) {
	const { t } = useTranslation("models");
	const { t: tCommon } = useTranslation("common");
	const [menuOpen, setMenuOpen] = useState(false);
	const isGroup = entry.type === "group";
	const weightFormatter = useMemo(() => new Intl.NumberFormat(getLocale(), { maximumFractionDigits: 4 }), []);
	const deployments = deploymentsTitle(entry);
	return (
		<>
			{handleRef && (
				<TableCell className="w-8">
					<div
						ref={handleRef}
						className="cursor-grab active:cursor-grabbing"
						role="button"
						tabIndex={0}
						aria-label={t("virtualProviders.dragHandleAria")}
						data-testid={`virtual-provider-entry-handle-${entry.id}`}
					>
						<GripVertical className="text-muted-foreground h-4 w-4" />
					</div>
				</TableCell>
			)}
			<TableCell>
				<Badge variant={isGroup ? "default" : "secondary"} data-testid={`virtual-provider-entry-type-${entry.id}`}>
					{isGroup ? t("virtualProviders.typeGroup") : t("virtualProviders.typeModel")}
				</Badge>
			</TableCell>
			<TableCell>
				<div className="font-medium">{entryLabel(entry)}</div>
				{isGroup && (
					<div className="text-muted-foreground text-xs">{t("virtualProviders.membersCount", { count: groupMemberCount(entry) })}</div>
				)}
				{limit && (
					<Badge
						variant={limit.limited === limit.total ? "destructive" : "outline"}
						title={t(`virtualProviders.limitReason.${limit.reason}`)}
						data-testid={`virtual-provider-entry-limit-${entry.id}`}
					>
						{limit.limited === limit.total
							? t("virtualProviders.limitReached")
							: t("virtualProviders.limitedMembers", { limited: limit.limited, total: limit.total })}
					</Badge>
				)}
			</TableCell>
			{showWeight && <TableCell>{weightFormatter.format(entry.weight)}</TableCell>}
			<TableCell title={deployments || undefined} data-testid={`virtual-provider-entry-deployments-${entry.id}`}>
				{deploymentCount(entry)}
			</TableCell>
			<TableCell className="text-right">
				<DropdownMenu open={menuOpen} onOpenChange={setMenuOpen}>
					<DropdownMenuTrigger asChild>
						<Button
							variant="ghost"
							size="icon"
							aria-label={t("virtualProviders.entryActionsAria")}
							data-testid={`virtual-provider-entry-actions-${entry.id}`}
						>
							<EllipsisIcon className="h-4 w-4" />
						</Button>
					</DropdownMenuTrigger>
					<DropdownMenuContent align="end">
						<DropdownMenuItem
							disabled={!canUpdate}
							onSelect={() => {
								setMenuOpen(false);
								onEdit();
							}}
							data-testid={`virtual-provider-entry-edit-${entry.id}`}
						>
							<PencilIcon className="mr-2 h-4 w-4" />
							{tCommon("edit")}
						</DropdownMenuItem>
						<DropdownMenuItem
							variant="destructive"
							disabled={!canDelete}
							onSelect={() => {
								setMenuOpen(false);
								onDelete();
							}}
							data-testid={`virtual-provider-entry-delete-${entry.id}`}
						>
							<Trash2Icon className="mr-2 h-4 w-4" />
							{tCommon("delete")}
						</DropdownMenuItem>
					</DropdownMenuContent>
				</DropdownMenu>
			</TableCell>
		</>
	);
}