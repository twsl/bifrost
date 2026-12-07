// Runtime registry for the virtual-provider rotation store. OSS owns the seam
// and registers nothing; the twsl build fills it from its RTK Query hooks.

import type { RotationRule, RotationRulesResponse } from "@/lib/types/rotationGroups";

export type RotationQueryHook<TData, TArg = void> = (
	arg: TArg,
	options?: { pollingInterval?: number; skip?: boolean; refetchOnMountOrArgChange?: boolean },
) => { data?: TData; isLoading: boolean; error?: unknown; refetch: () => unknown };

export type RotationMutationHook<TResult, TArg> = () => readonly [
	(arg: TArg) => { unwrap: () => Promise<TResult> },
	{ isLoading: boolean },
];

export interface RotationGroupsStore {
	useListRotationGroupsQuery: RotationQueryHook<RotationRulesResponse>;
	useCreateRotationGroupMutation: RotationMutationHook<RotationRule, RotationRule>;
	useUpdateRotationGroupMutation: RotationMutationHook<RotationRule, { model: string; data: RotationRule }>;
	useDeleteRotationGroupMutation: RotationMutationHook<{ status: string }, string>;
}

let store: RotationGroupsStore | undefined;

export function registerRotationGroupsStore(registered: RotationGroupsStore): void {
	store = registered;
}

export function getRotationGroupsStore(): RotationGroupsStore | undefined {
	return store;
}