// Injected edition i18n seam. OSS imports ENTERPRISE_NAMESPACES and
// enterpriseResources from @enterprise/lib/i18n/resources; the alias resolves
// here when the twsl folder is present, otherwise to the OSS no-op fallback.
import twslEn from "../../locales/en/twsl.json";

import usageBudgetEn from "../../locales/en/twsl.dev.json";

export const ENTERPRISE_NAMESPACES = ["twsl", "twsl.dev"] as const;

export const enterpriseResources = {
	en: {
		twsl: twslEn,
		"twsl.dev": usageBudgetEn,
	},
} as const;