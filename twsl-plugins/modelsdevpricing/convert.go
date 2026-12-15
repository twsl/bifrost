package modelsdevpricing

import (
	"encoding/json"
	"math"
	"slices"
	"strings"

	providerUtils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/framework/modelcatalog/datasheet"
)

// models.dev quotes cost per one million tokens (e.g. "input": 2.5 means
// $2.50 / 1M). Bifrost's datasheet and pricing engine use cost per single
// token (0.0000025) and multiply it by the token count, so every rate must be
// divided by this constant exactly once before it enters a patch.
const tokensPerMillion = 1_000_000

// perToken converts models.dev's per-million-token rate into Bifrost's
// per-token rate. It only ever touches cost fields; limits pass through as
// integers. A negative or non-finite rate is skipped (nil) rather than written
// into a patch.
func perToken(rate *float64) *float64 {
	if rate == nil || *rate < 0 || math.IsNaN(*rate) || math.IsInf(*rate, 0) {
		return nil
	}
	v := *rate / tokensPerMillion
	return &v
}

// pricingPatch converts a models.dev model into a datasheet pricing merge
// patch. It is a pure transformation: no I/O, no logging, no shared state.
// Tiered rates come only from context_over_200k; m.Cost.Tiers is parsed by
// the fetcher but intentionally not converted here (see modelsDevCost).
func pricingPatch(m modelsDevModel) map[string]any {
	patch := make(map[string]any, 8)
	if v := perToken(m.Cost.Input); v != nil {
		patch["input_cost_per_token"] = *v
	}
	if v := perToken(m.Cost.Output); v != nil {
		patch["output_cost_per_token"] = *v
	}
	if v := perToken(m.Cost.CacheRead); v != nil {
		patch["cache_read_input_token_cost"] = *v
	}
	if v := perToken(m.Cost.CacheWrite); v != nil {
		patch["cache_creation_input_token_cost"] = *v
	}
	if rates := m.Cost.ContextOver200k; rates != nil {
		if v := perToken(rates.Input); v != nil {
			patch["input_cost_per_token_above_200k_tokens"] = *v
		}
		if v := perToken(rates.Output); v != nil {
			patch["output_cost_per_token_above_200k_tokens"] = *v
		}
		if v := perToken(rates.CacheRead); v != nil {
			patch["cache_read_input_token_cost_above_200k_tokens"] = *v
		}
	}
	if m.Limit.Context > 0 && m.Limit.Context <= int64(^uint(0)>>1) {
		patch["context_length"] = int(m.Limit.Context)
	}
	if m.Limit.Output > 0 && m.Limit.Output <= int64(^uint(0)>>1) {
		patch["max_output_tokens"] = int(m.Limit.Output)
	}
	if strings.EqualFold(m.Status, "deprecated") {
		patch["is_deprecated"] = true
	}
	return patch
}

// differingPatch drops every patch field whose value already equals the
// upstream datasheet value, so an override carries only the fields
// models.dev actually changes. The input patch is not mutated; the result
// is sized for the caller's remaining fields.
func differingPatch(patch map[string]any, upstream *datasheet.Entry) map[string]any {
	diff := make(map[string]any, len(patch))
	for key, value := range patch {
		if upstreamMatches(key, value, upstream) {
			continue
		}
		diff[key] = value
	}
	return diff
}

// upstreamMatches reports whether the upstream row already holds the patch
// value for key. A field the datasheet leaves unset never matches, so a
// models.dev rate for it stays in the patch.
func upstreamMatches(key string, value any, upstream *datasheet.Entry) bool {
	switch key {
	case "input_cost_per_token":
		return floatFieldMatches(upstream.InputCostPerToken, value)
	case "output_cost_per_token":
		return floatFieldMatches(upstream.OutputCostPerToken, value)
	case "cache_read_input_token_cost":
		return floatFieldMatches(upstream.CacheReadInputTokenCost, value)
	case "cache_creation_input_token_cost":
		return floatFieldMatches(upstream.CacheCreationInputTokenCost, value)
	case "input_cost_per_token_above_200k_tokens":
		return floatFieldMatches(upstream.InputCostPerTokenAbove200kTokens, value)
	case "output_cost_per_token_above_200k_tokens":
		return floatFieldMatches(upstream.OutputCostPerTokenAbove200kTokens, value)
	case "cache_read_input_token_cost_above_200k_tokens":
		return floatFieldMatches(upstream.CacheReadInputTokenCostAbove200kTokens, value)
	case "context_length":
		return intFieldMatches(upstream.ContextLength, value)
	case "max_output_tokens":
		return intFieldMatches(upstream.MaxOutputTokens, value)
	case "is_deprecated":
		v, ok := value.(bool)
		return ok && upstream.IsDeprecated == v
	default:
		return false
	}
}

func floatFieldMatches(upstream *float64, value any) bool {
	if upstream == nil {
		return false
	}
	v, ok := value.(float64)
	return ok && ratesEqual(*upstream, v)
}

func intFieldMatches(upstream *int, value any) bool {
	if upstream == nil {
		return false
	}
	v, ok := value.(int)
	return ok && *upstream == v
}

// ratesEqual compares per-token rates with a small tolerance. Dividing a
// per-million rate by tokensPerMillion can land a few ulps away from the
// same rate written directly in the datasheet, and rates are quoted far
// coarser than this tolerance, so a near-equal pair is the same rate.
func ratesEqual(a, b float64) bool {
	if a == b {
		return true
	}
	diff := math.Abs(a - b)
	if diff <= 1e-12 {
		return true
	}
	scale := math.Max(math.Abs(a), math.Abs(b))
	return diff <= scale*1e-9
}

// marshalPatch encodes a patch with sorted keys. Byte-stable output keeps
// change detection reliable across syncs.
func marshalPatch(patch map[string]any) (json.RawMessage, error) {
	b, err := providerUtils.MarshalSorted(patch)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

// isTextModel filters out image/audio/video-only models, which cannot be
// priced with a chat completion rate. An empty modality list is treated as
// text so partial upstream records are not silently dropped.
func isTextModel(m modelsDevModel) bool {
	if len(m.Modalities.Output) == 0 {
		return true
	}
	return slices.ContainsFunc(m.Modalities.Output, func(v string) bool {
		return strings.EqualFold(v, "text")
	})
}
