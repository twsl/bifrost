import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ModelSelector } from "@/components/ui/modelSelector";
import { ProviderSelector } from "@/components/ui/providerSelector";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { getRotationGroupsStore, type RotationGroupsStore } from "@/lib/registries/rotationGroups";
import { getErrorMessage } from "@/lib/store";
import { useGetProviderKeysQuery } from "@/lib/store/apis/providersApi";
import type { RotationRule, RotationRuleFormData } from "@/lib/types/rotationGroups";
import { zodResolver } from "@hookform/resolvers/zod";
import { Plus, Trash2 } from "lucide-react";
import { useEffect, useMemo } from "react";
import { Controller, useFieldArray, useForm, useWatch } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { z } from "zod";

import { emptyGroup, emptyMember, formDefaults, toRequest } from "./rotationGroupsSheet.utils";

interface RotationGroupsSheetProps {
	open: boolean;
	rule: RotationRule | null;
	onClose: () => void;
}

export function RotationGroupsSheet({ open, rule, onClose }: RotationGroupsSheetProps) {
	const store = getRotationGroupsStore();
	return store ? <RotationGroupsSheetWithStore store={store} open={open} rule={rule} onClose={onClose} /> : null;
}

function RotationGroupsSheetWithStore({ store, open, rule, onClose }: RotationGroupsSheetProps & { store: RotationGroupsStore }) {
	const { t } = useTranslation("twsl");
	const isEditing = !!rule;
	const [createRule, { isLoading: isCreating }] = store.useCreateRotationGroupMutation();
	const [updateRule, { isLoading: isUpdating }] = store.useUpdateRotationGroupMutation();

	const schema = useMemo(
		() =>
			z.object({
				model: z.string().trim().min(1, t("rotationGroups.sheet.aliasRequired")),
				strategy: z.enum(["ordered", "weighted"]),
				groups: z
					.array(
						z.object({
							name: z.string().trim().min(1, t("rotationGroups.sheet.groupNameRequired")),
							strategy: z.enum(["ordered", "weighted"]),
							weight: z.string(),
							members: z
								.array(
									z.object({
										provider: z.string().min(1, t("rotationGroups.sheet.providerRequired")),
										model: z.string().min(1, t("rotationGroups.sheet.modelRequired")),
										keyName: z.string(),
										weight: z.string(),
									}),
								)
								.min(1, t("rotationGroups.sheet.memberRequired")),
						}),
					)
					.min(1, t("rotationGroups.sheet.groupRequired")),
			}),
		[t],
	);

	const {
		control,
		register,
		handleSubmit,
		reset,
		formState: { errors },
	} = useForm<RotationRuleFormData>({ resolver: zodResolver(schema), defaultValues: formDefaults(null) });
	const { fields: groups, append: appendGroup, remove: removeGroup } = useFieldArray({ control, name: "groups" });

	useEffect(() => {
		if (!open) return;
		reset(formDefaults(rule));
	}, [open, rule, reset]);

	const onSubmit = async (data: RotationRuleFormData) => {
		try {
			const request = toRequest(data);
			if (isEditing && rule) {
				await updateRule({ model: rule.model, data: request }).unwrap();
				toast.success(t("rotationGroups.updated"));
			} else {
				await createRule(request).unwrap();
				toast.success(t("rotationGroups.created"));
			}
			onClose();
		} catch (err) {
			toast.error(getErrorMessage(err));
		}
	};

	return (
		<Sheet open={open} onOpenChange={(next) => !next && onClose()}>
			<SheetContent
				resizeKey="rotation-groups"
				className="flex w-full flex-col overflow-x-hidden px-0"
				data-testid="rotation-groups-sheet-content"
			>
				<SheetHeader className="flex flex-col items-start pt-8" headerClassName="px-4 md:px-6">
					<SheetTitle>{isEditing ? rule?.model : t("rotationGroups.sheet.addTitle")}</SheetTitle>
					<SheetDescription>{t("rotationGroups.sheet.description")}</SheetDescription>
				</SheetHeader>
				<form onSubmit={handleSubmit(onSubmit)} className="flex min-h-0 flex-1 flex-col">
					<div className="min-h-0 flex-1 space-y-5 overflow-y-auto overscroll-y-contain px-4 md:px-8">
						<div className="space-y-1.5">
							<Label htmlFor="rotation-alias">{t("rotationGroups.sheet.alias")}</Label>
							<Input id="rotation-alias" data-testid="rotation-alias-input" {...register("model")} />
							{errors.model && <p className="text-destructive text-sm">{errors.model.message}</p>}
						</div>
						<div className="space-y-1.5">
							<Label>{t("rotationGroups.sheet.ruleStrategy")}</Label>
							<Controller
								control={control}
								name="strategy"
								render={({ field }) => (
									<Select value={field.value} onValueChange={field.onChange}>
										<SelectTrigger data-testid="rotation-strategy-select">
											<SelectValue />
										</SelectTrigger>
										<SelectContent>
											<SelectItem value="ordered">{t("rotationGroups.ordered")}</SelectItem>
											<SelectItem value="weighted">{t("rotationGroups.weighted")}</SelectItem>
										</SelectContent>
									</Select>
								)}
							/>
						</div>

						{groups.map((group, groupIndex) => (
							<GroupEditor
								key={group.id}
								control={control}
								register={register}
								index={groupIndex}
								onRemove={() => removeGroup(groupIndex)}
								canRemove={groups.length > 1}
							/>
						))}
						<Button type="button" variant="outline" onClick={() => appendGroup(emptyGroup())} data-testid="rotation-add-group-btn">
							<Plus className="mr-2 h-4 w-4" />
							{t("rotationGroups.sheet.addGroup")}
						</Button>
						{errors.groups && <p className="text-destructive text-sm">{errors.groups.message}</p>}
					</div>
					<SheetFooter className="flex-row justify-end border-t px-4 py-4 md:px-8">
						<Button type="button" variant="outline" onClick={onClose} data-testid="rotation-cancel-btn">
							{t("rotationGroups.sheet.cancel")}
						</Button>
						<Button type="submit" disabled={isCreating || isUpdating} data-testid="rotation-save-btn">
							{isCreating || isUpdating ? t("rotationGroups.sheet.saving") : t("rotationGroups.sheet.save")}
						</Button>
					</SheetFooter>
				</form>
			</SheetContent>
		</Sheet>
	);
}

type GroupEditorProps = Pick<ReturnType<typeof useForm<RotationRuleFormData>>, "control" | "register"> & {
	index: number;
	onRemove: () => void;
	canRemove: boolean;
};

function MemberProviderModel({ control, index, memberIndex }: Pick<GroupEditorProps, "control"> & { index: number; memberIndex: number }) {
	const { t } = useTranslation("twsl");
	const provider = useWatch({ control, name: `groups.${index}.members.${memberIndex}.provider` });
	return (
		<>
			<div className="space-y-1.5">
				<Label>{t("rotationGroups.sheet.provider")}</Label>
				<Controller
					control={control}
					name={`groups.${index}.members.${memberIndex}.provider`}
					render={({ field }) => (
						<ProviderSelector
							value={field.value}
							onChange={field.onChange}
							inputId={`rotation-provider-${index}-${memberIndex}`}
							data-testid={`rotation-provider-${index}-${memberIndex}`}
						/>
					)}
				/>
			</div>
			<div className="space-y-1.5">
				<Label>{t("rotationGroups.sheet.model")}</Label>
				<Controller
					control={control}
					name={`groups.${index}.members.${memberIndex}.model`}
					render={({ field }) => (
						<ModelSelector
							provider={provider || undefined}
							value={field.value}
							onChange={field.onChange}
							allowCustomModel
							inputId={`rotation-model-${index}-${memberIndex}`}
							data-testid={`rotation-model-${index}-${memberIndex}`}
						/>
					)}
				/>
			</div>
		</>
	);
}

function MemberKeySelect({ control, index, memberIndex }: Pick<GroupEditorProps, "control"> & { index: number; memberIndex: number }) {
	const { t } = useTranslation("twsl");
	const { t: tModels } = useTranslation("models");
	const provider = useWatch({ control, name: `groups.${index}.members.${memberIndex}.provider` });
	const { data: keys = [] } = useGetProviderKeysQuery(provider, { skip: !provider });
	return (
		<div className="space-y-1.5">
			<Label>{t("rotationGroups.sheet.keyName")}</Label>
			<Controller
				control={control}
				name={`groups.${index}.members.${memberIndex}.keyName`}
				render={({ field }) => (
					<Select value={field.value} onValueChange={field.onChange}>
						<SelectTrigger data-testid={`rotation-key-${index}-${memberIndex}`}>
							<SelectValue placeholder={tModels("routing.selectKeyOptional")} />
						</SelectTrigger>
						<SelectContent>
							{keys.map((key) => (
								<SelectItem key={key.id} value={key.name}>
									{key.name}
								</SelectItem>
							))}
						</SelectContent>
					</Select>
				)}
			/>
		</div>
	);
}

function GroupEditor({ control, register, index, onRemove, canRemove }: GroupEditorProps) {
	const { t } = useTranslation("twsl");
	const { fields: members, append: appendMember, remove: removeMember } = useFieldArray({ control, name: `groups.${index}.members` });

	return (
		<section className="space-y-3 rounded-md border p-4" data-testid={`rotation-group-${index}`}>
			<div className="flex items-end gap-2">
				<div className="flex-1 space-y-1.5">
					<Label htmlFor={`rotation-group-name-${index}`}>{t("rotationGroups.sheet.groupName")}</Label>
					<Input id={`rotation-group-name-${index}`} data-testid={`rotation-group-name-${index}`} {...register(`groups.${index}.name`)} />
				</div>
				<div className="w-32 space-y-1.5">
					<Label>{t("rotationGroups.sheet.groupStrategy")}</Label>
					<Controller
						control={control}
						name={`groups.${index}.strategy`}
						render={({ field }) => (
							<Select value={field.value} onValueChange={field.onChange}>
								<SelectTrigger data-testid={`rotation-group-strategy-${index}`}>
									<SelectValue />
								</SelectTrigger>
								<SelectContent>
									<SelectItem value="ordered">{t("rotationGroups.ordered")}</SelectItem>
									<SelectItem value="weighted">{t("rotationGroups.weighted")}</SelectItem>
								</SelectContent>
							</Select>
						)}
					/>
				</div>
				<div className="w-24 space-y-1.5">
					<Label htmlFor={`rotation-group-weight-${index}`}>{t("rotationGroups.sheet.weight")}</Label>
					<Input
						id={`rotation-group-weight-${index}`}
						type="number"
						min="0"
						step="0.01"
						data-testid={`rotation-group-weight-${index}`}
						{...register(`groups.${index}.weight`)}
					/>
				</div>
				{canRemove && (
					<Button
						type="button"
						variant="ghost"
						size="icon"
						onClick={onRemove}
						aria-label={t("rotationGroups.sheet.removeGroup")}
						data-testid={`rotation-group-remove-${index}`}
					>
						<Trash2 className="h-4 w-4" />
					</Button>
				)}
			</div>

			{members.map((member, memberIndex) => (
				<div
					key={member.id}
					className="bg-muted/40 grid grid-cols-1 gap-2 rounded-sm p-3 md:grid-cols-5"
					data-testid={`rotation-member-${index}-${memberIndex}`}
				>
					<MemberProviderModel control={control} index={index} memberIndex={memberIndex} />
					<MemberKeySelect control={control} index={index} memberIndex={memberIndex} />
					<div className="space-y-1.5">
						<Label htmlFor={`rotation-member-weight-${index}-${memberIndex}`}>{t("rotationGroups.sheet.weight")}</Label>
						<Input
							id={`rotation-member-weight-${index}-${memberIndex}`}
							type="number"
							min="0"
							step="0.01"
							data-testid={`rotation-member-weight-${index}-${memberIndex}`}
							{...register(`groups.${index}.members.${memberIndex}.weight`)}
						/>
					</div>
					<div className="flex items-end">
						<Button
							type="button"
							variant="ghost"
							size="icon"
							onClick={() => removeMember(memberIndex)}
							disabled={members.length <= 1}
							aria-label={t("rotationGroups.sheet.removeMember")}
							data-testid={`rotation-member-remove-${index}-${memberIndex}`}
						>
							<Trash2 className="h-4 w-4" />
						</Button>
					</div>
				</div>
			))}
			<Button
				type="button"
				variant="outline"
				size="sm"
				onClick={() => appendMember(emptyMember())}
				data-testid={`rotation-add-member-${index}`}
			>
				<Plus className="mr-2 h-4 w-4" />
				{t("rotationGroups.sheet.addMember")}
			</Button>
		</section>
	);
}