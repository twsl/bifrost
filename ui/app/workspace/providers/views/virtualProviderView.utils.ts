import type {
	VirtualProvider,
	VirtualProviderEntry,
	VirtualProviderEntryType,
	VirtualProviderMember,
	VirtualProviderStrategy,
} from "@/lib/types/virtualProviders";

/** Moves the item at `from` to `to`. Returns the same array when nothing moves. */
function moveItem<T>(items: T[], from: number, to: number): T[] {
	if (from === to || from < 0 || to < 0 || from >= items.length || to >= items.length) {
		return items;
	}
	const next = items.slice();
	const [moved] = next.splice(from, 1);
	next.splice(to, 0, moved);
	return next;
}

/** Moves the entry at `from` to `to`. Returns the same array when nothing moves. */
export function reorderEntries(entries: VirtualProviderEntry[], from: number, to: number): VirtualProviderEntry[] {
	return moveItem(entries, from, to);
}

/** Moves the member at `from` to `to`. Returns the same array when nothing moves. */
export function reorderMembers<T extends VirtualProviderMember | object>(members: T[], from: number, to: number): T[] {
	return moveItem(members, from, to);
}

/** Replaces the entry with the same id, or appends it when no entry has that id. */
export function upsertEntry(entries: VirtualProviderEntry[], entry: VirtualProviderEntry): VirtualProviderEntry[] {
	const index = entries.findIndex((existing) => existing.id === entry.id);
	if (index < 0) {
		return [...entries, entry];
	}
	return entries.map((existing, i) => (i === index ? entry : existing));
}

/** A model entry is `provider/model`; a group entry is shown by its name. */
export function entryLabel(entry: VirtualProviderEntry): string {
	if (entry.type === "group") {
		return entry.name ?? "";
	}
	return `${entry.provider ?? ""}/${entry.model ?? ""}`;
}

/** The requested names an entry answers through deployments: its own, plus each group member's. */
export function deploymentCount(entry: VirtualProviderEntry): number {
	const requested = new Set(Object.keys(entry.deployments ?? {}));
	if (entry.type === "group") {
		for (const member of entry.members ?? []) {
			for (const name of Object.keys(member.deployments ?? {})) {
				requested.add(name);
			}
		}
	}
	return requested.size;
}

/** The entry's deployment mappings as "requested → upstream" pairs, for a cell tooltip. */
export function deploymentsTitle(entry: VirtualProviderEntry): string {
	const pairs = Object.entries(entry.deployments ?? {}).map(([requested, upstream]) => `${requested} → ${upstream}`);
	if (entry.type === "group") {
		for (const member of entry.members ?? []) {
			for (const [requested, upstream] of Object.entries(member.deployments ?? {})) {
				pairs.push(`${requested} → ${upstream}`);
			}
		}
	}
	return pairs.join("; ");
}

/** Weights only pick the order when the provider is weighted; the other strategies ignore them. */
export function showWeightColumn(strategy: VirtualProviderStrategy): boolean {
	return strategy === "weighted" || strategy === "weighted-round-robin";
}

/** Rows can be dragged only when the strategy walks entries in listed order (ordered or fill-first), so the listed order decides which target serves first. */
export function isEntryReorderable(strategy: VirtualProviderStrategy): boolean {
	return strategy === "ordered" || strategy === "fill-first";
}

/** The upstream models configured behind a registered model name: a group's members, or the model entry itself. */
export function configuredModelCount(entry: VirtualProviderEntry): number {
	return entry.type === "group" ? (entry.members?.length ?? 0) : 1;
}

/** Every strategy the API accepts, in the order the pickers show them. */
export const virtualProviderStrategies: VirtualProviderStrategy[] = [
	"ordered",
	"weighted",
	"round-robin",
	"weighted-round-robin",
	"fill-first",
];

type StrategyLabelKey =
	| "virtualProviders.strategyOrdered"
	| "virtualProviders.strategyWeighted"
	| "virtualProviders.strategyRoundRobin"
	| "virtualProviders.strategyWeightedRoundRobin"
	| "virtualProviders.strategyFillFirst";

type StrategyHintKey =
	| "virtualProviders.strategyOrderedHint"
	| "virtualProviders.strategyWeightedHint"
	| "virtualProviders.strategyRoundRobinHint"
	| "virtualProviders.strategyWeightedRoundRobinHint"
	| "virtualProviders.strategyFillFirstHint";

export function strategyLabelKey(strategy: VirtualProviderStrategy): StrategyLabelKey {
	switch (strategy) {
		case "weighted":
			return "virtualProviders.strategyWeighted";
		case "round-robin":
			return "virtualProviders.strategyRoundRobin";
		case "weighted-round-robin":
			return "virtualProviders.strategyWeightedRoundRobin";
		case "fill-first":
			return "virtualProviders.strategyFillFirst";
		default:
			return "virtualProviders.strategyOrdered";
	}
}

export function strategyHintKey(strategy: VirtualProviderStrategy): StrategyHintKey {
	switch (strategy) {
		case "weighted":
			return "virtualProviders.strategyWeightedHint";
		case "round-robin":
			return "virtualProviders.strategyRoundRobinHint";
		case "weighted-round-robin":
			return "virtualProviders.strategyWeightedRoundRobinHint";
		case "fill-first":
			return "virtualProviders.strategyFillFirstHint";
		default:
			return "virtualProviders.strategyOrderedHint";
	}
}

export function removeEntry(entries: VirtualProviderEntry[], entryId: string): VirtualProviderEntry[] {
	return entries.filter((entry) => entry.id !== entryId);
}

/** Whether an entry serves requests. An unset enabled flag means enabled, matching entries stored before it existed. */
export function isEntryEnabled(entry: VirtualProviderEntry): boolean {
	return entry.enabled ?? true;
}

/** The entries with one entry's enabled flag set. Returns the same list when no entry has the id. */
export function setEntryEnabled(entries: VirtualProviderEntry[], entryId: string, enabled: boolean): VirtualProviderEntry[] {
	if (!entries.some((entry) => entry.id === entryId)) {
		return entries;
	}
	return entries.map((entry) => (entry.id === entryId ? { ...entry, enabled } : entry));
}

/** The full PUT body: the server replaces the provider, so unchanged fields are sent back as they are. */
export function buildProviderUpdate(
	provider: VirtualProvider,
	patch: { strategy?: VirtualProviderStrategy; entries?: VirtualProviderEntry[] },
): VirtualProvider {
	return {
		name: provider.name,
		strategy: patch.strategy ?? provider.strategy,
		blueprint: provider.blueprint,
		entries: patch.entries ?? provider.entries ?? [],
	};
}

export interface DeploymentRow {
	requested: string;
	upstream: string;
}

export interface MemberFormRow {
	provider: string;
	model: string;
	key_name: string;
	key_id: string;
	weight: string;
	/** The member's deployment rows, carried through the form unchanged. */
	deployments?: DeploymentRow[];
}

/** Form state of the entry sheet. Weights stay strings until the entry is built. */
export interface EntryFormValues {
	provider: string;
	model: string;
	key_name: string;
	key_id: string;
	weight: string;
	name: string;
	strategy: VirtualProviderStrategy;
	members: MemberFormRow[];
	deployments: DeploymentRow[];
	/** Carried through the form unchanged: the enable toggle lives on the entry row, not in this sheet. */
	enabled: boolean;
}

/** The form's starting values: the entry being edited, or an empty entry of the kind. */
export function entryToFormValues(kind: VirtualProviderEntryType, entry?: VirtualProviderEntry): EntryFormValues {
	const base: EntryFormValues = {
		provider: "",
		model: "",
		key_name: "",
		key_id: "",
		weight: "1",
		name: "",
		strategy: "weighted",
		members: [],
		deployments: deploymentsToRows(entry?.deployments),
		enabled: entry?.enabled ?? true,
	};
	if (kind === "group") {
		const members = entry?.members?.length ? entry.members : [];
		return {
			...base,
			weight: String(entry?.weight ?? 1),
			name: entry?.name ?? "",
			strategy: entry?.strategy ?? "weighted",
			members: members.length
				? members.map((member) => ({
						provider: member.provider,
						model: member.model,
						key_name: member.key_name ?? "",
						key_id: member.key_id ?? "",
						weight: String(member.weight),
						deployments: deploymentsToRows(member.deployments),
					}))
				: [{ provider: "", model: "", key_name: "", key_id: "", weight: "1", deployments: [] }],
		};
	}
	return {
		...base,
		weight: String(entry?.weight ?? 1),
		provider: entry?.provider ?? "",
		model: entry?.model ?? "",
		key_name: entry?.key_name ?? "",
		key_id: entry?.key_id ?? "",
	};
}

/** Requested model to upstream model, as one editable row each. */
export function deploymentsToRows(deployments?: Record<string, string>): DeploymentRow[] {
	return Object.entries(deployments ?? {}).map(([requested, upstream]) => ({ requested, upstream }));
}

/**
 * The deployments map for an entry. Blank rows are dropped and the key is left out
 * entirely when no row is left, so an entry without deployments stays without them.
 */
export function rowsToDeployments(rows: DeploymentRow[]): Record<string, string> | undefined {
	const map: Record<string, string> = {};
	for (const row of rows) {
		const requested = row.requested.trim();
		const upstream = row.upstream.trim();
		if (requested && upstream) {
			map[requested] = upstream;
		}
	}
	return Object.keys(map).length > 0 ? map : undefined;
}

/** A weight field as a number. The sheet's schema has already rejected anything that is not a number of 0 or more. */
export function parseWeight(value: string): number {
	return Number(value.trim());
}

/** Builds the entry the form describes, keeping the id it was given. A disabled entry keeps its flag; an enabled one leaves it out, as stored entries did before the flag existed. */
export function buildEntryFromForm(id: string, kind: VirtualProviderEntryType, values: EntryFormValues): VirtualProviderEntry {
	const deployments = rowsToDeployments(values.deployments);
	const enabled = values.enabled === false ? { enabled: false } : {};
	if (kind === "group") {
		const groupName = values.name.trim();
		return {
			id,
			type: "group",
			...enabled,
			name: groupName,
			weight: parseWeight(values.weight),
			strategy: values.strategy,
			members: values.members.map((member) => {
				// A member without deployments of its own answers the registered
				// group name with its model, as the auto blueprint builds them, so
				// the name is exposed as a model of this provider.
				const memberDeployments =
					rowsToDeployments(member.deployments ?? []) ?? (groupName && member.model.trim() ? { [groupName]: member.model } : undefined);
				return {
					provider: member.provider,
					model: member.model,
					...(member.key_name ? { key_name: member.key_name, key_id: member.key_id || undefined } : {}),
					weight: parseWeight(member.weight),
					...(memberDeployments ? { deployments: memberDeployments } : {}),
				};
			}),
			deployments,
		};
	}
	return {
		id,
		type: "model",
		...enabled,
		weight: parseWeight(values.weight),
		provider: values.provider,
		model: values.model,
		...(values.key_name ? { key_name: values.key_name, key_id: values.key_id || undefined } : {}),
		deployments,
	};
}