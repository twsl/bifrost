import { Button } from "@/components/ui/button";
import { ProviderSelector, type ProviderSelectorOption } from "@/components/ui/providerSelector";
import { PlusIcon, Settings2Icon, Waypoints } from "lucide-react";
import { useMemo } from "react";
import { useTranslation } from "react-i18next";

export type ProviderOption = { name: string };

// Picked by the row that opens the custom-provider sheet, rather than adding a known one.
const CUSTOM_PROVIDER_VALUE = "__custom_provider__";
// Picked by the row that opens the virtual provider sheet. Shown only when the build has virtual providers.
const VIRTUAL_PROVIDER_VALUE = "__virtual_provider__";

interface AddProviderDropdownProps {
	/** Provider names that are already in the sidebar (configured or added) */
	existingInSidebar: Set<string>;
	/** All known provider options to show (e.g. from ProviderNames / allProviders) */
	knownProviders: ProviderOption[];
	onSelectKnownProvider: (name: string) => void;
	onAddCustomProvider: () => void;
	/** Omit in builds without virtual providers: the "Virtual provider…" option is then not offered. */
	onAddVirtualProvider?: () => void;
	disabled?: boolean;
	/** Optional: use compact trigger for empty state */
	variant?: "default" | "empty";
}

export function AddProviderDropdown({
	existingInSidebar,
	knownProviders,
	onSelectKnownProvider,
	onAddCustomProvider,
	onAddVirtualProvider,
	disabled = false,
	variant = "default",
}: AddProviderDropdownProps) {
	const { t } = useTranslation("models");
	const values = useMemo(() => knownProviders.map((p) => p.name), [knownProviders]);
	const excludeValues = useMemo(() => Array.from(existingInSidebar), [existingInSidebar]);
	const footerOptions = useMemo<ProviderSelectorOption[]>(
		() => [
			...(onAddVirtualProvider
				? [{ value: VIRTUAL_PROVIDER_VALUE, label: t("providers.virtualProviderEllipsis"), icon: <Waypoints className="h-4 w-4" /> }]
				: []),
			{ value: CUSTOM_PROVIDER_VALUE, label: t("providers.customProviderEllipsis"), icon: <Settings2Icon className="h-4 w-4" /> },
		],
		[t, onAddVirtualProvider],
	);

	return (
		<ProviderSelector
			mode="add"
			source="values"
			values={values}
			excludeValues={excludeValues}
			footerOptions={footerOptions}
			disabled={disabled}
			searchPlaceholder={t("providers.searchProviders")}
			emptyMessage={t("providers.noProvidersLeft")}
			contentClassName="custom-scrollbar max-h-[min(70vh,24rem)]"
			contentTestId="add-provider-dropdown"
			optionTestId={(value) => {
				if (value === CUSTOM_PROVIDER_VALUE) return "add-provider-option-custom";
				if (value === VIRTUAL_PROVIDER_VALUE) return "add-provider-option-virtual";
				return `add-provider-option-${value}`;
			}}
			onSelect={(value) => {
				if (value === CUSTOM_PROVIDER_VALUE) return onAddCustomProvider();
				if (value === VIRTUAL_PROVIDER_VALUE) return onAddVirtualProvider?.();
				onSelectKnownProvider(value);
			}}
			trigger={
				<Button
					size={variant === "empty" ? "default" : "sm"}
					data-testid="add-provider-btn"
					className={variant === "empty" ? "" : "w-full justify-start"}
					aria-label={t("providers.addNewProviderAria")}
					disabled={disabled}
					variant={"outline"}
				>
					<PlusIcon className="h-4 w-4" />
					{variant === "empty" ? (
						<span>{t("providers.addNewProvider")}</span>
					) : (
						<div className="text-xs">{t("providers.addNewProvider")}</div>
					)}
				</Button>
			}
		/>
	);
}