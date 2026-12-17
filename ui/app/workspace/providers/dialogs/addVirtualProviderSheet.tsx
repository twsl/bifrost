import { Button } from "@/components/ui/button";
import { Form, FormControl, FormDescription, FormField, FormItem, FormLabel, FormMessage } from "@/components/ui/form";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Sheet, SheetContent, SheetDescription, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { getErrorMessage } from "@/lib/store";
import { useVirtualProviderCreate, useVirtualProviderProposal } from "@/lib/registries/virtualProviders";
import { virtualProviderFormSchema } from "@/lib/types/schemas";
import type { VirtualProvider } from "@/lib/types/virtualProviders";
import { strategyHintKey, strategyLabelKey, virtualProviderStrategies } from "../views/virtualProviderView.utils";
import { zodResolver } from "@hookform/resolvers/zod";
import { useEffect, useMemo } from "react";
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

const blueprintValues = ["manual", "auto"] as const;

/** Asks for a name and a strategy. The manual provider starts with no entries; they are added from its own view. The auto blueprint instead proposes entries from the model catalog and the provider starts with them. */
export function AddVirtualProviderSheet({ open, onClose, onCreated }: AddVirtualProviderSheetProps) {
	const { t } = useTranslation("models");
	const { t: tCommon } = useTranslation("common");
	const [createVirtualProvider, { isLoading }] = useVirtualProviderCreate();
	const form = useForm<FormData>({
		resolver: zodResolver(virtualProviderFormSchema),
		defaultValues: { name: "", strategy: "ordered", blueprint: "manual" },
	});
	const blueprint = form.watch("blueprint");
	const {
		data: proposed,
		isLoading: proposalLoading,
		error: proposalError,
	} = useVirtualProviderProposal("auto", blueprint !== "auto" || !open);

	useEffect(() => {
		if (open) {
			form.reset({ name: "", strategy: "ordered", blueprint: "manual" });
		}
	}, [open, form]);

	const proposalStats = useMemo(() => {
		const groups = new Set<string>();
		let targets = 0;
		for (const entry of proposed?.entries ?? []) {
			if (entry.type === "group") {
				if (entry.name) groups.add(entry.name);
				targets += entry.members?.length ?? 0;
				for (const member of entry.members ?? []) {
					for (const requested of Object.keys(member.deployments ?? {})) {
						groups.add(requested);
					}
				}
				continue;
			}
			targets += 1;
			for (const requested of Object.keys(entry.deployments ?? {})) {
				groups.add(requested);
			}
		}
		return { groups: groups.size, targets };
	}, [proposed]);

	const onBlueprintChange = (value: FormData["blueprint"]) => {
		form.setValue("blueprint", value);
		if (value === "auto") {
			if (!form.getValues("name")) {
				form.setValue("name", "auto");
			}
			form.setValue("strategy", "round-robin");
		}
	};

	const blueprintHint = (): string => {
		if (blueprint === "manual") {
			return t("virtualProviders.blueprintManualHint");
		}
		if (proposalError) {
			return t("virtualProviders.blueprintAutoFailed");
		}
		if (proposalLoading || !proposed) {
			return t("virtualProviders.blueprintAutoLoading");
		}
		if (proposed.entries.length === 0) {
			return t("virtualProviders.blueprintAutoNone");
		}
		return t("virtualProviders.blueprintAutoSummary", { groups: proposalStats.groups, targets: proposalStats.targets });
	};

	const onSubmit = async (data: FormData) => {
		try {
			const body: VirtualProvider =
				data.blueprint === "auto"
					? { name: data.name, strategy: data.strategy, blueprint: "auto", entries: proposed?.entries ?? [] }
					: { name: data.name, strategy: data.strategy, entries: [] };
			const created = await createVirtualProvider(body).unwrap();
			onCreated(created);
		} catch (err) {
			if ((err as { status?: number })?.status === 409) {
				form.setError("name", { message: t("virtualProviders.nameTaken") });
				return;
			}
			toast.error(t("virtualProviders.createFailed"), { description: getErrorMessage(err) });
		}
	};

	const createDisabled =
		isLoading || (blueprint === "auto" && (proposalLoading || !!proposalError || !proposed || proposed.entries.length === 0));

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
							name="blueprint"
							render={({ field }) => (
								<FormItem className="flex flex-col gap-3">
									<FormLabel>{t("virtualProviders.blueprint")}</FormLabel>
									<Select value={field.value} onValueChange={onBlueprintChange}>
										<FormControl>
											<SelectTrigger className="w-full" data-testid="virtual-provider-create-blueprint">
												<SelectValue />
											</SelectTrigger>
										</FormControl>
										<SelectContent>
											{blueprintValues.map((value) => (
												<SelectItem key={value} value={value} data-testid={`virtual-provider-create-blueprint-${value}`}>
													{t(value === "auto" ? "virtualProviders.blueprintAuto" : "virtualProviders.blueprintManual")}
												</SelectItem>
											))}
										</SelectContent>
									</Select>
									<FormDescription data-testid="virtual-provider-blueprint-hint">{blueprintHint()}</FormDescription>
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
							<Button type="submit" isLoading={isLoading} disabled={createDisabled} data-testid="virtual-provider-create-btn">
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