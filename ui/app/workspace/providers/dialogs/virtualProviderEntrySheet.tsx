import { Button } from "@/components/ui/button";
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form";
import { Input } from "@/components/ui/input";
import { ModelSelector } from "@/components/ui/modelSelector";
import { disableVirtualModels } from "@/components/ui/modelSelector.utils";
import { ProviderSelector } from "@/components/ui/providerSelector";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { getErrorMessage } from "@/lib/store";
import { useGetProviderKeysQuery } from "@/lib/store/apis/providersApi";
import { useVirtualProviderList, useVirtualProviderUpdate } from "@/lib/registries/virtualProviders";
import { virtualProviderEntryFormSchema } from "@/lib/types/schemas";
import type { VirtualProvider, VirtualProviderEntry, VirtualProviderEntryType } from "@/lib/types/virtualProviders";
import { cn } from "@/lib/utils";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { zodResolver } from "@hookform/resolvers/zod";
import { DragDropProvider } from "@dnd-kit/react";
import { useSortable } from "@dnd-kit/react/sortable";
import { ChevronDownIcon, GripVertical, PlusIcon, Save, Trash2Icon } from "lucide-react";
import { useMemo, useState, type ReactNode } from "react";
import { useFieldArray, useForm, type Control, type UseFormReturn } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { v4 as uuid } from "uuid";
import {
	buildEntryFromForm,
	buildProviderUpdate,
	entryToFormValues,
	isEntryReorderable,
	showWeightColumn,
	strategyLabelKey,
	upsertEntry,
	virtualProviderStrategies,
	type EntryFormValues,
} from "../views/virtualProviderView.utils";

export interface VirtualProviderEntrySheetProps {
	/** The virtual provider the entry belongs to. */
	provider: VirtualProvider;
	/** The kind of entry being added or edited. */
	kind: VirtualProviderEntryType;
	/** The entry being edited, or null when adding one. */
	entryId: string | null;
	/** Called when the sheet closes. The parent unmounts the sheet. */
	onClose: () => void;
}

/** Stands for "any key" in the key picker; Radix Select does not accept an empty value. */
const ANY_KEY = "__any_key__";

type MembersFieldArray = ReturnType<typeof useFieldArray<EntryFormValues, "members">>;
type DeploymentsFieldArray = ReturnType<typeof useFieldArray<EntryFormValues, "deployments">>;

export function VirtualProviderEntrySheet({ provider, kind, entryId, onClose }: VirtualProviderEntrySheetProps) {
	const { t } = useTranslation("models");
	const { t: tCommon } = useTranslation("common");
	const canUpdate = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const [updateVirtualProvider, { isLoading: isSaving }] = useVirtualProviderUpdate();
	const { data: virtualProviderList } = useVirtualProviderList();

	const entries = provider.entries ?? [];
	// The entry keeps its id across saves; a new entry gets a fresh one when the sheet opens.
	const [id] = useState(() => entryId ?? uuid());
	const [existing] = useState(() => entries.find((entry) => entry.id === entryId));
	const providerOrdered = !showWeightColumn(provider.strategy);

	// A virtual provider cannot point at itself or at another virtual provider.
	const excludedProviders = useMemo(
		() => [provider.name, ...(virtualProviderList?.providers ?? []).map((item) => item.name)],
		[provider.name, virtualProviderList],
	);

	const schema = useMemo(() => virtualProviderEntryFormSchema(kind), [kind]);
	const [initialValues] = useState<EntryFormValues>(() => entryToFormValues(kind, existing));
	const form = useForm<EntryFormValues>({
		resolver: zodResolver(schema),
		defaultValues: initialValues,
	});

	const members = useFieldArray({ control: form.control, name: "members" });
	const deployments = useFieldArray({ control: form.control, name: "deployments" });
	const [deploymentsOpen, setDeploymentsOpen] = useState(() => initialValues.deployments.length > 0);
	const groupOrdered = isEntryReorderable(form.watch("strategy"));

	const onSubmit = async (values: EntryFormValues) => {
		const entry: VirtualProviderEntry = buildEntryFromForm(id, kind, values);
		try {
			await updateVirtualProvider({
				name: provider.name,
				data: buildProviderUpdate(provider, { entries: upsertEntry(entries, entry) }),
			}).unwrap();
			toast.success(t("virtualProviders.form.entrySaved"));
			onClose();
		} catch (err) {
			toast.error(t("virtualProviders.updateFailed"), { description: getErrorMessage(err) });
		}
	};

	// Array-level errors (no members) and deployment errors. A collapsed section opens so its error is seen.
	const membersError = form.formState.errors.members as { message?: string; root?: { message?: string } } | undefined;
	const membersErrorMessage = membersError?.root?.message ?? membersError?.message;
	const deploymentsHaveError = !!form.formState.errors.deployments;
	const showDeployments = deploymentsOpen || deploymentsHaveError;

	return (
		<Sheet open onOpenChange={(open) => !open && onClose()}>
			<SheetContent
				resizeKey="virtual-provider-entry"
				className="flex w-full flex-col overflow-x-hidden p-0 pt-4"
				data-testid="vp-entry-sheet"
				onInteractOutside={(event) => event.preventDefault()}
			>
				<SheetHeader className="flex flex-col items-start py-4" headerClassName="mb-0 sticky -top-4 bg-card z-10 px-4 md:px-8">
					<SheetTitle>{t(entryTitleKey(kind, entryId))}</SheetTitle>
				</SheetHeader>

				<Form {...form}>
					<form onSubmit={form.handleSubmit(onSubmit)} className="flex grow flex-col gap-6 pt-4">
						<div className="flex grow flex-col gap-6 px-4 md:px-8">
							{kind === "model" ? (
								<ModelFields control={form.control} form={form} excludedProviders={excludedProviders} providerOrdered={providerOrdered} />
							) : (
								<>
									<FormField
										control={form.control}
										name="name"
										render={({ field }) => (
											<FormItem>
												<FormLabel>{t("virtualProviders.form.groupName")}</FormLabel>
												<FormControl>
													<Input
														placeholder={t("virtualProviders.form.groupNamePlaceholder")}
														autoComplete="off"
														data-testid="vp-group-name"
														{...field}
													/>
												</FormControl>
												<FormMessage />
											</FormItem>
										)}
									/>
									<FormField
										control={form.control}
										name="strategy"
										render={({ field }) => (
											<FormItem>
												<FormLabel>{t("virtualProviders.strategy")}</FormLabel>
												<Select value={field.value} onValueChange={field.onChange}>
													<FormControl>
														<SelectTrigger className="w-full" data-testid="vp-group-strategy">
															<SelectValue />
														</SelectTrigger>
													</FormControl>
													<SelectContent>
														{virtualProviderStrategies.map((option) => (
															<SelectItem key={option} value={option} data-testid={`vp-group-strategy-${option}`}>
																{t(strategyLabelKey(option))}
															</SelectItem>
														))}
													</SelectContent>
												</Select>
												<FormMessage />
											</FormItem>
										)}
									/>
									<WeightField
										control={form.control}
										name="weight"
										disabled={providerOrdered}
										hint={t("virtualProviders.form.weightOrderedHint")}
										testId="vp-entry-weight"
									/>
									<MembersSection
										form={form}
										members={members}
										excludedProviders={excludedProviders}
										groupOrdered={groupOrdered}
										errorMessage={membersErrorMessage}
									/>
								</>
							)}

							<DeploymentsSection
								form={form}
								deployments={deployments}
								open={showDeployments}
								onToggle={() => setDeploymentsOpen(!showDeployments)}
							/>
						</div>

						<SheetFooter className="bg-card sticky bottom-0 flex-row justify-end gap-3 border-t px-4 py-4 md:px-8">
							<Button type="button" variant="outline" onClick={onClose} disabled={isSaving} data-testid="vp-entry-cancel-btn">
								{tCommon("cancel")}
							</Button>
							<TooltipProvider>
								<Tooltip>
									<TooltipTrigger asChild>
										<span>
											<Button type="submit" disabled={!canUpdate || isSaving} isLoading={isSaving} data-testid="vp-entry-save-btn">
												<Save className="h-4 w-4 shrink-0" />
												{tCommon("save")}
											</Button>
										</span>
									</TooltipTrigger>
									{!canUpdate && <TooltipContent>{t("virtualProviders.form.noPermission")}</TooltipContent>}
								</Tooltip>
							</TooltipProvider>
						</SheetFooter>
					</form>
				</Form>
			</SheetContent>
		</Sheet>
	);
}

function entryTitleKey(kind: VirtualProviderEntryType, entryId: string | null) {
	if (kind === "model") {
		return entryId ? "virtualProviders.entrySheet.editModelTitle" : "virtualProviders.entrySheet.addModelTitle";
	}
	return entryId ? "virtualProviders.entrySheet.editGroupTitle" : "virtualProviders.entrySheet.addGroupTitle";
}

/** Provider, model, key and weight of a model entry. */
function ModelFields({
	control,
	form,
	excludedProviders,
	providerOrdered,
}: {
	control: Control<EntryFormValues>;
	form: UseFormReturn<EntryFormValues>;
	excludedProviders: string[];
	providerOrdered: boolean;
}) {
	const { t } = useTranslation("models");
	const provider = form.watch("provider");
	const virtualModelRule = useMemo(() => disableVirtualModels(t("virtualProviders.form.virtualModelNotTarget")), [t]);
	return (
		<>
			<FormField
				control={control}
				name="provider"
				render={({ field }) => (
					<FormItem>
						<FormLabel>{t("virtualProviders.form.provider")}</FormLabel>
						<FormControl>
							<ProviderSelector
								value={field.value}
								onChange={(next: string) => {
									if (next === field.value) return;
									field.onChange(next);
									form.setValue("model", "");
									form.setValue("key_name", "");
									form.setValue("key_id", "");
								}}
								excludeValues={excludedProviders}
								noPortal
								data-testid="vp-entry-provider"
							/>
						</FormControl>
						<FormMessage />
					</FormItem>
				)}
			/>
			<FormField
				control={control}
				name="model"
				render={({ field }) => (
					<FormItem>
						<FormLabel>{t("virtualProviders.form.model")}</FormLabel>
						<FormControl>
							<ModelSelector
								provider={provider || undefined}
								value={field.value}
								onChange={field.onChange}
								allowCustomModel
								getOptionState={virtualModelRule}
								disabled={!provider}
								data-testid="vp-entry-model"
							/>
						</FormControl>
						<FormMessage />
					</FormItem>
				)}
			/>
			<KeyField control={control} form={form} providerName={provider} namePath="key_name" idPath="key_id" testId="vp-entry-key" />
			<WeightField
				control={control}
				name="weight"
				disabled={providerOrdered}
				hint={t("virtualProviders.form.weightOrderedHint")}
				testId="vp-entry-weight"
			/>
		</>
	);
}

/** An optional key name of a provider. Choosing one also records its id; "any key" clears both. */
function KeyField({
	control,
	form,
	providerName,
	namePath,
	idPath,
	testId,
}: {
	control: Control<EntryFormValues>;
	form: UseFormReturn<EntryFormValues>;
	providerName: string;
	namePath: `members.${number}.key_name` | "key_name";
	idPath: `members.${number}.key_id` | "key_id";
	testId: string;
}) {
	const { t } = useTranslation("models");
	return (
		<FormField
			control={control}
			name={namePath}
			render={({ field }) => (
				<FormItem>
					<FormLabel>{t("virtualProviders.form.keyName")}</FormLabel>
					<KeyNameSelect
						providerName={providerName}
						value={field.value}
						onChange={(name, id) => {
							field.onChange(name);
							form.setValue(idPath, id);
						}}
						testId={testId}
					/>
					<FormDescription>{t("virtualProviders.form.keyHelp")}</FormDescription>
				</FormItem>
			)}
		/>
	);
}

function KeyNameSelect({
	providerName,
	value,
	onChange,
	testId,
}: {
	providerName: string;
	value: string;
	onChange: (name: string, id: string) => void;
	testId: string;
}) {
	const { t } = useTranslation("models");
	const { data: keys = [] } = useGetProviderKeysQuery(providerName, { skip: !providerName });
	const pinnedMissing = !!value && !keys.some((key) => key.name === value);
	return (
		<Select
			value={value || ANY_KEY}
			onValueChange={(next) => {
				if (next === ANY_KEY) {
					onChange("", "");
					return;
				}
				onChange(next, keys.find((key) => key.name === next)?.id ?? "");
			}}
			disabled={!providerName}
		>
			<FormControl>
				<SelectTrigger className="w-full" data-testid={testId}>
					<SelectValue />
				</SelectTrigger>
			</FormControl>
			<SelectContent>
				<SelectItem value={ANY_KEY}>{t("virtualProviders.form.keyAny")}</SelectItem>
				{keys.map((key) => (
					<SelectItem key={key.id} value={key.name}>
						{key.name}
					</SelectItem>
				))}
				{pinnedMissing && <SelectItem value={value}>{value}</SelectItem>}
			</SelectContent>
		</Select>
	);
}

function WeightField({
	control,
	name,
	disabled,
	hint,
	testId,
}: {
	control: Control<EntryFormValues>;
	name: "weight" | `members.${number}.weight`;
	disabled: boolean;
	hint: string;
	testId: string;
}) {
	const { t } = useTranslation("models");
	return (
		<FormField
			control={control}
			name={name}
			render={({ field }) => (
				<FormItem>
					<FormLabel>{t("virtualProviders.form.weight")}</FormLabel>
					<FormControl>
						<Input type="number" min={0} step="any" inputMode="decimal" disabled={disabled} data-testid={testId} {...field} />
					</FormControl>
					{disabled && <FormDescription>{hint}</FormDescription>}
					<FormMessage />
				</FormItem>
			)}
		/>
	);
}

/** The members of a group entry. Rows are drag-and-drop reorderable while the group is ordered. */
function MembersSection({
	form,
	members,
	excludedProviders,
	groupOrdered,
	errorMessage,
}: {
	form: UseFormReturn<EntryFormValues>;
	members: MembersFieldArray;
	excludedProviders: string[];
	groupOrdered: boolean;
	errorMessage?: string;
}) {
	const { t } = useTranslation("models");
	const fields = members.fields;
	const removable = fields.length > 1;

	const handleDragOver = (sourceId: string, targetId: string) => {
		const from = fields.findIndex((field) => field.id === sourceId);
		const to = fields.findIndex((field) => field.id === targetId);
		if (from < 0 || to < 0 || from === to) return;
		members.move(from, to);
	};

	return (
		<div className="flex flex-col gap-3">
			<div className="flex items-start justify-between gap-2">
				<div className="flex flex-col gap-1">
					<div className="text-sm font-medium">{t("virtualProviders.form.members")}</div>
					<p className="text-muted-foreground text-xs">{t("virtualProviders.form.membersHelp")}</p>
				</div>
				<Button
					type="button"
					variant="outline"
					size="sm"
					onClick={() => members.append({ provider: "", model: "", key_name: "", key_id: "", weight: "1", deployments: [] })}
					data-testid="vp-add-member-btn"
				>
					<PlusIcon className="h-4 w-4" />
					{t("virtualProviders.form.addMember")}
				</Button>
			</div>
			{errorMessage && <p className="text-destructive text-sm">{errorMessage}</p>}
			{groupOrdered ? (
				<DragDropProvider
					onDragOver={(event) => {
						const { source, target } = event.operation;
						if (!source || !target) return;
						handleDragOver(String(source.id), String(target.id));
					}}
				>
					{fields.map((field, index) => (
						<SortableMemberRow
							key={field.id}
							id={field.id}
							index={index}
							form={form}
							excludedProviders={excludedProviders}
							groupOrdered={groupOrdered}
							removable={removable}
							onRemove={() => members.remove(index)}
						/>
					))}
				</DragDropProvider>
			) : (
				fields.map((field, index) => (
					<MemberRow
						key={field.id}
						index={index}
						form={form}
						excludedProviders={excludedProviders}
						groupOrdered={groupOrdered}
						removable={removable}
						onRemove={() => members.remove(index)}
					/>
				))
			)}
		</div>
	);
}

interface MemberRowProps {
	index: number;
	form: UseFormReturn<EntryFormValues>;
	excludedProviders: string[];
	groupOrdered: boolean;
	removable: boolean;
	onRemove: () => void;
	sortableRef?: (element: Element | null) => void;
	handleRef?: (element: Element | null) => void;
	isDragging?: boolean;
}

/** Sortable wrapper, used only while the group is ordered so the drag context exists. */
function SortableMemberRow({ id, index, ...props }: Omit<MemberRowProps, "sortableRef" | "handleRef" | "isDragging"> & { id: string }) {
	const { ref, handleRef, isDragging } = useSortable({ id, index });
	return <MemberRow index={index} {...props} sortableRef={ref} handleRef={handleRef} isDragging={isDragging} />;
}

function MemberRow({
	index,
	form,
	excludedProviders,
	groupOrdered,
	removable,
	onRemove,
	sortableRef,
	handleRef,
	isDragging,
}: MemberRowProps) {
	const { t } = useTranslation("models");
	const provider = form.watch(`members.${index}.provider`);
	const memberDeployments = form.watch(`members.${index}.deployments`) ?? [];
	const virtualModelRule = useMemo(() => disableVirtualModels(t("virtualProviders.form.virtualModelNotTarget")), [t]);
	return (
		<div
			ref={sortableRef}
			className={cn("flex flex-col gap-3 rounded-sm border p-3", isDragging && "opacity-50")}
			data-testid={`vp-member-row-${index}`}
		>
			<div className="flex items-center gap-2">
				{handleRef && (
					<div
						ref={handleRef}
						className="cursor-grab active:cursor-grabbing"
						role="button"
						tabIndex={0}
						aria-label={t("virtualProviders.dragHandleAria")}
						data-testid={`vp-member-handle-${index}`}
					>
						<GripVertical className="text-muted-foreground h-4 w-4" />
					</div>
				)}
				<span className="text-muted-foreground text-xs font-medium">{index + 1}</span>
				<div className="grow" />
				<Button
					type="button"
					variant="ghost"
					size="icon"
					onClick={onRemove}
					disabled={!removable}
					aria-label={t("virtualProviders.form.removeMember")}
					data-testid={`vp-member-remove-${index}`}
				>
					<Trash2Icon className="h-4 w-4" />
				</Button>
			</div>
			<div className="grid grid-cols-1 gap-3 md:grid-cols-2">
				<FormField
					control={form.control}
					name={`members.${index}.provider`}
					render={({ field }) => (
						<FormItem>
							<FormLabel>{t("virtualProviders.form.provider")}</FormLabel>
							<FormControl>
								<ProviderSelector
									value={field.value}
									onChange={(next: string) => {
										if (next === field.value) return;
										field.onChange(next);
										form.setValue(`members.${index}.model`, "");
										form.setValue(`members.${index}.key_name`, "");
										form.setValue(`members.${index}.key_id`, "");
									}}
									excludeValues={excludedProviders}
									noPortal
									data-testid={`vp-member-provider-${index}`}
								/>
							</FormControl>
							<FormMessage />
						</FormItem>
					)}
				/>
				<FormField
					control={form.control}
					name={`members.${index}.model`}
					render={({ field }) => (
						<FormItem>
							<FormLabel>{t("virtualProviders.form.model")}</FormLabel>
							<FormControl>
								<ModelSelector
									provider={provider || undefined}
									value={field.value}
									onChange={field.onChange}
									allowCustomModel
									getOptionState={virtualModelRule}
									disabled={!provider}
									data-testid={`vp-member-model-${index}`}
								/>
							</FormControl>
							<FormMessage />
						</FormItem>
					)}
				/>
				<KeyField
					control={form.control}
					form={form}
					providerName={provider}
					namePath={`members.${index}.key_name`}
					idPath={`members.${index}.key_id`}
					testId={`vp-member-key-${index}`}
				/>
				<WeightField
					control={form.control}
					name={`members.${index}.weight`}
					disabled={groupOrdered}
					hint={t("virtualProviders.form.memberWeightOrderedHint")}
					testId={`vp-member-weight-${index}`}
				/>
			</div>
			{memberDeployments.length > 0 && (
				<p className="text-muted-foreground truncate text-xs" data-testid={`vp-member-deployments-${index}`}>
					{memberDeployments.map((row) => `${row.requested} → ${row.upstream}`).join("; ")}
				</p>
			)}
		</div>
	);
}

/** Optional deployments: requested model names mapped to the upstream model each one calls. */
function DeploymentsSection({
	form,
	deployments,
	open,
	onToggle,
}: {
	form: UseFormReturn<EntryFormValues>;
	deployments: DeploymentsFieldArray;
	open: boolean;
	onToggle: () => void;
}) {
	const { t } = useTranslation("models");

	const handleDragOver = (sourceId: string, targetId: string) => {
		const from = deployments.fields.findIndex((field) => field.id === sourceId);
		const to = deployments.fields.findIndex((field) => field.id === targetId);
		if (from < 0 || to < 0 || from === to) return;
		deployments.move(from, to);
	};

	return (
		<div className="flex flex-col gap-3 rounded-sm border p-3">
			<button
				type="button"
				onClick={onToggle}
				aria-expanded={open}
				className="flex items-center justify-between gap-2 text-left text-sm font-medium"
				data-testid="vp-deployments-toggle"
			>
				{t("virtualProviders.form.deployments")}
				<ChevronDownIcon className={cn("h-4 w-4 transition-transform", open && "rotate-180")} />
			</button>
			{open && (
				<div className="flex flex-col gap-3">
					<p className="text-muted-foreground text-xs">{t("virtualProviders.form.deploymentsHelp")}</p>
					<DragDropProvider
						onDragOver={(event) => {
							const { source, target } = event.operation;
							if (!source || !target) return;
							handleDragOver(String(source.id), String(target.id));
						}}
					>
						{deployments.fields.map((field, index) => (
							<SortableDeploymentRow key={field.id} id={field.id} index={index}>
								{(handleRef) => (
									<>
										<div
											ref={handleRef}
											className="flex h-9 cursor-grab items-center active:cursor-grabbing"
											role="button"
											tabIndex={0}
											aria-label={t("virtualProviders.dragHandleAria")}
											data-testid={`vp-deployment-handle-${index}`}
										>
											<GripVertical className="text-muted-foreground h-4 w-4" />
										</div>
										<FormField
											control={form.control}
											name={`deployments.${index}.requested`}
											render={({ field: requested }) => (
												<FormItem>
													<FormLabel>{t("virtualProviders.form.deploymentRequested")}</FormLabel>
													<FormControl>
														<Input autoComplete="off" data-testid={`vp-deployment-requested-${index}`} {...requested} />
													</FormControl>
													<FormMessage />
												</FormItem>
											)}
										/>
										<FormField
											control={form.control}
											name={`deployments.${index}.upstream`}
											render={({ field: upstream }) => (
												<FormItem>
													<FormLabel>{t("virtualProviders.form.deploymentUpstream")}</FormLabel>
													<FormControl>
														<Input autoComplete="off" data-testid={`vp-deployment-upstream-${index}`} {...upstream} />
													</FormControl>
													<FormMessage />
												</FormItem>
											)}
										/>
										<Button
											type="button"
											variant="ghost"
											size="icon"
											onClick={() => deployments.remove(index)}
											aria-label={t("virtualProviders.form.removeDeployment")}
											data-testid={`vp-deployment-remove-${index}`}
										>
											<Trash2Icon className="h-4 w-4" />
										</Button>
									</>
								)}
							</SortableDeploymentRow>
						))}
					</DragDropProvider>
					<div>
						<Button
							type="button"
							variant="outline"
							size="sm"
							onClick={() => deployments.append({ requested: "", upstream: "" })}
							data-testid="vp-deployment-add-btn"
						>
							<PlusIcon className="h-4 w-4" />
							{t("virtualProviders.form.addDeployment")}
						</Button>
					</div>
				</div>
			)}
		</div>
	);
}

/** One deployment row as a sortable item; rows are reordered by dragging the grip. */
function SortableDeploymentRow({
	id,
	index,
	children,
}: {
	id: string;
	index: number;
	children: (handleRef: (element: Element | null) => void) => ReactNode;
}) {
	const { ref, handleRef, isDragging } = useSortable({ id, index });
	return (
		<div
			ref={ref}
			className={cn("grid grid-cols-1 items-end gap-3 md:grid-cols-[auto_1fr_1fr_auto]", isDragging && "opacity-50")}
			data-testid={`vp-deployment-row-${index}`}
		>
			{children(handleRef)}
		</div>
	);
}

export default VirtualProviderEntrySheet;