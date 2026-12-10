import { Button } from "@/components/ui/button";
import { ConfigSyncAlert } from "@/components/ui/configSyncAlert";
import { Form } from "@/components/ui/form";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { getErrorMessage } from "@/lib/store";
import { useCreateProviderKeyMutation, useGetProviderKeysQuery, useUpdateProviderKeyMutation } from "@/lib/store/apis/providersApi";
import { ModelProvider } from "@/lib/types/config";
import { modelProviderKeySchema } from "@/lib/types/schemas";
import { useProviderUsageBudget } from "@enterprise/components/provider-usage-budget/useProviderUsageBudget";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { zodResolver } from "@hookform/resolvers/zod";
import { Save } from "lucide-react";
import { useCallback, useEffect } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { v4 as uuid } from "uuid";
import { z } from "zod";
import { ApiKeyFormFragment } from "../fragments";
import { applyAuthMethod } from "./providerKeyForm.utils";
interface Props {
	provider: ModelProvider;
	keyId: string | null;
	onCancel: () => void;
	onSave: () => void;
}

// Create a simple form schema using only ModelProviderKeySchema
const providerKeyFormSchema = z.object({
	key: modelProviderKeySchema,
});

type ProviderKeyFormValues = z.infer<typeof modelProviderKeySchema>;

export default function ProviderKeyForm({ provider, keyId, onCancel, onSave }: Props) {
	const { t } = useTranslation("models");
	const { t: tc } = useTranslation("common");
	const hasUpdateProviderAccess = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const [createProviderKey, { isLoading: isCreatingProviderKey }] = useCreateProviderKeyMutation();
	const [updateProviderKey, { isLoading: isUpdatingProviderKey }] = useUpdateProviderKeyMutation();
	const { data: keys = [] } = useGetProviderKeysQuery(provider.name);
	const isEditing = keyId !== null;
	const currentKey = keyId ? keys.find((k) => k.id === keyId) : undefined;

	const form = useForm({
		resolver: zodResolver(providerKeyFormSchema),
		mode: "onChange",
		reValidateMode: "onChange",
		defaultValues: {
			key: (currentKey as ProviderKeyFormValues) ?? {
				id: uuid(),
				name: "",
				models: ["*"],
				blacklisted_models: [],
				weight: 1.0,
				enabled: true,
			},
		},
	});

	const usageBudget = useProviderUsageBudget(provider.name, keyId ?? form.watch("key.id"), !isEditing, hasUpdateProviderAccess);

	// Reset form when currentKey arrives (handles late async resolution)
	// Skip reset if user has unsaved edits to avoid discarding changes during background refetches
	useEffect(() => {
		if (!isEditing || !currentKey || form.formState.isDirty) return;
		form.reset({ key: currentKey as ProviderKeyFormValues });
	}, [isEditing, currentKey, form]);

	// Trigger validation on mount when editing existing data
	useEffect(() => {
		if (isEditing) {
			form.trigger();
		}
	}, [isEditing, form]);

	const getTooltipContent = useCallback(() => {
		if (!hasUpdateProviderAccess) {
			return t("providers.noPermissionModifyKeys");
		}
		if (!form.formState.isValid && form.formState.errors.root?.message) {
			return form.formState.errors.root?.message;
		}
		if (!form.formState.isDirty && !usageBudget.dirty) {
			return t("providers.noChanges");
		}
		return null;
	}, [form?.formState.errors, form?.formState.isValid, form?.formState.isDirty, hasUpdateProviderAccess, t, usageBudget.dirty]);

	const onSubmit = async (value: any) => {
		if (isEditing && !currentKey) return;
		// The utility strips the UI-only _auth_type discriminators and says what the chosen
		// method clears, since the update API keeps every field the payload omits.
		const payload = applyAuthMethod(value.key, isEditing) as typeof value.key;
		const mutation =
			isEditing && !form.formState.isDirty
				? undefined
				: isEditing
					? updateProviderKey({
							provider: provider.name,
							keyId: currentKey!.id,
							key: payload,
						})
					: createProviderKey({
							provider: provider.name,
							key: payload,
						});

		try {
			await mutation?.unwrap();
		} catch (err) {
			if ((err as { status?: number })?.status === 409) {
				form.setError("key.name", { message: getErrorMessage(err) });
				return;
			}
			toast.error(isEditing ? t("providers.errorUpdatingKey") : t("providers.errorCreatingKey"), {
				description: getErrorMessage(err),
			});
			return;
		}

		try {
			await usageBudget.save(currentKey?.id ?? payload.id);
		} catch {
			// A newly created key is already saved. Close the create form so a retry
			// happens from the key editor instead of creating the key a second time.
			if (!isEditing) onSave();
			return;
		}
		onSave();
	};

	return (
		<Form {...form}>
			<form onSubmit={form.handleSubmit(onSubmit)} className="flex grow flex-col gap-6 pt-4">
				<div className="grow px-4 md:px-8">
					<ApiKeyFormFragment
						control={form.control}
						providerName={provider.name}
						baseProviderType={provider.custom_provider_config?.base_provider_type}
						form={form}
						usageBudgetField={usageBudget.panel}
					/>
					{isEditing && currentKey?.config_hash && <ConfigSyncAlert className="mt-4" />}
				</div>
				<div className="bg-card sticky bottom-0 border-t px-4 py-4 md:px-8">
					<div className="flex justify-end space-x-3">
						<Button type="button" variant="outline" onClick={onCancel} data-testid="key-cancel-btn">
							{tc("cancel")}
						</Button>
						<TooltipProvider>
							<Tooltip>
								<TooltipTrigger asChild>
									<span>
										<Button
											type="submit"
											disabled={(!form.formState.isDirty && !usageBudget.dirty) || !hasUpdateProviderAccess}
											isLoading={form.formState.isSubmitting || isCreatingProviderKey || isUpdatingProviderKey}
											data-testid="key-save-btn"
										>
											<Save className="h-4 w-4 shrink-0" />
											{tc("save")}
										</Button>
									</span>
								</TooltipTrigger>
								{getTooltipContent() && <TooltipContent>{getTooltipContent()}</TooltipContent>}
							</Tooltip>
						</TooltipProvider>
					</div>
				</div>
			</form>
		</Form>
	);
}