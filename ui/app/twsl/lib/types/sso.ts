// Wire contracts for the edition's SSO settings, discovery preview and
// provisioned user directory. They mirror twsl/types/sso.go.
export interface SSOClaimsMapping {
	subject?: string;
	email?: string;
	name?: string;
	username?: string;
	groups?: string;
}

export interface SSOConfig {
	enabled: boolean;
	issuer_url: string;
	client_id: string;
	client_secret?: string;
	redirect_url?: string;
	scopes?: string[];
	audience?: string;
	trusted_networks?: string[];
	claims?: SSOClaimsMapping;
	default_role?: string;
	admin_roles?: string[];
	allow_password_login?: boolean;
	auto_provision?: boolean;
	button_label?: string;
}

export interface SSOStatus {
	enabled: boolean;
	button_label?: string;
	allow_password_login: boolean;
	password_login_available: boolean;
}

export interface SSODiscovery {
	issuer: string;
	authorization_endpoint: string;
	token_endpoint: string;
	userinfo_endpoint?: string;
	jwks_uri: string;
	end_session_endpoint?: string;
	scopes_supported?: string[];
	claims_supported?: string[];
	response_types_supported?: string[];
	code_challenge_methods_supported?: string[];
}

export type SSORole = "admin" | "member" | "viewer";

export interface SSOUser {
	id: number;
	subject: string;
	issuer: string;
	email: string;
	name: string;
	username: string;
	role: SSORole;
	active: boolean;
	source: "idp" | "admin";
	last_login_at?: string;
	created_at?: string;
	updated_at?: string;
}

export interface ListSSOUsersResponse {
	users: SSOUser[];
	count: number;
}