import { Button } from "@/components/ui/button";
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { getErrorMessage } from "@/lib/store";
import { useVirtualProviderCreate } from "@/lib/registries/virtualProviders";
import { virtualProviderFormSchema } from "@/lib/types/schemas";
import type { VirtualProvider } from "@/lib/types/virtualProviders";
import { strategyHintKey, strategyLabelKey, virtualProviderStrategies } from "../views/virtualProviderView.utils";
import { zodResolver } from "@hookform/resolvers/zod";
import { useEffect } from "react";
import { useForm } from "react-hook-form";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";
import { z } from "zod";

type FormData = z.infer<typeof virtualProviderFormSchema>;

interface AddVirtualProviderSheetProps {
	open: boolean;
	onClose: () => void;
	/** Called with the created provider, which the page then selects. */
	onCreated: (provider: VirtualProvider) => void;
}

/** Asks for a name and a strategy. The provider starts with no entries; they are added from its own view. */
export function AddVirtualProviderSheet({ open, onClose, onCreated }: AddVirtualProviderSheetProps) {
	const { t } = useTranslation("models");
	const { t: tCommon } = useTranslation("common");
	const [createVirtualProvider, { isLoading }] = useVirtualProviderCreate();
	const form = useForm<FormData>({
		resolver: zodResolver(virtualProviderFormSchema),
		defaultValues: { name: "", strategy: "ordered" },
	});

	useEffect(() => {
		if (open) {
			form.reset({ name: "", strategy: "ordered" });
		}
	}, [open]);

	const onSubmit = async (data: FormData) => {
		try {
			const created = await createVirtualProvider({ name: data.name, strategy: data.strategy, entries: [] }).unwrap();
			onCreated(created);
		} catch (err) {
			if ((err as { status?: number })?.status === 409) {
				form.setError("name", { message: t("virtualProviders.nameTaken") });
				return;
			}
			toast.error(t("virtualProviders.createFailed"), { description: getErrorMessage(err) });
		}
	};

	return (
		<Sheet open={open} onOpenChange={(next) => !next && onClose()}>
			<SheetContent className="flex w-full flex-col overflow-x-hidden p-4 md:p-8" data-testid="virtual-provider-add-sheet">
				<SheetHeader className="flex flex-col items-start p-0">
					<SheetTitle>{t("virtualProviders.addTitle")}</SheetTitle>
					<SheetDescription>{t("virtualProviders.addDescription")}</SheetDescription>
				</SheetHeader>
				<Form {...form}>
					<form onSubmit={form.handleSubmit(onSubmit)} className="mt-4 flex flex-col gap-4">
						<FormField
							control={form.control}
							name="name"
							render={({ field }) => (
								<FormItem className="flex flex-col gap-3">
									<FormLabel>{t("virtualProviders.nameLabel")}</FormLabel>
									<FormControl>
										<Input
											placeholder={t("virtualProviders.namePlaceholder")}
											data-testid="virtual-provider-name-input"
											autoComplete="off"
											autoFocus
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
								<FormItem className="flex flex-col gap-3">
									<FormLabel>{t("virtualProviders.strategy")}</FormLabel>
									<Select value={field.value} onValueChange={field.onChange}>
										<FormControl>
											<SelectTrigger className="w-full" data-testid="virtual-provider-create-strategy">
												<SelectValue />
											</SelectTrigger>
										</FormControl>
										<SelectContent>
											{virtualProviderStrategies.map((strategy) => (
												<SelectItem key={strategy} value={strategy} data-testid={`virtual-provider-create-strategy-${strategy}`}>
													{t(strategyLabelKey(strategy))}
												</SelectItem>
											))}
										</SelectContent>
									</Select>
									<FormDescription>{t(strategyHintKey(field.value))}</FormDescription>
									<FormMessage />
								</FormItem>
							)}
						/>
						<SheetFooter className="flex flex-row justify-end gap-2 p-0 pt-4">
							<Button type="button" variant="outline" onClick={onClose} disabled={isLoading} data-testid="virtual-provider-add-cancel-btn">
								{tCommon("cancel")}
							</Button>
							<Button type="submit" isLoading={isLoading} disabled={isLoading} data-testid="virtual-provider-create-btn">
								{t("virtualProviders.create")}
							</Button>
						</SheetFooter>
					</form>
				</Form>
			</SheetContent>
		</Sheet>
	);
}

export default AddVirtualProviderSheet;