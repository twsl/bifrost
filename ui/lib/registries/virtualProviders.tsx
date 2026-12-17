// Runtime registry for the virtual provider store. OSS owns the seam and
// registers nothing, so every hook below answers "unavailable" and the
// providers page hides the virtual provider entry points. The twsl build fills
// the registry from its RTK Query hooks (app/twsl/lib/registrations).

import type { VirtualProvider, VirtualProvidersResponse } from "@/lib/types/virtualProviders";

export type VirtualProviderQueryHook<TData, TArg = void> = (
	arg: TArg,
	options?: { pollingInterval?: number; skip?: boolean; refetchOnMountOrArgChange?: boolean },
) => { data?: TData; isLoading: boolean; error?: unknown; refetch: () => unknown };

export type VirtualProviderMutationHook<TResult, TArg> = () => readonly [
	(arg: TArg) => { unwrap: () => Promise<TResult> },
	{ isLoading: boolean },
];

export interface VirtualProvidersStore {
	useListVirtualProvidersQuery: VirtualProviderQueryHook<VirtualProvidersResponse>;
	useProposeVirtualProviderQuery: VirtualProviderQueryHook<VirtualProvider, string>;
	useCreateVirtualProviderMutation: VirtualProviderMutationHook<VirtualProvider, VirtualProvider>;
	useUpdateVirtualProviderMutation: VirtualProviderMutationHook<VirtualProvider, { name: string; data: VirtualProvider }>;
	useRefreshVirtualProviderModelsMutation: VirtualProviderMutationHook<VirtualProvider, string>;
	useDeleteVirtualProviderMutation: VirtualProviderMutationHook<{ status: string }, string>;
}

let store: VirtualProvidersStore | undefined;

/** Registers (or replaces) the store. Called once at module load by the injected build. */
export function registerVirtualProvidersStore(registered: VirtualProvidersStore): void {
	store = registered;
}

/** Returns the registered store, or undefined in builds without virtual providers. */
export function getVirtualProvidersStore(): VirtualProvidersStore | undefined {
	return store;
}

// The store is fixed for the lifetime of a build, so each hook below makes the
// same call on every render: the registered hook, or the unavailable stand-in.

const unavailableQuery: VirtualProviderQueryHook<VirtualProvidersResponse> = () => ({
	data: undefined,
	isLoading: false,
	refetch: () => undefined,
});

function unavailableMutation<TResult, TArg>(): ReturnType<VirtualProviderMutationHook<TResult, TArg>> {
	return [
		() => ({ unwrap: () => Promise.reject(new Error("Virtual providers are not available in this build")) }),
		{ isLoading: false },
	] as const;
}

export function useVirtualProviderList(options?: { skip?: boolean; pollingInterval?: number }) {
	const useList = store?.useListVirtualProvidersQuery ?? unavailableQuery;
	return useList(undefined, { skip: !store || options?.skip, pollingInterval: options?.pollingInterval });
}

const unavailableProposalQuery: VirtualProviderQueryHook<VirtualProvider, string> = () => ({
	data: undefined,
	isLoading: false,
	refetch: () => undefined,
});

/** The provider a blueprint proposes, fetched only when one is selected. */
export function useVirtualProviderProposal(blueprint: string, skip: boolean) {
	const usePropose = store?.useProposeVirtualProviderQuery ?? unavailableProposalQuery;
	return usePropose(blueprint, { skip: !store || skip });
}

export function useVirtualProviderCreate() {
	const useCreate = store?.useCreateVirtualProviderMutation ?? unavailableMutation<VirtualProvider, VirtualProvider>;
	return useCreate();
}

export function useVirtualProviderUpdate() {
	const useUpdate =
		store?.useUpdateVirtualProviderMutation ?? unavailableMutation<VirtualProvider, { name: string; data: VirtualProvider }>;
	return useUpdate();
}

export function useVirtualProviderRefresh() {
	const useRefresh = store?.useRefreshVirtualProviderModelsMutation ?? unavailableMutation<VirtualProvider, string>;
	return useRefresh();
}

export function useVirtualProviderDelete() {
	const useDelete = store?.useDeleteVirtualProviderMutation ?? unavailableMutation<{ status: string }, string>;
	return useDelete();
}