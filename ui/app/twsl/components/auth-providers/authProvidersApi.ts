import { baseApi } from "@/lib/store/apis/baseApi";

export type AuthKind = "claude" | "codex";

// AuthAccountView mirrors the credential-free account shape the gateway returns.
export type AuthAccountView = {
	id: string;
	kind: string;
	provider: string;
	name: string;
	email?: string;
	account_id?: string;
	organization_id?: string;
	plan?: string;
	expires_at: string;
	enabled: boolean;
	status: string;
	last_refresh?: string;
	last_error?: string;
};

// AuthStart is what a sign-in start returns: dario's authorization URL for
// both subscriptions, plus the state the pasted code is checked against.
export type AuthStart = {
	kind: AuthKind;
	provider: string;
	flow: "code";
	state: string;
	authorize_url: string;
};

export const authProvidersApi = baseApi.injectEndpoints({
	endpoints: (builder) => ({
		startAuthSignIn: builder.mutation<AuthStart, AuthKind>({
			query: (kind) => ({ url: `/auth-providers/${kind}/sign-in`, method: "POST" }),
		}),
		completeAuthSignIn: builder.mutation<AuthAccountView, { kind: AuthKind; state: string; code: string }>({
			query: ({ kind, state, code }) => ({
				url: `/auth-providers/${kind}/sign-in/complete`,
				method: "POST",
				body: { state, code },
			}),
			invalidatesTags: ["AuthProviderAccounts"],
		}),
		listAuthAccounts: builder.query<{ accounts: AuthAccountView[]; count: number }, AuthKind>({
			query: (kind) => `/auth-providers/${kind}/accounts`,
			providesTags: ["AuthProviderAccounts"],
		}),
	}),
});

export const { useStartAuthSignInMutation, useCompleteAuthSignInMutation, useListAuthAccountsQuery } = authProvidersApi;