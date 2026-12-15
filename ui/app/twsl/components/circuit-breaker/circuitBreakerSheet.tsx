import { Button } from "@/components/ui/button";
import { ComboboxCreatable } from "@/components/ui/combobox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ModelSelector } from "@/components/ui/modelSelector";
import { ProviderSelector } from "@/components/ui/providerSelector";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Switch } from "@/components/ui/switch";
import { getCircuitBreakerStore, type CircuitBreakerStore } from "@/lib/registries/circuitBreaker";
import { getErrorMessage } from "@/lib/store";
import { useGetProviderKeysQuery } from "@/lib/store/apis/providersApi";
import { Checkbox } from "@/components/ui/checkbox";
import { CircuitBreakerOperator, CircuitBreakerPolicy, CircuitBreakerSignalSource } from "@/lib/types/circuitBreaker";
import { cn } from "@/lib/utils";
import { zodResolver } from "@hookform/resolvers/zod";
import { DragDropProvider } from "@dnd-kit/react";
import { useSortable } from "@dnd-kit/react/sortable";
import { GripVertical, Plus, Trash2 } from "lucide-react";
import { useEffect, useMemo, type ReactNode } from "react";
import { Controller, useFieldArray, useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { z } from "zod";

import { emptySignal, formDefaults, toRequest, type PolicyFormValue, type SignalMode, type StatusMode } from "./circuitBreakerSheet.utils";

interface CircuitBreakerSheetProps {
	open: boolean;
	// null creates a new policy; otherwise the given policy is edited in place.
	policy: CircuitBreakerPolicy | null;
	onClose: () => void;
}

export function CircuitBreakerSheet({ open, policy, onClose }: CircuitBreakerSheetProps) {
	const store = getCircuitBreakerStore();
	return store ? <CircuitBreakerSheetWithStore store={store} open={open} policy={policy} onClose={onClose} /> : null;
}

function CircuitBreakerSheetWithStore({ store, open, policy, onClose }: CircuitBreakerSheetProps & { store: CircuitBreakerStore }) {
	const { t } = useTranslation("twsl");
	const { t: tCommon } = useTranslation("common");
	const isEditing = !!policy;
	const useCreatePolicyMutation = store.useCreateCircuitBreakerPolicyMutation;
	const useUpdatePolicyMutation = store.useUpdateCircuitBreakerPolicyMutation;
	const [createPolicy, { isLoading: isCreating }] = useCreatePolicyMutation();
	const [updatePolicy, { isLoading: isUpdating }] = useUpdatePolicyMutation();
	const isSaving = isCreating || isUpdating;

	const schema = useMemo(
		() =>
			z
				.object({
					name: z.string().trim().min(1, t("circuitBreaker.sheet.nameRequired")),
					enabled: z.boolean(),
					primary_provider: z.string().min(1, t("circuitBreaker.sheet.providerRequired")),
					primary_model: z.string().min(1, t("circuitBreaker.sheet.modelRequired")),
					fallback_provider: z.string(),
					fallback_model: z.string(),
					primary_key_ids: z.array(z.string()),
					operator: z.enum(["OR", "AND"]),
					signals: z
						.array(
							z
								.object({
									source: z.enum(["response_header", "response_status", "usage_budget_reached", "governance_limit_reached"]),
									mode: z.enum(["exists", "equals", "contains"]),
									header_name: z.string(),
									match_value: z.string(),
									status_mode: z.enum(["equals", "range"]),
									status_code: z.string(),
									status_min: z.string(),
									status_max: z.string(),
								})
								.superRefine((signal, ctx) => {
									const validStatus = (value: string) => {
										const code = Number(value);
										return value.trim() !== "" && Number.isInteger(code) && code >= 100 && code <= 599;
									};
									if (signal.source === "usage_budget_reached" || signal.source === "governance_limit_reached") {
										return;
									}
									if (signal.source === "response_status") {
										if (signal.status_mode === "equals") {
											if (!validStatus(signal.status_code)) {
												ctx.addIssue({ code: "custom", path: ["status_code"], message: t("circuitBreaker.sheet.statusCodeRequired") });
											}
											return;
										}
										const min = signal.status_min.trim();
										const max = signal.status_max.trim();
										if (!min && !max) {
											ctx.addIssue({ code: "custom", path: ["status_min"], message: t("circuitBreaker.sheet.statusRangeRequired") });
										}
										if (min && !validStatus(min)) {
											ctx.addIssue({ code: "custom", path: ["status_min"], message: t("circuitBreaker.sheet.statusCodeRequired") });
										}
										if (max && !validStatus(max)) {
											ctx.addIssue({ code: "custom", path: ["status_max"], message: t("circuitBreaker.sheet.statusCodeRequired") });
										}
										if (min && max && Number(min) > Number(max)) {
											ctx.addIssue({ code: "custom", path: ["status_max"], message: t("circuitBreaker.sheet.statusRangeInvalid") });
										}
										return;
									}
									if (!signal.header_name.trim()) {
										ctx.addIssue({ code: "custom", path: ["header_name"], message: t("circuitBreaker.sheet.headerNameRequired") });
									}
									if (signal.mode !== "exists" && !signal.match_value.trim()) {
										ctx.addIssue({
											code: "custom",
											path: ["match_value"],
											message: t("circuitBreaker.sheet.matchValueRequired"),
										});
									}
								}),
						)
						.min(1, t("circuitBreaker.sheet.signalRequired")),
					default_cooldown: z
						.string()
						.trim()
						.regex(/^(\d+(ns|us|µs|ms|s|m|h))+$/, t("circuitBreaker.sheet.cooldownInvalid")),
					cooldown_header: z.string(),
				})
				.superRefine((data, ctx) => {
					if ((data.fallback_provider.trim() === "") !== (data.fallback_model.trim() === "")) {
						ctx.addIssue({ code: "custom", path: ["fallback_model"], message: t("circuitBreaker.sheet.fallbackTogether") });
					}
				}),
		[t],
	);

	const {
		control,
		register,
		handleSubmit,
		reset,
		watch,
		setValue,
		formState: { errors, isDirty },
	} = useForm<PolicyFormValue>({
		resolver: zodResolver(schema),
		defaultValues: formDefaults(null),
	});
	const primaryProvider = watch("primary_provider");
	const primaryModel = watch("primary_model");
	const { data: providerKeys = [], isLoading: isLoadingKeys } = useGetProviderKeysQuery(primaryProvider, { skip: !primaryProvider });
	const { fields, append, remove, move } = useFieldArray({ control, name: "signals" });
	const useRecentHeadersQuery = store.useGetCircuitBreakerRecentHeadersQuery;
	const { data: recentHeaders, isLoading: isLoadingRecentHeaders } = useRecentHeadersQuery(
		{ provider: primaryProvider, model: primaryModel },
		{ skip: !primaryProvider || !primaryModel },
	);
	const recentHeaderOptions = useMemo(() => (recentHeaders?.headers ?? []).map((name) => ({ label: name, value: name })), [recentHeaders]);

	useEffect(() => {
		if (!open) return;
		reset(formDefaults(policy));
	}, [open, policy, reset]);

	const handleSignalDragOver = (sourceId: string, targetId: string) => {
		const from = fields.findIndex((field) => field.id === sourceId);
		const to = fields.findIndex((field) => field.id === targetId);
		if (from < 0 || to < 0 || from === to) return;
		move(from, to);
	};

	const onSubmit = async (data: PolicyFormValue) => {
		try {
			const request = toRequest(data);
			if (isEditing && policy) {
				await updatePolicy({ name: policy.name, data: request }).unwrap();
				toast.success(t("circuitBreaker.updated"));
			} else {
				await createPolicy(request).unwrap();
				toast.success(t("circuitBreaker.created"));
			}
			onClose();
		} catch (err) {
			toast.error(getErrorMessage(err));
		}
	};

	return (
		<Sheet open={open} onOpenChange={(next) => !next && onClose()}>
			<SheetContent
				resizeKey="circuit-breaker"
				className="flex w-full flex-col overflow-x-hidden px-0"
				data-testid="circuit-breaker-sheet-content"
			>
				<SheetHeader className="flex flex-col items-start pt-8" headerClassName="px-4 md:px-6">
					<SheetTitle>{isEditing ? policy?.name : t("circuitBreaker.sheet.addTitle")}</SheetTitle>
					<SheetDescription>
						{isEditing ? t("circuitBreaker.sheet.editDescription") : t("circuitBreaker.sheet.addDescription")}
					</SheetDescription>
				</SheetHeader>

				<form onSubmit={handleSubmit(onSubmit)} className="flex min-h-0 flex-1 flex-col">
					<div className="min-h-0 flex-1 space-y-5 overflow-y-auto overscroll-y-contain px-4 md:px-8">
						<div className="space-y-2">
							<Label htmlFor="circuit-breaker-name">{t("circuitBreaker.sheet.name")}</Label>
							<Input
								id="circuit-breaker-name"
								placeholder={t("circuitBreaker.sheet.namePlaceholder")}
								readOnly={isEditing}
								data-testid="circuit-breaker-name-input"
								{...register("name")}
								className={errors.name ? "border-destructive" : ""}
							/>
							{errors.name && <p className="text-destructive text-sm">{errors.name.message}</p>}
						</div>

						<div className="flex items-center justify-between gap-4 rounded-md border px-3 py-2">
							<div className="space-y-0.5">
								<Label htmlFor="circuit-breaker-enabled" className="text-sm font-normal">
									{t("circuitBreaker.enabled")}
								</Label>
								<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.enabledHelp")}</p>
							</div>
							<Controller
								control={control}
								name="enabled"
								render={({ field }) => (
									<Switch
										id="circuit-breaker-enabled"
										checked={field.value}
										onCheckedChange={field.onChange}
										data-testid="circuit-breaker-enabled-switch"
									/>
								)}
							/>
						</div>

						<div className="space-y-3 rounded-md border p-4">
							<h3 className="text-sm font-medium">{t("circuitBreaker.sheet.primary")}</h3>
							<div className="space-y-2">
								<Label htmlFor="circuit-breaker-primary-provider">{t("circuitBreaker.sheet.primaryProvider")}</Label>
								<Controller
									control={control}
									name="primary_provider"
									render={({ field }) => (
										<ProviderSelector
											inputId="circuit-breaker-primary-provider"
											data-testid="circuit-breaker-primary-provider-select"
											value={field.value}
											onChange={(value: string) => {
												field.onChange(value);
												if (value !== field.value) setValue("primary_key_ids", [], { shouldDirty: true });
											}}
										/>
									)}
								/>
								{errors.primary_provider && <p className="text-destructive text-sm">{errors.primary_provider.message}</p>}
							</div>
							<div className="space-y-2">
								<Label htmlFor="circuit-breaker-primary-model">{t("circuitBreaker.sheet.primaryModel")}</Label>
								<Controller
									control={control}
									name="primary_model"
									render={({ field }) => (
										<ModelSelector
											inputId="circuit-breaker-primary-model"
											data-testid="circuit-breaker-primary-model-select"
											provider={watch("primary_provider") || undefined}
											value={field.value}
											onChange={field.onChange}
											allowCustomModel
										/>
									)}
								/>
								{errors.primary_model && <p className="text-destructive text-sm">{errors.primary_model.message}</p>}
							</div>
							<div className="space-y-2">
								<Label>{t("circuitBreaker.sheet.keyIds")}</Label>
								<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.keyIdsHelp")}</p>
								{!primaryProvider ? (
									<p className="text-muted-foreground text-sm">{t("circuitBreaker.sheet.selectProviderForKeys")}</p>
								) : isLoadingKeys ? (
									<p className="text-muted-foreground text-sm">{t("circuitBreaker.sheet.loadingKeys")}</p>
								) : providerKeys.length === 0 ? (
									<p className="text-muted-foreground text-sm">{t("circuitBreaker.sheet.noKeys")}</p>
								) : (
									<div className="max-h-40 space-y-2 overflow-y-auto rounded-md border p-3">
										{providerKeys.map((key) => {
											const selected = watch("primary_key_ids").includes(key.id);
											return (
												<label key={key.id} className="flex cursor-pointer items-center gap-2 text-sm">
													<Checkbox
														checked={selected}
														onCheckedChange={(checked) => {
															const current = watch("primary_key_ids");
															setValue("primary_key_ids", checked ? [...current, key.id] : current.filter((id) => id !== key.id), {
																shouldDirty: true,
															});
														}}
													/>
													<span>{key.name || key.id}</span>
													<span className="text-muted-foreground font-mono text-xs">{key.id}</span>
													{key.enabled === false && (
														<span className="text-muted-foreground">({t("circuitBreaker.sheet.disabledKey")})</span>
													)}
												</label>
											);
										})}
									</div>
								)}
							</div>
						</div>

						<div className="space-y-3 rounded-md border p-4">
							<h3 className="text-sm font-medium">{t("circuitBreaker.sheet.fallback")}</h3>
							<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.fallbackHelp")}</p>
							{(errors.fallback_provider || errors.fallback_model) && (
								<p className="text-destructive text-sm">{errors.fallback_model?.message ?? errors.fallback_provider?.message}</p>
							)}
							<div className="space-y-2">
								<Label htmlFor="circuit-breaker-fallback-provider">{t("circuitBreaker.sheet.fallbackProvider")}</Label>
								<Controller
									control={control}
									name="fallback_provider"
									render={({ field }) => (
										<ProviderSelector
											inputId="circuit-breaker-fallback-provider"
											data-testid="circuit-breaker-fallback-provider-select"
											value={field.value}
											onChange={field.onChange}
										/>
									)}
								/>
								{errors.fallback_provider && <p className="text-destructive text-sm">{errors.fallback_provider.message}</p>}
							</div>
							<div className="space-y-2">
								<Label htmlFor="circuit-breaker-fallback-model">{t("circuitBreaker.sheet.fallbackModel")}</Label>
								<Controller
									control={control}
									name="fallback_model"
									render={({ field }) => (
										<ModelSelector
											inputId="circuit-breaker-fallback-model"
											data-testid="circuit-breaker-fallback-model-select"
											provider={watch("fallback_provider") || undefined}
											value={field.value}
											onChange={field.onChange}
											allowCustomModel
										/>
									)}
								/>
								{errors.fallback_model && <p className="text-destructive text-sm">{errors.fallback_model.message}</p>}
							</div>
						</div>

						<div className="space-y-3 rounded-md border p-4">
							<h3 className="text-sm font-medium">{t("circuitBreaker.sheet.condition")}</h3>
							<div className="space-y-2">
								<Label htmlFor="circuit-breaker-operator">{t("circuitBreaker.sheet.operator")}</Label>
								<Controller
									control={control}
									name="operator"
									render={({ field }) => (
										<Select value={field.value} onValueChange={(v) => field.onChange(v as CircuitBreakerOperator)}>
											<SelectTrigger id="circuit-breaker-operator" data-testid="circuit-breaker-operator-select">
												<SelectValue />
											</SelectTrigger>
											<SelectContent>
												<SelectItem value="OR">OR</SelectItem>
												<SelectItem value="AND">AND</SelectItem>
											</SelectContent>
										</Select>
									)}
								/>
								<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.operatorHelp")}</p>
							</div>

							<div className="space-y-2">
								<div className="flex items-center justify-between">
									<Label>{t("circuitBreaker.sheet.signals")}</Label>
									<Button
										type="button"
										variant="outline"
										size="sm"
										onClick={() => append(emptySignal())}
										data-testid="circuit-breaker-add-signal-btn"
									>
										<Plus className="mr-1 h-3 w-3" />
										{t("circuitBreaker.sheet.addSignal")}
									</Button>
								</div>
								<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.signalsHelp")}</p>
								<DragDropProvider
									onDragOver={(event) => {
										const { source, target } = event.operation;
										if (!source || !target) return;
										handleSignalDragOver(String(source.id), String(target.id));
									}}
								>
									{fields.map((field, index) => {
										const source = watch(`signals.${index}.source`);
										return (
											<SortableSignalCard key={field.id} id={field.id} index={index}>
												{(handleRef) => (
													<>
														<div className="flex items-start gap-2">
															<div
																ref={handleRef}
																className="mt-7 cursor-grab active:cursor-grabbing"
																role="button"
																tabIndex={0}
																aria-label={t("circuitBreaker.sheet.dragHandleAria")}
																data-testid={`circuit-breaker-signal-${index}-handle`}
															>
																<GripVertical className="text-muted-foreground h-4 w-4" />
															</div>
															<div className="flex-1 space-y-2">
																<Label htmlFor={`circuit-breaker-source-${index}`}>{t("circuitBreaker.sheet.signalSource")}</Label>
																<Controller
																	control={control}
																	name={`signals.${index}.source`}
																	render={({ field: sourceField }) => (
																		<Select
																			value={sourceField.value}
																			onValueChange={(value) => {
																				sourceField.onChange(value as CircuitBreakerSignalSource);
																				if (value !== "response_header") {
																					setValue(`signals.${index}.header_name`, "", { shouldDirty: true });
																					setValue(`signals.${index}.match_value`, "", { shouldDirty: true });
																				}
																				if (value !== "response_status") {
																					setValue(`signals.${index}.status_code`, "", { shouldDirty: true });
																					setValue(`signals.${index}.status_min`, "", { shouldDirty: true });
																					setValue(`signals.${index}.status_max`, "", { shouldDirty: true });
																				}
																			}}
																		>
																			<SelectTrigger
																				id={`circuit-breaker-source-${index}`}
																				data-testid={`circuit-breaker-signal-${index}-source-select`}
																			>
																				<SelectValue />
																			</SelectTrigger>
																			<SelectContent>
																				<SelectItem value="response_header">{t("circuitBreaker.sheet.sourceResponseHeader")}</SelectItem>
																				<SelectItem value="response_status">{t("circuitBreaker.sheet.sourceResponseStatus")}</SelectItem>
																				<SelectItem value="usage_budget_reached">{t("circuitBreaker.sheet.sourceUsageBudget")}</SelectItem>
																				<SelectItem value="governance_limit_reached">
																					{t("circuitBreaker.sheet.sourceGovernanceLimit")}
																				</SelectItem>
																			</SelectContent>
																		</Select>
																	)}
																/>
															</div>
															<Button
																type="button"
																variant="ghost"
																size="icon"
																aria-label={t("circuitBreaker.sheet.removeSignal")}
																onClick={() => remove(index)}
																data-testid={`circuit-breaker-signal-${index}-remove-btn`}
															>
																<Trash2 className="h-4 w-4" />
															</Button>
														</div>

														{source === "usage_budget_reached" || source === "governance_limit_reached" ? (
															<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.limitHelp")}</p>
														) : source === "response_status" ? (
															<div className="space-y-2">
																<Label htmlFor={`circuit-breaker-status-mode-${index}`}>{t("circuitBreaker.sheet.statusMode")}</Label>
																<Controller
																	control={control}
																	name={`signals.${index}.status_mode`}
																	render={({ field: statusModeField }) => (
																		<Select value={statusModeField.value} onValueChange={(v) => statusModeField.onChange(v as StatusMode)}>
																			<SelectTrigger
																				id={`circuit-breaker-status-mode-${index}`}
																				data-testid={`circuit-breaker-signal-${index}-status-mode-select`}
																			>
																				<SelectValue />
																			</SelectTrigger>
																			<SelectContent>
																				<SelectItem value="equals">{t("circuitBreaker.sheet.statusEquals")}</SelectItem>
																				<SelectItem value="range">{t("circuitBreaker.sheet.statusRange")}</SelectItem>
																			</SelectContent>
																		</Select>
																	)}
																/>
																<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.statusHelp")}</p>
																{watch(`signals.${index}.status_mode`) === "equals" ? (
																	<div className="space-y-2">
																		<Label htmlFor={`circuit-breaker-status-${index}`}>{t("circuitBreaker.sheet.statusCode")}</Label>
																		<Input
																			id={`circuit-breaker-status-${index}`}
																			type="number"
																			min={100}
																			max={599}
																			placeholder={t("circuitBreaker.sheet.statusCodePlaceholder")}
																			data-testid={`circuit-breaker-signal-${index}-status-input`}
																			className={errors.signals?.[index]?.status_code ? "border-destructive" : ""}
																			{...register(`signals.${index}.status_code`)}
																		/>
																		{errors.signals?.[index]?.status_code && (
																			<p className="text-destructive text-sm">{errors.signals[index]?.status_code?.message}</p>
																		)}
																	</div>
																) : (
																	<div className="grid grid-cols-2 gap-2">
																		<div className="space-y-2">
																			<Label htmlFor={`circuit-breaker-status-min-${index}`}>{t("circuitBreaker.sheet.statusMin")}</Label>
																			<Input
																				id={`circuit-breaker-status-min-${index}`}
																				type="number"
																				min={100}
																				max={599}
																				placeholder="500"
																				data-testid={`circuit-breaker-signal-${index}-status-min-input`}
																				className={errors.signals?.[index]?.status_min ? "border-destructive" : ""}
																				{...register(`signals.${index}.status_min`)}
																			/>
																			{errors.signals?.[index]?.status_min && (
																				<p className="text-destructive text-sm">{errors.signals[index]?.status_min?.message}</p>
																			)}
																		</div>
																		<div className="space-y-2">
																			<Label htmlFor={`circuit-breaker-status-max-${index}`}>{t("circuitBreaker.sheet.statusMax")}</Label>
																			<Input
																				id={`circuit-breaker-status-max-${index}`}
																				type="number"
																				min={100}
																				max={599}
																				placeholder="599"
																				data-testid={`circuit-breaker-signal-${index}-status-max-input`}
																				className={errors.signals?.[index]?.status_max ? "border-destructive" : ""}
																				{...register(`signals.${index}.status_max`)}
																			/>
																			{errors.signals?.[index]?.status_max && (
																				<p className="text-destructive text-sm">{errors.signals[index]?.status_max?.message}</p>
																			)}
																		</div>
																	</div>
																)}
															</div>
														) : (
															<>
																<div className="space-y-2">
																	<Label htmlFor={`circuit-breaker-header-${index}`}>{t("circuitBreaker.sheet.headerName")}</Label>
																	<Controller
																		control={control}
																		name={`signals.${index}.header_name`}
																		render={({ field: headerField }) => (
																			<ComboboxCreatable
																				options={recentHeaderOptions}
																				value={headerField.value}
																				onValueChange={headerField.onChange}
																				placeholder={t("circuitBreaker.sheet.headerNamePlaceholder")}
																				noPortal
																				data-testid={`circuit-breaker-signal-${index}-header-input`}
																			/>
																		)}
																	/>
																	<p className="text-muted-foreground text-xs">
																		{isLoadingRecentHeaders
																			? t("circuitBreaker.sheet.loadingRecentHeaders")
																			: recentHeaderOptions.length > 0
																				? t("circuitBreaker.sheet.recentHeadersHelp")
																				: t("circuitBreaker.sheet.noRecentHeaders")}
																	</p>
																	{errors.signals?.[index]?.header_name && (
																		<p className="text-destructive text-sm">{errors.signals[index]?.header_name?.message}</p>
																	)}
																</div>
																<div className="space-y-2">
																	<Label htmlFor={`circuit-breaker-mode-${index}`}>{t("circuitBreaker.sheet.matchMode")}</Label>
																	<Controller
																		control={control}
																		name={`signals.${index}.mode`}
																		render={({ field: modeField }) => (
																			<Select value={modeField.value} onValueChange={(v) => modeField.onChange(v as SignalMode)}>
																				<SelectTrigger
																					id={`circuit-breaker-mode-${index}`}
																					data-testid={`circuit-breaker-signal-${index}-mode-select`}
																				>
																					<SelectValue />
																				</SelectTrigger>
																				<SelectContent>
																					<SelectItem value="exists">{t("circuitBreaker.sheet.matchExists")}</SelectItem>
																					<SelectItem value="equals">{t("circuitBreaker.sheet.matchEquals")}</SelectItem>
																					<SelectItem value="contains">{t("circuitBreaker.sheet.matchContains")}</SelectItem>
																				</SelectContent>
																			</Select>
																		)}
																	/>
																</div>
																{watch(`signals.${index}.mode`) !== "exists" && (
																	<Controller
																		control={control}
																		name={`signals.${index}.match_value`}
																		render={({ field: valueField }) => (
																			<div className="space-y-2">
																				<Label htmlFor={`circuit-breaker-value-${index}`}>{t("circuitBreaker.sheet.matchValue")}</Label>
																				<Input
																					id={`circuit-breaker-value-${index}`}
																					placeholder={t("circuitBreaker.sheet.matchValuePlaceholder")}
																					data-testid={`circuit-breaker-signal-${index}-value-input`}
																					value={valueField.value}
																					onChange={valueField.onChange}
																				/>
																				{errors.signals?.[index]?.match_value && (
																					<p className="text-destructive text-sm">{errors.signals[index]?.match_value?.message}</p>
																				)}
																			</div>
																		)}
																	/>
																)}
															</>
														)}
													</>
												)}
											</SortableSignalCard>
										);
									})}
								</DragDropProvider>
								{errors.signals?.message && <p className="text-destructive text-sm">{errors.signals.message}</p>}
							</div>
						</div>

						<div className="space-y-3 rounded-md border p-4">
							<h3 className="text-sm font-medium">{t("circuitBreaker.sheet.cooldown")}</h3>
							<div className="space-y-2">
								<Label htmlFor="circuit-breaker-cooldown">{t("circuitBreaker.sheet.cooldown")}</Label>
								<Input
									id="circuit-breaker-cooldown"
									placeholder={t("circuitBreaker.sheet.cooldownPlaceholder")}
									data-testid="circuit-breaker-cooldown-input"
									{...register("default_cooldown")}
									className={errors.default_cooldown ? "border-destructive" : ""}
								/>
								<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.cooldownHelp")}</p>
								{errors.default_cooldown && <p className="text-destructive text-sm">{errors.default_cooldown.message}</p>}
							</div>
							<div className="space-y-2">
								<Label htmlFor="circuit-breaker-cooldown-header">{t("circuitBreaker.sheet.cooldownHeader")}</Label>
								<Input
									id="circuit-breaker-cooldown-header"
									placeholder={t("circuitBreaker.sheet.cooldownHeaderPlaceholder")}
									data-testid="circuit-breaker-cooldown-header-input"
									{...register("cooldown_header")}
								/>
								<p className="text-muted-foreground text-xs">{t("circuitBreaker.sheet.cooldownHeaderHelp")}</p>
							</div>
						</div>
					</div>

					<div className="dark:bg-card border-border shrink-0 border-t bg-white px-4 py-4 md:px-8">
						<div className="flex justify-end gap-2">
							<Button type="button" variant="outline" onClick={onClose} disabled={isSaving} data-testid="circuit-breaker-cancel-btn">
								{tCommon("cancel")}
							</Button>
							<Button type="submit" disabled={isSaving || (!isDirty && isEditing)} data-testid="circuit-breaker-save-btn">
								{isSaving
									? t("circuitBreaker.sheet.saving")
									: isEditing
										? t("circuitBreaker.sheet.update")
										: t("circuitBreaker.sheet.create")}
							</Button>
						</div>
					</div>
				</form>
			</SheetContent>
		</Sheet>
	);
}

/** One signal card as a sortable item; signals are reordered by dragging the grip. */
function SortableSignalCard({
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
			className={cn("space-y-2 rounded-md border p-3", isDragging && "opacity-50")}
			data-testid={`circuit-breaker-signal-${index}`}
		>
			{children(handleRef)}
		</div>
	);
}