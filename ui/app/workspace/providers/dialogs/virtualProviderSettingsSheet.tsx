import { Button } from "@/components/ui/button";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { getErrorMessage } from "@/lib/store";
import { useVirtualProviderDelete, useVirtualProviderUpdate } from "@/lib/registries/virtualProviders";
import type { VirtualProvider, VirtualProviderStrategy } from "@/lib/types/virtualProviders";
import { RbacOperation, RbacResource, useRbac } from "@enterprise/lib";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { buildProviderUpdate } from "../views/virtualProviderView.utils";

interface VirtualProviderSettingsSheetProps {
	open: boolean;
	onClose: () => void;
	provider: VirtualProvider;
	/** Called after the provider is deleted, so the page can select another one. */
	onDeleted: () => void;
}

/** Strategy and deletion only. Entries are managed from the provider's table. */
export function VirtualProviderSettingsSheet({ open, onClose, provider, onDeleted }: VirtualProviderSettingsSheetProps) {
	const { t } = useTranslation("models");
	const { t: tCommon } = useTranslation("common");
	const canUpdate = useRbac(RbacResource.ModelProvider, RbacOperation.Update);
	const canDelete = useRbac(RbacResource.ModelProvider, RbacOperation.Delete);
	const [updateVirtualProvider, { isLoading: isSaving }] = useVirtualProviderUpdate();
	const [deleteVirtualProvider, { isLoading: isDeleting }] = useVirtualProviderDelete();
	const [strategy, setStrategy] = useState<VirtualProviderStrategy>(provider.strategy);
	const [confirmingDelete, setConfirmingDelete] = useState(false);

	useEffect(() => {
		if (open) {
			setStrategy(provider.strategy);
			setConfirmingDelete(false);
		}
	}, [open, provider.strategy]);

	const strategyChanged = strategy !== provider.strategy;

	const handleSave = async () => {
		try {
			await updateVirtualProvider({
				name: provider.name,
				data: buildProviderUpdate(provider, { strategy }),
			}).unwrap();
			toast.success(t("virtualProviders.settingsSaved"));
			onClose();
		} catch (err) {
			toast.error(t("virtualProviders.updateFailed"), { description: getErrorMessage(err) });
		}
	};

	const handleDelete = async () => {
		try {
			await deleteVirtualProvider(provider.name).unwrap();
			toast.success(t("virtualProviders.deleted"));
			onDeleted();
			onClose();
		} catch (err) {
			toast.error(t("virtualProviders.deleteFailed"), { description: getErrorMessage(err) });
		}
	};

	return (
		<Sheet open={open} onOpenChange={(next) => !next && onClose()}>
			<SheetContent className="flex w-full flex-col overflow-x-hidden p-4 md:p-8" data-testid="virtual-provider-settings-sheet">
				<SheetHeader className="flex flex-col items-start p-0">
					<SheetTitle>{t("virtualProviders.settingsTitle")}</SheetTitle>
					<SheetDescription>{t("virtualProviders.settingsDescription")}</SheetDescription>
				</SheetHeader>

				<div className="mt-4 flex flex-col gap-2">
					<label className="text-sm font-medium" htmlFor="virtual-provider-strategy">
						{t("virtualProviders.strategy")}
					</label>
					<Select value={strategy} onValueChange={(value) => setStrategy(value as VirtualProviderStrategy)} disabled={!canUpdate}>
						<SelectTrigger id="virtual-provider-strategy" className="w-full" data-testid="virtual-provider-strategy-select">
							<SelectValue />
						</SelectTrigger>
						<SelectContent>
							<SelectItem value="weighted" data-testid="virtual-provider-strategy-weighted">
								{t("virtualProviders.strategyWeighted")}
							</SelectItem>
							<SelectItem value="ordered" data-testid="virtual-provider-strategy-ordered">
								{t("virtualProviders.strategyOrdered")}
							</SelectItem>
						</SelectContent>
					</Select>
					<p className="text-muted-foreground text-xs">
						{strategy === "weighted" ? t("virtualProviders.strategyWeightedHint") : t("virtualProviders.strategyOrderedHint")}
					</p>
				</div>

				<SheetFooter className="flex flex-row justify-end gap-2 p-0 pt-4">
					<Button
						type="button"
						onClick={() => void handleSave()}
						disabled={!canUpdate || !strategyChanged || isSaving}
						isLoading={isSaving}
						data-testid="virtual-provider-settings-save-btn"
					>
						{tCommon("save")}
					</Button>
				</SheetFooter>

				<div className="border-destructive/40 mt-8 flex flex-col gap-3 rounded-md border p-4">
					<div className="text-sm font-medium">{t("virtualProviders.deleteProvider")}</div>
					<p className="text-muted-foreground text-xs">{t("virtualProviders.deleteProviderDescription", { name: provider.name })}</p>
					{confirmingDelete ? (
						<div className="flex flex-wrap gap-2">
							<Button
								type="button"
								variant="outline"
								onClick={() => setConfirmingDelete(false)}
								disabled={isDeleting}
								data-testid="virtual-provider-delete-cancel-btn"
							>
								{tCommon("cancel")}
							</Button>
							<Button
								type="button"
								variant="destructive"
								onClick={() => void handleDelete()}
								disabled={isDeleting || !canDelete}
								isLoading={isDeleting}
								data-testid="virtual-provider-delete-confirm-btn"
							>
								{t("virtualProviders.confirmDelete")}
							</Button>
						</div>
					) : (
						<div>
							<Button
								type="button"
								variant="outline"
								className="text-destructive hover:text-destructive"
								onClick={() => setConfirmingDelete(true)}
								disabled={!canDelete}
								data-testid="virtual-provider-delete-btn"
							>
								{t("virtualProviders.deleteProvider")}
							</Button>
						</div>
					)}
				</div>
			</SheetContent>
		</Sheet>
	);
}

export default VirtualProviderSettingsSheet;