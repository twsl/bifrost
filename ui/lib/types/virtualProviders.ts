export type VirtualProviderStrategy = "weighted" | "ordered" | "round-robin" | "weighted-round-robin" | "fill-first";

/** A blueprint proposes a provider's entries instead of starting empty. "auto" groups catalog models by their stripped name. */
export type VirtualProviderBlueprint = "auto";

export type VirtualProviderEntryType = "model" | "group";

export interface VirtualProviderMember {
	provider: string;
	model: string;
	key_id?: string;
	key_name?: string;
	weight: number;
	/** Requested model to upstream model for this member. */
	deployments?: Record<string, string>;
}

/** One entry of a virtual provider: a single model, or a named group of members. */
export interface VirtualProviderEntry {
	id: string;
	type: VirtualProviderEntryType;
	/** Group entries only. */
	name?: string;
	weight: number;
	/** Model entries only. */
	provider?: string;
	/** Model entries only. */
	model?: string;
	key_id?: string;
	key_name?: string;
	/** Group entries only: how the members are ordered. */
	strategy?: VirtualProviderStrategy;
	/** Group entries only. */
	members?: VirtualProviderMember[];
	/** Requested model to upstream model. */
	deployments?: Record<string, string>;
	/** Set false to keep the entry configured but out of rotation. Unset means enabled. */
	enabled?: boolean;
}

export interface VirtualProvider {
	name: string;
	strategy: VirtualProviderStrategy;
	/** Set when the entries were proposed by a blueprint; routing always reads the stored entries. */
	blueprint?: VirtualProviderBlueprint;
	entries: VirtualProviderEntry[];
}

/** An entry with targets that have reached a limit and are left out of the rotation. */
export interface VirtualProviderEntryLimit {
	entry_id: string;
	limited: number;
	total: number;
	reason: "cooldown" | "usage_budget" | "governance";
}

export interface VirtualProvidersResponse {
	providers: VirtualProvider[];
	count: number;
	/** Keyed by virtual provider name. */
	limited?: Record<string, VirtualProviderEntryLimit[]>;
}