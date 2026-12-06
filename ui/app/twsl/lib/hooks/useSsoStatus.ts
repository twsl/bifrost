import { getApiBaseUrl } from "@/lib/utils/port";
import type { SSOStatus } from "@/app/twsl/lib/types/sso";
import { useEffect, useState } from "react";

// useSsoStatus reads the edition's public SSO status. A build without the
// edition endpoints answers 404 and the login page keeps its password form.
export function useSsoStatus(): { status: SSOStatus | null; loading: boolean } {
	const [status, setStatus] = useState<SSOStatus | null>(null);
	const [loading, setLoading] = useState(true);

	useEffect(() => {
		let cancelled = false;
		fetch(`${getApiBaseUrl()}/sso/status`, { credentials: "include" })
			.then((response) => (response.ok ? response.json() : null))
			.then((data: SSOStatus | null) => {
				if (!cancelled) setStatus(data);
			})
			.catch(() => {
				if (!cancelled) setStatus(null);
			})
			.finally(() => {
				if (!cancelled) setLoading(false);
			});
		return () => {
			cancelled = true;
		};
	}, []);

	return { status, loading };
}

// ssoErrorFromLocation reads the message the callback appends when a login
// fails, so the login page can show it once.
export function ssoErrorFromLocation(): string | null {
	if (typeof window === "undefined") return null;
	const error = new URLSearchParams(window.location.search).get("sso_error");
	return error && error.trim() !== "" ? error : null;
}