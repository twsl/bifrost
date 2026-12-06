import type { CircuitBreakerPolicy } from "@/lib/types/circuitBreaker";
import { describe, expect, it } from "vitest";
import { emptySignal, formDefaults, toRequest } from "./circuitBreakerSheet.utils";

const policy = (signals: CircuitBreakerPolicy["condition"]["signals"]): CircuitBreakerPolicy => ({
	name: "p",
	enabled: true,
	primary_provider: "azure",
	primary_model: "gpt-4o-ptu",
	fallback_provider: "azure",
	fallback_model: "gpt-4o-paygo",
	primary_key_ids: ["key-a"],
	condition: { operator: "OR", signals },
	default_cooldown: 30_000_000_000,
	cooldown_header: "",
});

describe("circuit breaker signal form conversions", () => {
	it("loads an exact status signal into the form", () => {
		const form = formDefaults(policy([{ source: "response_status", status_code: 429 }]));
		expect(form.signals[0]).toMatchObject({
			source: "response_status",
			status_mode: "equals",
			status_code: "429",
			status_min: "",
			status_max: "",
		});
	});

	it("loads a status range into the form", () => {
		const form = formDefaults(policy([{ source: "response_status", status_min: 500, status_max: 599 }]));
		expect(form.signals[0]).toMatchObject({ source: "response_status", status_mode: "range", status_min: "500", status_max: "599" });
	});

	it("treats a header signal with no source as a response header", () => {
		const form = formDefaults(policy([{ source: "response_header", header_name: "X-Spill", header_value: "true" }]));
		expect(form.signals[0]).toMatchObject({ source: "response_header", mode: "equals", header_name: "X-Spill", match_value: "true" });
	});

	it("round trips status and header signals through toRequest", () => {
		const original = policy([
			{ source: "response_status", status_code: 429 },
			{ source: "response_status", status_min: 500, status_max: 599 },
			{ source: "response_header", header_name: "X-Spill", header_contains: "north" },
		]);
		const request = toRequest(formDefaults(original));
		expect(request.condition.signals).toEqual([
			{ source: "response_status", status_code: 429 },
			{ source: "response_status", status_min: 500, status_max: 599 },
			{ source: "response_header", header_name: "X-Spill", header_contains: "north" },
		]);
	});

	it("omits empty range bounds instead of sending zero", () => {
		const form = formDefaults(null);
		form.signals = [
			{
				...emptySignal(),
				source: "response_status",
				status_mode: "range",
				status_min: "500",
			},
		];
		expect(toRequest(form).condition.signals).toEqual([{ source: "response_status", status_min: 500 }]);
	});
});