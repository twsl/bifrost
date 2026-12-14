import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Separator } from "@/components/ui/separator";
import { getErrorMessage } from "@/lib/store/apis/baseApi";
import type { ProviderKeyAuthMethodProps } from "@/lib/registries/providerKeyAuthMethod";
import { ExternalLink, Loader2, LogIn } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Trans, useTranslation } from "react-i18next";
import type { AuthStart } from "./authProvidersApi";
import { useCompleteAuthSignInMutation, useListAuthAccountsQuery, useStartAuthSignInMutation } from "./authProvidersApi";
import { applySubscriptionToForm, kindForBaseProvider, markSubscriptionAuthType, subscriptionAccountID } from "./subscriptionSignIn.utils";

// SubscriptionSignIn is the key form's sign-in method for anthropic and openai
// keys, modelled on "Sign in with GitHub" for Copilot keys. Both flows follow
// dario: Claude uses its copy-and-paste PKCE redirect, Codex uses the Codex
// CLI's PKCE authorization code. The gateway runs the flow (neither needs a
// localhost callback here) and keeps the account's tokens server-side; on
// success the form records a reference to that account as the key's value, so
// saving it creates a provider key that never expires.
export function SubscriptionSignIn({ baseProvider, form }: ProviderKeyAuthMethodProps) {
	const { t } = useTranslation("twsl");
	const { t: tc } = useTranslation("common");
	const kind = kindForBaseProvider(baseProvider);

	const [startSignIn, { isLoading: isStarting }] = useStartAuthSignInMutation();
	const [completeSignIn, { isLoading: isCompleting }] = useCompleteAuthSignInMutation();
	const { currentData: accountsData } = useListAuthAccountsQuery(kind ?? "claude", { skip: !kind });

	const [started, setStarted] = useState<AuthStart | null>(null);
	const [paste, setPaste] = useState("");
	const [signedIn, setSignedIn] = useState<{ id: string; email?: string } | null>(null);
	const [error, setError] = useState<string | null>(null);
	const generation = useRef(0);
	const markedFor = useRef<string | null>(null);

	// A saved subscription key reopens on whatever auth tab the form defaulted
	// to; flag its block as the subscription method so the submit shaping keeps
	// the reference instead of restoring the other tab's credential.
	const markerAccountID = subscriptionAccountID(form.watch("key.value"));
	useEffect(() => {
		if (markerAccountID && markedFor.current !== markerAccountID) {
			markedFor.current = markerAccountID;
			markSubscriptionAuthType(form, baseProvider);
		}
	}, [markerAccountID, baseProvider, form]);

	const linkedAccount = accountsData?.accounts.find((account) => account.id === markerAccountID);
	const shownAccount = signedIn ?? (linkedAccount ? { id: linkedAccount.id, email: linkedAccount.email } : null);

	const recordAccount = (account: { id: string; email?: string; name?: string }) => {
		applySubscriptionToForm(form, baseProvider, account);
		setSignedIn({ id: account.id, email: account.email });
		setStarted(null);
		setPaste("");
	};

	const start = async () => {
		if (!kind) return;
		generation.current++;
		const gen = generation.current;
		setError(null);
		try {
			const value = await startSignIn(kind).unwrap();
			if (gen !== generation.current) return;
			setStarted(value);
			setPaste("");
		} catch (err) {
			if (gen !== generation.current) return;
			setError(getErrorMessage(err));
		}
	};

	const cancel = () => {
		generation.current++;
		setStarted(null);
		setPaste("");
	};

	const complete = async () => {
		if (!kind || !started || !paste.trim()) return;
		setError(null);
		try {
			const account = await completeSignIn({ kind, state: started.state, code: paste.trim() }).unwrap();
			recordAccount(account);
		} catch (err) {
			setError(getErrorMessage(err));
		}
	};

	if (!kind) return null;

	return (
		<div className="space-y-4" data-testid="subscription-sign-in">
			<Separator />
			<div className="space-y-1.5">
				<p className="text-sm font-medium">{t("authProviders.title")}</p>
				<p className="text-muted-foreground text-sm">{t("authProviders.description")}</p>
			</div>
			{started ? (
				<div className="space-y-3 rounded-sm border p-3 text-sm" data-testid="subscription-sign-in-steps">
					<ol className="space-y-3">
						<li className="flex items-center gap-2">
							<StepNumber n={1} />
							<Trans
								t={t}
								i18nKey="authProviders.openLink"
								components={{
									link: (
										<a
											href={started.authorize_url}
											target="_blank"
											rel="noopener noreferrer"
											className="text-primary inline-flex items-center gap-1 hover:underline"
											data-testid="subscription-sign-in-authorize-link"
										>
											{t("authProviders.openLinkText")} <ExternalLink className="h-3 w-3" />
										</a>
									),
								}}
							/>
						</li>
						<li className="flex items-center gap-2">
							<StepNumber n={2} />
							<span>{t("authProviders.approveAccess")}</span>
						</li>
						<li className="flex items-center gap-2">
							<StepNumber n={3} />
							<span>{kind === "claude" ? t("authProviders.pasteClaudeCode") : t("authProviders.pasteCodexCode")}</span>
						</li>
					</ol>
					<p className="text-muted-foreground text-xs">{t("authProviders.pasteHint")}</p>
					<div className="flex items-center gap-2">
						<Input
							value={paste}
							onChange={(e) => setPaste(e.target.value)}
							placeholder={t("authProviders.pastePlaceholder")}
							data-testid="subscription-code-input"
							className="font-mono"
						/>
						<Button
							type="button"
							variant="outline"
							onClick={complete}
							disabled={!paste.trim() || isCompleting}
							data-testid="subscription-complete-button"
						>
							{isCompleting && <Loader2 className="mr-1 h-4 w-4 animate-spin" />}
							{t("authProviders.complete")}
						</Button>
						<Button type="button" variant="ghost" size="sm" onClick={cancel} data-testid="subscription-sign-in-cancel">
							{tc("cancel")}
						</Button>
					</div>
				</div>
			) : (
				<div className="space-y-2">
					<Button type="button" variant="outline" onClick={start} disabled={isStarting} data-testid="subscription-sign-in-button">
						{isStarting ? <Loader2 className="mr-1 h-4 w-4 animate-spin" /> : <LogIn className="mr-1 h-4 w-4" />}
						{shownAccount
							? t("authProviders.changeAccount")
							: kind === "claude"
								? t("authProviders.signInClaude")
								: t("authProviders.signInCodex")}
					</Button>
					{shownAccount && (
						<>
							<p className="text-sm" data-testid="subscription-sign-in-status">
								{shownAccount.email ? t("authProviders.signedInAs", { email: shownAccount.email }) : t("authProviders.signedIn")}
							</p>
							<p className="text-muted-foreground text-sm">{t("authProviders.signedInHint")}</p>
						</>
					)}
				</div>
			)}
			{error && (
				<p className="text-destructive text-sm" data-testid="subscription-sign-in-error">
					{error}
				</p>
			)}
		</div>
	);
}

// StepNumber is the numbered marker of one sign-in step.
function StepNumber({ n }: { n: number }) {
	return (
		<span className="bg-muted text-muted-foreground flex size-5 shrink-0 items-center justify-center rounded-full text-xs font-medium">
			{n}
		</span>
	);
}