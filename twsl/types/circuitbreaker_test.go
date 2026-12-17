package types

import (
	"strings"
	"testing"
	"time"
)

func validPolicy(signal CircuitBreakerSignal) CircuitBreakerPolicy {
	return CircuitBreakerPolicy{
		Name:             "p",
		PrimaryProvider:  "azure",
		PrimaryModel:     "gpt-4o-ptu",
		FallbackProvider: "azure",
		FallbackModel:    "gpt-4o-paygo",
		Condition: CircuitBreakerCondition{
			Operator: "OR",
			Signals:  []CircuitBreakerSignal{signal},
		},
		DefaultCooldown: CircuitBreakerDuration{Duration: time.Minute},
	}
}

func TestValidateCircuitBreakerSignalSources(t *testing.T) {
	cases := []struct {
		name    string
		signal  CircuitBreakerSignal
		wantErr string
	}{
		{
			name:   "exact status",
			signal: CircuitBreakerSignal{Source: CircuitBreakerSourceStatus, StatusCode: 429},
		},
		{
			name:   "status range",
			signal: CircuitBreakerSignal{Source: CircuitBreakerSourceStatus, StatusMin: 500, StatusMax: 599},
		},
		{
			name:   "header signal defaults its source",
			signal: CircuitBreakerSignal{HeaderName: "X-Spill"},
		},
		{
			name:    "status with no value",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceStatus},
			wantErr: "has no status",
		},
		{
			name:    "status mixed with header",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceStatus, StatusCode: 429, HeaderName: "X-Spill"},
			wantErr: "sets header fields",
		},
		{
			name:    "exact status mixed with range",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceStatus, StatusCode: 429, StatusMax: 499},
			wantErr: "mixes an exact status",
		},
		{
			name:    "status out of range",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceStatus, StatusCode: 99},
			wantErr: "invalid status",
		},
		{
			name:    "inverted range",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceStatus, StatusMin: 500, StatusMax: 400},
			wantErr: "minimum status above",
		},
		{
			name:    "header signal with status",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceHeader, HeaderName: "X-Spill", StatusCode: 429},
			wantErr: "sets status fields",
		},
		{
			name:   "usage budget signal",
			signal: CircuitBreakerSignal{Source: CircuitBreakerSourceUsageBudget},
		},
		{
			name:   "governance limit signal",
			signal: CircuitBreakerSignal{Source: CircuitBreakerSourceGovernanceLimit},
		},
		{
			name:    "usage budget with a header field",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceUsageBudget, HeaderName: "X-Spill"},
			wantErr: "sets response fields",
		},
		{
			name:    "governance limit with a status field",
			signal:  CircuitBreakerSignal{Source: CircuitBreakerSourceGovernanceLimit, StatusCode: 429},
			wantErr: "sets response fields",
		},
		{
			name:    "unknown source",
			signal:  CircuitBreakerSignal{Source: "response_body", StatusCode: 429},
			wantErr: "unsupported signal source",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := validPolicy(tc.signal)
			err := ValidateCircuitBreakerPolicy(&policy)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("ValidateCircuitBreakerPolicy: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

// TestValidateCircuitBreakerFallbackOptional pins the fallback contract: a
// policy may name no fallback (a virtual provider supplies the next target),
// but naming only one half of the fallback route is invalid.
func TestValidateCircuitBreakerFallbackOptional(t *testing.T) {
	signal := CircuitBreakerSignal{Source: CircuitBreakerSourceStatus, StatusCode: 429}

	policy := validPolicy(signal)
	policy.FallbackProvider = ""
	policy.FallbackModel = ""
	if err := ValidateCircuitBreakerPolicy(&policy); err != nil {
		t.Fatalf("a fallbackless policy should validate: %v", err)
	}

	for name, mutate := range map[string]func(*CircuitBreakerPolicy){
		"provider only": func(p *CircuitBreakerPolicy) { p.FallbackModel = "" },
		"model only":    func(p *CircuitBreakerPolicy) { p.FallbackProvider = "" },
	} {
		t.Run(name, func(t *testing.T) {
			policy := validPolicy(signal)
			mutate(&policy)
			err := ValidateCircuitBreakerPolicy(&policy)
			if err == nil || !strings.Contains(err.Error(), "set together") {
				t.Fatalf("error = %v, want one containing %q", err, "set together")
			}
		})
	}
}

func TestIsCircuitBreakerLimitSource(t *testing.T) {
	for _, source := range []string{CircuitBreakerSourceUsageBudget, CircuitBreakerSourceGovernanceLimit} {
		if !IsCircuitBreakerLimitSource(source) {
			t.Fatalf("%q should be a limit source", source)
		}
	}
	for _, source := range []string{CircuitBreakerSourceHeader, CircuitBreakerSourceStatus, "", "response_body"} {
		if IsCircuitBreakerLimitSource(source) {
			t.Fatalf("%q should not be a limit source", source)
		}
	}
}
