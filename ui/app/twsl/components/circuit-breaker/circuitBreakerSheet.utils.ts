// Pure form <-> wire conversions for the circuit breaker policy sheet. Kept
// apart from the component so the signal shapes can be tested without a DOM.
import {
	CircuitBreakerOperator,
	CircuitBreakerPolicy,
	CircuitBreakerPolicyRequest,
	CircuitBreakerSignalSource,
	cooldownToDurationString,
} from "@/lib/types/circuitBreaker";

export type SignalMode = "exists" | "equals" | "contains";
export type StatusMode = "equals" | "range";

export interface SignalFormValue {
	source: CircuitBreakerSignalSource;
	mode: SignalMode;
	header_name: string;
	match_value: string;
	status_mode: StatusMode;
	status_code: string;
	status_min: string;
	status_max: string;
}

export interface PolicyFormValue {
	name: string;
	enabled: boolean;
	primary_provider: string;
	primary_model: string;
	fallback_provider: string;
	fallback_model: string;
	primary_key_ids: string[];
	operator: CircuitBreakerOperator;
	signals: SignalFormValue[];
	default_cooldown: string;
	cooldown_header: string;
}

export const emptySignal = (): SignalFormValue => ({
	source: "response_header",
	mode: "exists",
	header_name: "",
	match_value: "",
	status_mode: "equals",
	status_code: "",
	status_min: "",
	status_max: "",
});

export const formDefaults = (policy: CircuitBreakerPolicy | null): PolicyFormValue => ({
	name: policy?.name ?? "",
	enabled: policy?.enabled ?? true,
	primary_provider: policy?.primary_provider ?? "",
	primary_model: policy?.primary_model ?? "",
	fallback_provider: policy?.fallback_provider ?? "",
	fallback_model: policy?.fallback_model ?? "",
	primary_key_ids: policy?.primary_key_ids ?? [],
	operator: policy?.condition.operator ?? "OR",
	signals: policy?.condition.signals.length
		? policy.condition.signals.map((signal) => {
				const defaults = emptySignal();
				if (signal.source === "usage_budget_reached" || signal.source === "governance_limit_reached") {
					return { ...defaults, source: signal.source };
				}
				if ((signal.source ?? "response_header") === "response_status") {
					return {
						...defaults,
						source: "response_status" as CircuitBreakerSignalSource,
						status_mode: (signal.status_code !== undefined ? "equals" : "range") as StatusMode,
						status_code: signal.status_code !== undefined ? String(signal.status_code) : "",
						status_min: signal.status_min !== undefined ? String(signal.status_min) : "",
						status_max: signal.status_max !== undefined ? String(signal.status_max) : "",
					};
				}
				return {
					...defaults,
					source: (signal.source ?? "response_header") as CircuitBreakerSignalSource,
					mode: (signal.header_value !== undefined ? "equals" : signal.header_contains !== undefined ? "contains" : "exists") as SignalMode,
					header_name: signal.header_name ?? "",
					match_value: signal.header_value ?? signal.header_contains ?? "",
				};
			})
		: [emptySignal()],
	default_cooldown: cooldownToDurationString(policy?.default_cooldown),
	cooldown_header: policy?.cooldown_header ?? "",
});

export const toRequest = (data: PolicyFormValue): CircuitBreakerPolicyRequest => ({
	name: data.name.trim(),
	enabled: data.enabled,
	primary_provider: data.primary_provider.trim(),
	primary_model: data.primary_model.trim(),
	fallback_provider: data.fallback_provider.trim(),
	fallback_model: data.fallback_model.trim(),
	primary_key_ids: data.primary_key_ids,
	condition: {
		operator: data.operator,
		signals: data.signals.map((signal) =>
			signal.source === "usage_budget_reached" || signal.source === "governance_limit_reached"
				? { source: signal.source }
				: signal.source === "response_status"
					? {
							source: "response_status" as const,
							...(signal.status_mode === "equals"
								? { status_code: Number(signal.status_code) }
								: {
										...(signal.status_min.trim() ? { status_min: Number(signal.status_min) } : {}),
										...(signal.status_max.trim() ? { status_max: Number(signal.status_max) } : {}),
									}),
						}
					: {
							source: "response_header" as const,
							header_name: signal.header_name.trim(),
							...(signal.mode === "equals"
								? { header_value: signal.match_value.trim() }
								: signal.mode === "contains"
									? { header_contains: signal.match_value.trim() }
									: {}),
						},
		),
	},
	default_cooldown: data.default_cooldown.trim() || "30s",
	cooldown_header: data.cooldown_header.trim() || undefined,
});