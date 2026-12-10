import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { getErrorMessage } from "@/lib/store";
import { useDiscoverSSOMutation, useGetSSOConfigQuery, useUpdateSSOConfigMutation } from "@/app/twsl/lib/store/apis/ssoApi";
import type { SSOConfig, SSODiscovery, SSOProtocol } from "@/app/twsl/lib/types/sso";
import { Loader2, PlugZap, RefreshCw, Save } from "lucide-react";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { toast } from "sonner";

const emptyConfig: SSOConfig = {
	enabled: false,
	protocol: "oidc",
	issuer_url: "",
	authorization_url: "",
	token_url: "",
	userinfo_url: "",
	client_id: "",
	client_secret: "",
	scopes: [],
	claims: {},
	admin_roles: [],
	trusted_networks: [],
	default_role: "member",
	auto_provision: true,
	allow_password_login: true,
	button_label: "",
};

function splitList(value: string): string[] {
	return value
		.split(/[\n,]/)
		.map((entry) => entry.trim())
		.filter(Boolean);
}

function joinList(value?: string[]): string {
	return (value ?? []).join(", ");
}

// i18n-ignore: example OIDC scope tokens, not prose
const scopesPlaceholder = "openid, profile, email, offline_access";
// i18n-ignore: example GitHub OAuth scope tokens, not prose
const scopesOauth2Placeholder = "read:user, user:email";

// EndpointRow renders one discovered URL with a copy affordance.
function EndpointRow({ label, value }: { label: string; value?: string }) {
	if (!value) return null;
	return (
		<div className="grid grid-cols-[160px_1fr] gap-2 text-sm">
			<span className="text-muted-foreground">{label}</span>
			<code className="bg-muted/40 rounded-sm px-2 py-1 text-xs break-all">{value}</code>
		</div>
	);
}

export default function SCIMView() {
	const { t } = useTranslation("twsl");
	const { data, isLoading, error } = useGetSSOConfigQuery();
	const [saveConfig, { isLoading: isSaving }] = useUpdateSSOConfigMutation();
	const [discover, { isLoading: isDiscovering }] = useDiscoverSSOMutation();

	const [form, setForm] = useState<SSOConfig>(emptyConfig);
	const [scopes, setScopes] = useState("");
	const [trustedNetworks, setTrustedNetworks] = useState("");
	const [adminRoles, setAdminRoles] = useState("");
	const [discovery, setDiscovery] = useState<SSODiscovery | null>(null);

	// An absent or empty protocol is OIDC, the only protocol before oauth2 existed.
	const protocol: SSOProtocol = form.protocol === "oauth2" ? "oauth2" : "oidc";
	const isOAuth2 = protocol === "oauth2";

	useEffect(() => {
		if (!data) return;
		setForm({ ...emptyConfig, ...data, claims: data.claims ?? {} });
		setScopes(joinList(data.scopes));
		setTrustedNetworks(joinList(data.trusted_networks));
		setAdminRoles(joinList(data.admin_roles));
	}, [data]);

	const patch = (changes: Partial<SSOConfig>) => setForm((current) => ({ ...current, ...changes }));
	const patchClaims = (changes: Partial<NonNullable<SSOConfig["claims"]>>) =>
		setForm((current) => ({ ...current, claims: { ...(current.claims ?? {}), ...changes } }));

	const runDiscover = async () => {
		if (!form.issuer_url.trim()) {
			toast.error(t("sso.issuerRequired"));
			return;
		}
		try {
			const doc = await discover({ issuer_url: form.issuer_url.trim(), trusted_networks: splitList(trustedNetworks) }).unwrap();
			setDiscovery(doc);
			toast.success(t("sso.discoverSuccess"));
		} catch (err) {
			setDiscovery(null);
			toast.error(t("sso.discoverFailed", { message: getErrorMessage(err) }));
		}
	};

	const changeProtocol = (next: SSOProtocol) => {
		patch({ protocol: next });
		// Discovery is OIDC-only, so a result from before the switch no longer applies.
		setDiscovery(null);
	};

	const submit = async () => {
		if (isOAuth2 && form.enabled) {
			const endpoints = [form.authorization_url, form.token_url, form.userinfo_url];
			if (endpoints.some((url) => !url?.trim())) {
				toast.error(t("sso.oauth2EndpointsRequired"));
				return;
			}
		}
		const payload: SSOConfig = {
			...form,
			protocol,
			issuer_url: form.issuer_url.trim(),
			authorization_url: form.authorization_url?.trim() ?? "",
			token_url: form.token_url?.trim() ?? "",
			userinfo_url: form.userinfo_url?.trim() ?? "",
			client_id: form.client_id.trim(),
			scopes: splitList(scopes),
			trusted_networks: splitList(trustedNetworks),
			admin_roles: splitList(adminRoles),
		};
		try {
			await saveConfig(payload).unwrap();
			toast.success(t("sso.saved"));
		} catch (err) {
			toast.error(t("sso.saveFailed", { message: getErrorMessage(err) }));
		}
	};

	if (isLoading) {
		return (
			<div className="text-muted-foreground flex items-center gap-2 p-6 text-sm">
				<Loader2 className="h-4 w-4 animate-spin" />
				{t("sso.loading")}
			</div>
		);
	}

	return (
		<div className="mx-auto w-full max-w-4xl space-y-6" data-testid="sso-settings-view">
			<div>
				<h2 className="text-lg font-semibold">{t("sso.title")}</h2>
				<p className="text-muted-foreground text-sm">{t("sso.description")}</p>
			</div>

			{error ? (
				<div className="border-destructive/40 bg-destructive/5 text-destructive rounded-sm border p-4 text-sm">
					{t("sso.loadFailed", { message: getErrorMessage(error) })}
				</div>
			) : null}

			<section className="space-y-4 rounded-sm border p-4">
				<h3 className="font-medium">{t("sso.provider.title")}</h3>

				<div className="space-y-2">
					<Label htmlFor="sso-protocol">{t("sso.provider.protocol")}</Label>
					<Select value={protocol} onValueChange={(value) => changeProtocol(value as SSOProtocol)}>
						<SelectTrigger id="sso-protocol" data-testid="sso-protocol-select" className="w-full">
							<SelectValue />
						</SelectTrigger>
						<SelectContent>
							<SelectItem value="oidc">{t("sso.provider.protocolOidc")}</SelectItem>
							<SelectItem value="oauth2">{t("sso.provider.protocolOauth2")}</SelectItem>
						</SelectContent>
					</Select>
					<p className="text-muted-foreground text-xs">{t("sso.provider.protocolHelp")}</p>
				</div>

				<div className="space-y-2">
					<Label htmlFor="sso-issuer">{isOAuth2 ? t("sso.provider.issuerOptional") : t("sso.provider.issuer")}</Label>
					<Input
						id="sso-issuer"
						placeholder="https://your-tenant.logto.app/oidc"
						value={form.issuer_url}
						onChange={(event) => patch({ issuer_url: event.target.value })}
					/>
					<p className="text-muted-foreground text-xs">{isOAuth2 ? t("sso.provider.issuerOptionalHelp") : t("sso.provider.issuerHelp")}</p>
				</div>

				{isOAuth2 ? (
					<>
						<div className="space-y-2">
							<Label htmlFor="sso-authorization-url">{t("sso.provider.authorizationUrl")}</Label>
							<Input
								id="sso-authorization-url"
								data-testid="sso-authorization-url-input"
								placeholder="https://github.com/login/oauth/authorize"
								value={form.authorization_url ?? ""}
								onChange={(event) => patch({ authorization_url: event.target.value })}
							/>
							<p className="text-muted-foreground text-xs">{t("sso.provider.authorizationUrlHelp")}</p>
						</div>

						<div className="space-y-2">
							<Label htmlFor="sso-token-url">{t("sso.provider.tokenUrl")}</Label>
							<Input
								id="sso-token-url"
								data-testid="sso-token-url-input"
								placeholder="https://github.com/login/oauth/access_token"
								value={form.token_url ?? ""}
								onChange={(event) => patch({ token_url: event.target.value })}
							/>
							<p className="text-muted-foreground text-xs">{t("sso.provider.tokenUrlHelp")}</p>
						</div>

						<div className="space-y-2">
							<Label htmlFor="sso-userinfo-url">{t("sso.provider.userinfoUrl")}</Label>
							<Input
								id="sso-userinfo-url"
								data-testid="sso-userinfo-url-input"
								placeholder="https://api.github.com/user"
								value={form.userinfo_url ?? ""}
								onChange={(event) => patch({ userinfo_url: event.target.value })}
							/>
							<p className="text-muted-foreground text-xs">{t("sso.provider.userinfoUrlHelp")}</p>
						</div>

						<p className="rounded-sm border p-3 text-xs">{t("sso.provider.oauth2Hint")}</p>
					</>
				) : null}

				<div className="grid gap-4 sm:grid-cols-2">
					<div className="space-y-2">
						<Label htmlFor="sso-client-id">{t("sso.provider.clientId")}</Label>
						<Input id="sso-client-id" value={form.client_id} onChange={(event) => patch({ client_id: event.target.value })} />
					</div>
					<div className="space-y-2">
						<Label htmlFor="sso-client-secret">{t("sso.provider.clientSecret")}</Label>
						<Input
							id="sso-client-secret"
							type="password"
							autoComplete="off"
							value={form.client_secret ?? ""}
							onChange={(event) => patch({ client_secret: event.target.value })}
						/>
						<p className="text-muted-foreground text-xs">{t("sso.provider.clientSecretHelp")}</p>
					</div>
				</div>

				<div className="grid gap-4 sm:grid-cols-2">
					<div className="space-y-2">
						<Label htmlFor="sso-scopes">{t("sso.provider.scopes")}</Label>
						<Input
							id="sso-scopes"
							placeholder={isOAuth2 ? scopesOauth2Placeholder : scopesPlaceholder}
							value={scopes}
							onChange={(event) => setScopes(event.target.value)}
						/>
						{isOAuth2 ? <p className="text-muted-foreground text-xs">{t("sso.provider.scopesOauth2Help")}</p> : null}
					</div>
					<div className="space-y-2">
						<Label htmlFor="sso-audience">{t("sso.provider.audience")}</Label>
						<Input
							id="sso-audience"
							placeholder={t("sso.provider.audiencePlaceholder")}
							value={form.audience ?? ""}
							onChange={(event) => patch({ audience: event.target.value })}
						/>
					</div>
				</div>

				<div className="space-y-2">
					<Label htmlFor="sso-redirect">{t("sso.provider.redirect")}</Label>
					<Input
						id="sso-redirect"
						placeholder={t("sso.provider.redirectPlaceholder")}
						value={form.redirect_url ?? ""}
						onChange={(event) => patch({ redirect_url: event.target.value })}
					/>
					<p className="text-muted-foreground text-xs">{t("sso.provider.redirectHelp")}</p>
				</div>

				<div className="space-y-2">
					<Label htmlFor="sso-networks">{t("sso.provider.trustedNetworks")}</Label>
					<Input
						id="sso-networks"
						placeholder="10.0.0.0/8, idp.internal"
						value={trustedNetworks}
						onChange={(event) => setTrustedNetworks(event.target.value)}
					/>
					<p className="text-muted-foreground text-xs">{t("sso.provider.trustedNetworksHelp")}</p>
				</div>

				{isOAuth2 ? null : (
					<div className="flex items-center gap-2">
						<Button type="button" variant="outline" size="sm" onClick={runDiscover} disabled={isDiscovering}>
							{isDiscovering ? <Loader2 className="mr-2 h-4 w-4 animate-spin" /> : <PlugZap className="mr-2 h-4 w-4" />}
							{t("sso.provider.discover")}
						</Button>
						{discovery ? <Badge variant="success">{t("sso.provider.discovered")}</Badge> : null}
					</div>
				)}

				{discovery && !isOAuth2 ? (
					<div className="space-y-2 rounded-sm border p-3">
						<EndpointRow label={t("sso.provider.issuerLabel")} value={discovery.issuer} />
						<EndpointRow label={t("sso.provider.authorization")} value={discovery.authorization_endpoint} />
						<EndpointRow label={t("sso.provider.token")} value={discovery.token_endpoint} />
						<EndpointRow label={t("sso.provider.jwks")} value={discovery.jwks_uri} />
						<EndpointRow label={t("sso.provider.userinfo")} value={discovery.userinfo_endpoint} />
						{discovery.scopes_supported?.length ? (
							<div className="flex flex-wrap gap-1 pt-1">
								{discovery.scopes_supported.map((scope) => (
									<Badge key={scope} variant="outline">
										{scope}
									</Badge>
								))}
							</div>
						) : null}
					</div>
				) : null}
			</section>

			<section className="space-y-4 rounded-sm border p-4">
				<h3 className="font-medium">{t("sso.claims.title")}</h3>
				<p className="text-muted-foreground text-sm">{t("sso.claims.description")}</p>
				<div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
					{(
						[
							["subject", "sub"],
							["email", "email"],
							["name", "name"],
							["username", "preferred_username"],
							["groups", "groups"],
						] as const
					).map(([key, placeholder]) => (
						<div className="space-y-2" key={key}>
							<Label htmlFor={`sso-claim-${key}`}>{t(`sso.claims.${key}`)}</Label>
							<Input
								id={`sso-claim-${key}`}
								placeholder={placeholder}
								value={form.claims?.[key] ?? ""}
								onChange={(event) => patchClaims({ [key]: event.target.value })}
							/>
						</div>
					))}
				</div>
			</section>

			<section className="space-y-4 rounded-sm border p-4">
				<h3 className="font-medium">{t("sso.provisioning.title")}</h3>

				<div className="flex items-center justify-between gap-4">
					<div>
						<Label htmlFor="sso-auto-provision">{t("sso.provisioning.autoProvision")}</Label>
						<p className="text-muted-foreground text-xs">{t("sso.provisioning.autoProvisionHelp")}</p>
					</div>
					<Switch
						id="sso-auto-provision"
						checked={form.auto_provision ?? true}
						onCheckedChange={(checked) => patch({ auto_provision: checked })}
					/>
				</div>

				<div className="grid gap-4 sm:grid-cols-2">
					<div className="space-y-2">
						<Label htmlFor="sso-default-role">{t("sso.provisioning.defaultRole")}</Label>
						<Select value={form.default_role ?? "member"} onValueChange={(role) => patch({ default_role: role })}>
							<SelectTrigger id="sso-default-role" className="w-full">
								<SelectValue />
							</SelectTrigger>
							<SelectContent>
								<SelectItem value="admin">{t("sso.roles.admin")}</SelectItem>
								<SelectItem value="member">{t("sso.roles.member")}</SelectItem>
								<SelectItem value="viewer">{t("sso.roles.viewer")}</SelectItem>
							</SelectContent>
						</Select>
					</div>
					<div className="space-y-2">
						<Label htmlFor="sso-admin-roles">{t("sso.provisioning.adminRoles")}</Label>
						<Input
							id="sso-admin-roles"
							placeholder="bifrost-admin"
							value={adminRoles}
							onChange={(event) => setAdminRoles(event.target.value)}
						/>
						<p className="text-muted-foreground text-xs">{t("sso.provisioning.adminRolesHelp")}</p>
					</div>
				</div>
			</section>

			<section className="space-y-4 rounded-sm border p-4">
				<h3 className="font-medium">{t("sso.login.title")}</h3>
				<div className="grid gap-4 sm:grid-cols-2">
					<div className="space-y-2">
						<Label htmlFor="sso-button-label">{t("sso.login.buttonLabel")}</Label>
						<Input
							id="sso-button-label"
							placeholder={t("sso.login.buttonLabelPlaceholder")}
							value={form.button_label ?? ""}
							onChange={(event) => patch({ button_label: event.target.value })}
						/>
					</div>
				</div>
				<div className="flex items-center justify-between gap-4">
					<div>
						<Label htmlFor="sso-allow-password">{t("sso.login.allowPassword")}</Label>
						<p className="text-muted-foreground text-xs">{t("sso.login.allowPasswordHelp")}</p>
					</div>
					<Switch
						id="sso-allow-password"
						checked={form.allow_password_login ?? true}
						onCheckedChange={(checked) => patch({ allow_password_login: checked })}
					/>
				</div>
				<div className="flex items-center justify-between gap-4">
					<div>
						<Label htmlFor="sso-enabled">{t("sso.login.enabled")}</Label>
						<p className="text-muted-foreground text-xs">{t("sso.login.enabledHelp")}</p>
					</div>
					<Switch id="sso-enabled" checked={form.enabled} onCheckedChange={(checked) => patch({ enabled: checked })} />
				</div>
			</section>

			<div className="flex justify-end gap-2">
				<Button type="button" variant="outline" onClick={() => data && setForm({ ...emptyConfig, ...data })} disabled={isSaving}>
					<RefreshCw className="mr-2 h-4 w-4" />
					{t("sso.reset")}
				</Button>
				<Button type="button" onClick={submit} isLoading={isSaving} disabled={isSaving} data-testid="sso-save">
					<Save className="mr-2 h-4 w-4" />
					{t("sso.save")}
				</Button>
			</div>
		</div>
	);
}