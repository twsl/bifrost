package modelsdevpricing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	configstoreTables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/modelcatalog/datasheet"
)

type fakeCatalog struct {
	providers []schemas.ModelProvider
	models    map[schemas.ModelProvider][]string
	upstream  map[string]*datasheet.Entry
	saved     []configstoreTables.TableDatasheetOverride
	deleted   []string
}

func (f *fakeCatalog) ConfiguredProviders() []schemas.ModelProvider { return f.providers }

func (f *fakeCatalog) GetModelsForProvider(p schemas.ModelProvider) []string {
	return f.models[p]
}

func upstreamKey(p schemas.ModelProvider, model, mode string) string {
	return string(p) + "|" + model + "|" + mode
}

func (f *fakeCatalog) GetUpstreamPricingEntry(model string, p schemas.ModelProvider, mode string) *datasheet.Entry {
	return f.upstream[upstreamKey(p, model, mode)]
}

func floatPtr(v float64) *float64 { return &v }

func intPtr(v int) *int { return &v }

func (f *fakeCatalog) SaveDatasheetOverride(_ context.Context, row *configstoreTables.TableDatasheetOverride) error {
	f.saved = append(f.saved, *row)
	return nil
}

func (f *fakeCatalog) DeleteDatasheetOverride(_ context.Context, id string) error {
	f.deleted = append(f.deleted, id)
	return nil
}

type fakeOverrideStore struct {
	rows []configstoreTables.TableDatasheetOverride
}

func (f fakeOverrideStore) GetDatasheetOverrides(context.Context) ([]configstoreTables.TableDatasheetOverride, error) {
	return f.rows, nil
}

func testPlugin(c Catalog) *Plugin {
	return &Plugin{
		cfg:     Config{}.resolved(),
		logger:  bifrost.NewNoOpLogger(),
		catalog: c,
		store:   fakeOverrideStore{},
	}
}

func TestFetchCatalogFromFile(t *testing.T) {
	path, err := filepath.Abs(filepath.Join("testdata", "models-dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fetchCatalog(context.Background(), "file://"+filepath.ToSlash(path))
	if err != nil {
		t.Fatalf("fetchCatalog: %v", err)
	}
	if _, ok := payload["openai"].Models["gpt-4o"]; !ok {
		t.Fatal("fixture did not decode gpt-4o")
	}
	if len(payload["openai"].Models) != 2 {
		t.Fatalf("expected 2 openai models, got %d", len(payload["openai"].Models))
	}
}

// TestFetchCatalogFromFileExceedsLimit pins that a file:// catalog is bounded
// by maxCatalogBytes exactly like the HTTP download, and that a file at the
// bound still loads.
func TestFetchCatalogFromFileExceedsLimit(t *testing.T) {
	original := maxCatalogBytes
	maxCatalogBytes = 16
	t.Cleanup(func() { maxCatalogBytes = original })

	write := func(name, content string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return "file://" + filepath.ToSlash(path)
	}

	atLimit := "{\"openai\":{}}   " // exactly 16 bytes, at the lowered bound
	if _, err := fetchCatalog(context.Background(), write("at-limit.json", atLimit)); err != nil {
		t.Fatalf("catalog at the size bound must load: %v", err)
	}

	overLimit := `{"openai":{"models":{}}}` // 24 bytes, over the lowered bound
	if _, err := fetchCatalog(context.Background(), write("over-limit.json", overLimit)); err == nil {
		t.Fatal("oversize file:// catalog must be rejected")
	} else if !strings.Contains(err.Error(), "catalog exceeds 16 bytes") {
		t.Fatalf("oversize error = %v, want the size-bound error", err)
	}
}

func TestPricingPatchConvertsPerMillionRates(t *testing.T) {
	path, err := filepath.Abs(filepath.Join("testdata", "models-dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fetchCatalog(context.Background(), "file://"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	m := payload["openai"].Models["gpt-4o"]
	patch := pricingPatch(m)

	for key, want := range map[string]float64{
		"input_cost_per_token":                          2.5e-6,
		"output_cost_per_token":                         10e-6,
		"cache_read_input_token_cost":                   1.25e-6,
		"cache_creation_input_token_cost":               5e-6,
		"input_cost_per_token_above_200k_tokens":        5e-6,
		"output_cost_per_token_above_200k_tokens":       20e-6,
		"cache_read_input_token_cost_above_200k_tokens": 2.5e-6,
	} {
		got, ok := patch[key].(float64)
		if !ok || got != want {
			t.Errorf("%s = %v, want %v", key, patch[key], want)
		}
	}
	if patch["context_length"] != 128000 || patch["max_output_tokens"] != 16384 {
		t.Errorf("limits not converted: %v", patch)
	}
	if _, ok := patch["is_deprecated"]; ok {
		t.Error("non-deprecated model must not set is_deprecated")
	}

	raw, err := marshalPatch(patch)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != len(patch) {
		t.Fatalf("marshal lost fields: %s", raw)
	}
	// Sorted output is required for stable change detection.
	if !strings.HasPrefix(string(raw), `{"cache_creation_input_token_cost"`) {
		t.Errorf("patch is not sorted: %s", raw)
	}
}

// The upstream Bifrost datasheet row "gpt-4o" (provider openai, mode chat)
// carries input_cost_per_token=0.0000025, output_cost_per_token=0.00001 and
// cache_read_input_token_cost=0.00000125 — the per-million rates 2.5, 10 and
// 1.25 divided once. A patch must never carry the per-million magnitude.
func TestPricingPatchMatchesBifrostPerTokenScale(t *testing.T) {
	path, err := filepath.Abs(filepath.Join("testdata", "models-dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fetchCatalog(context.Background(), "file://"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	patch := pricingPatch(payload["openai"].Models["gpt-4o"])

	for key, want := range map[string]float64{
		"input_cost_per_token":        0.0000025,
		"output_cost_per_token":       0.00001,
		"cache_read_input_token_cost": 0.00000125,
	} {
		got, ok := patch[key].(float64)
		if !ok || math.Abs(got-want) > 1e-15 {
			t.Errorf("%s = %v, want Bifrost per-token value %v", key, patch[key], want)
		}
	}
	for key, value := range patch {
		if strings.Contains(key, "cost") && !strings.HasSuffix(key, "is_deprecated") {
			if rate, ok := value.(float64); ok && rate >= 1 {
				t.Errorf("%s = %v still looks like a per-million rate", key, rate)
			}
		}
	}
}

// TestPricingPatchSkipsNegativeRates pins that a negative per-million rate is
// dropped field by field, leaving the model's other rates intact.
func TestPricingPatchSkipsNegativeRates(t *testing.T) {
	negative, positive := -1.0, 5.0
	negativeCache, aboveNegative, abovePositive := -0.5, -2.0, 20.0
	m := modelsDevModel{Cost: modelsDevCost{
		Input:     &negative,
		Output:    &positive,
		CacheRead: &negativeCache,
		ContextOver200k: &modelsDevRates{
			Input:  &aboveNegative,
			Output: &abovePositive,
		},
	}}
	patch := pricingPatch(m)

	for _, key := range []string{
		"input_cost_per_token",
		"cache_read_input_token_cost",
		"input_cost_per_token_above_200k_tokens",
	} {
		if _, ok := patch[key]; ok {
			t.Errorf("negative rate leaked into patch as %s=%v", key, patch[key])
		}
	}
	if got := patch["output_cost_per_token"]; got != 5e-6 {
		t.Errorf("output_cost_per_token = %v, want 5e-6", got)
	}
	if got := patch["output_cost_per_token_above_200k_tokens"]; got != 20e-6 {
		t.Errorf("output_cost_per_token_above_200k_tokens = %v, want 20e-6", got)
	}
}

// TestPricingPatchIgnoresTiers pins the current tier behaviour: the fetcher
// parses tier thresholds and rates, but pricingPatch converts only the
// context_over_200k scalar, so a model carrying tiers alone gets no above_*
// fields. See modelsDevCost for why tiers are not mapped.
func TestPricingPatchIgnoresTiers(t *testing.T) {
	var m modelsDevModel
	err := json.Unmarshal([]byte(`{
		"id": "tiered",
		"cost": {
			"input": 2.5,
			"output": 10,
			"tiers": [
				{"input": 5, "output": 20, "cache_read": 2.5, "tier": {"type": "context", "size": 272000}},
				{"input": 4, "output": 16, "cache_read": 2, "tier": {"type": "context", "size": 200000}}
			]
		}
	}`), &m)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Cost.Tiers) != 2 || m.Cost.Tiers[0].Tier.Size != 272000 || m.Cost.Tiers[1].Tier.Size != 200000 {
		t.Fatalf("tiers did not parse as expected: %+v", m.Cost.Tiers)
	}
	if m.Cost.Tiers[0].Rates.Input == nil || *m.Cost.Tiers[0].Rates.Input != 5 {
		t.Fatalf("tier rates did not parse as expected: %+v", m.Cost.Tiers[0].Rates)
	}

	patch := pricingPatch(m)
	for key := range patch {
		if strings.Contains(key, "above_") {
			t.Errorf("tier rate leaked into patch as %s=%v", key, patch[key])
		}
	}
	if got := patch["input_cost_per_token"]; got != 2.5e-6 {
		t.Errorf("input_cost_per_token = %v, want 2.5e-6", got)
	}
}

func TestFindModelAndProviderMapping(t *testing.T) {
	if id, ok := modelsDevProviderID(schemas.Bedrock); !ok || id != "amazon-bedrock" {
		t.Errorf("bedrock maps to %q (%v)", id, ok)
	}
	if id, ok := modelsDevProviderID(schemas.Gemini); !ok || id != "google" {
		t.Errorf("gemini maps to %q (%v)", id, ok)
	}
	if _, ok := modelsDevProviderID(schemas.Ollama); ok {
		t.Error("unmapped provider must be skipped")
	}
	if id, ok := modelsDevProviderID(schemas.OpencodeZen); !ok || id != "opencode" {
		t.Errorf("opencode-zen maps to %q (%v)", id, ok)
	}
	if id, ok := modelsDevProviderID(schemas.OpencodeGo); !ok || id != "opencode-go" {
		t.Errorf("opencode-go maps to %q (%v)", id, ok)
	}

	provider := modelsDevProvider{Models: map[string]modelsDevModel{
		"claude-3-5-sonnet": {ID: "claude-3-5-sonnet", CanonicalModelID: "anthropic/claude-3-5-sonnet"},
	}}
	if key, _, ok := findModel("anthropic", provider, "anthropic/claude-3-5-sonnet"); !ok || key != "claude-3-5-sonnet" {
		t.Errorf("prefixed model lookup failed: %q %v", key, ok)
	}
	if _, _, ok := findModel("anthropic", provider, "no-such-model"); ok {
		t.Error("unknown model must not match")
	}
}

func TestDesiredOverridesOnlyForEnabledTextModels(t *testing.T) {
	path, err := filepath.Abs(filepath.Join("testdata", "models-dev.json"))
	if err != nil {
		t.Fatal(err)
	}
	payload, err := fetchCatalog(context.Background(), "file://"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	catalog := &fakeCatalog{
		providers: []schemas.ModelProvider{schemas.OpenAI, schemas.Anthropic, schemas.Ollama, schemas.OpencodeZen, schemas.OpencodeGo},
		models: map[schemas.ModelProvider][]string{
			schemas.OpenAI:      {"gpt-4o", "dall-e-3"},
			schemas.Anthropic:   {"claude-3-5-sonnet"},
			schemas.Ollama:      {"llama3"},
			schemas.OpencodeZen: {"claude-3-5-haiku"},
			schemas.OpencodeGo:  {"glm-5.3"},
		},
		// Empty upstream rows: the models are in the datasheet, but none of
		// the models.dev values match a datasheet field yet.
		upstream: map[string]*datasheet.Entry{
			upstreamKey(schemas.OpenAI, "gpt-4o", "chat"):                {},
			upstreamKey(schemas.Anthropic, "claude-3-5-sonnet", "chat"):  {},
			upstreamKey(schemas.OpencodeZen, "claude-3-5-haiku", "chat"): {},
			upstreamKey(schemas.OpencodeGo, "glm-5.3", "chat"):           {},
		},
	}
	p := testPlugin(catalog)
	desired, err := p.desiredOverrides(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(desired) != 4 {
		t.Fatalf("expected 4 desired overrides, got %d: %v", len(desired), desired)
	}
	for _, target := range []string{
		"openai|gpt-4o|chat",
		"anthropic|claude-3-5-sonnet|chat",
		"opencode-zen|claude-3-5-haiku|chat",
		"opencode-go|glm-5.3|chat",
	} {
		if _, ok := desired[target]; !ok {
			t.Errorf("missing override for %s; got %v", target, desired)
		}
	}
	for target, row := range desired {
		if row.Mode != "chat" {
			t.Errorf("unexpected mode %q for %s", row.Mode, target)
		}
		if row.IsCustom {
			t.Errorf("override for %s is custom; only datasheet models may be overridden", target)
		}
		if row.Provider == string(schemas.Ollama) || row.Model == "dall-e-3" {
			t.Errorf("disabled/unmapped/image model leaked into desired set: %s", target)
		}
	}
}

// TestDesiredOverridesIgnoresModelsNotInDatasheet pins that a model with no
// upstream datasheet row for the configured mode is ignored: the sync never
// creates a custom override for it, and a model listed only under another
// mode gets no override for a mode the datasheet does not carry.
func TestDesiredOverridesIgnoresModelsNotInDatasheet(t *testing.T) {
	devModel := modelsDevModel{
		Limit:      modelsDevLimit{Context: 100000, Output: 8000},
		Cost:       modelsDevCost{Input: floatPtr(1), Output: floatPtr(2)},
		Modalities: modelsDevModalities{Output: []string{"text"}},
	}
	payload := modelsDevPayload{
		"openai": {ID: "openai", Models: map[string]modelsDevModel{
			"in-datasheet":     devModel,
			"not-in-datasheet": devModel,
			"responses-only":   devModel,
		}},
	}
	catalog := &fakeCatalog{
		providers: []schemas.ModelProvider{schemas.OpenAI},
		models: map[schemas.ModelProvider][]string{
			schemas.OpenAI: {"in-datasheet", "not-in-datasheet", "responses-only"},
		},
		upstream: map[string]*datasheet.Entry{
			upstreamKey(schemas.OpenAI, "in-datasheet", "chat"):        {},
			upstreamKey(schemas.OpenAI, "responses-only", "responses"): {},
		},
	}
	p := testPlugin(catalog)
	desired, err := p.desiredOverrides(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(desired) != 1 {
		t.Fatalf("expected only the in-datasheet model to produce an override, got %d: %v", len(desired), desired)
	}
	row, ok := desired["openai|in-datasheet|chat"]
	if !ok {
		t.Fatalf("missing override for the in-datasheet model: %v", desired)
	}
	if row.IsCustom {
		t.Error("in-datasheet override must not be custom")
	}
}

// TestDesiredOverridesOnlyIncludesFieldsThatDifferFromDatasheet pins the
// per-field diff: a models.dev value equal to the upstream datasheet value
// (input $0.10/1M here, where 0.1/1e6 and the datasheet's 1e-7 differ by one
// float ulp) is dropped from the patch, as are equal limits and an already
// deprecated row. Fields the datasheet lacks or disagrees on stay.
func TestDesiredOverridesOnlyIncludesFieldsThatDifferFromDatasheet(t *testing.T) {
	payload := modelsDevPayload{
		"openai": {ID: "openai", Models: map[string]modelsDevModel{
			"haiku-like": {
				Status:     "deprecated",
				Limit:      modelsDevLimit{Context: 1000000, Output: 128000},
				Cost:       modelsDevCost{Input: floatPtr(0.1), Output: floatPtr(0.5), CacheRead: floatPtr(0.01)},
				Modalities: modelsDevModalities{Output: []string{"text"}},
			},
		}},
	}
	upstream := &datasheet.Entry{
		ContextLength:   intPtr(1000000),
		MaxOutputTokens: intPtr(64000),
		IsDeprecated:    true,
	}
	upstream.InputCostPerToken = floatPtr(1e-7)
	upstream.OutputCostPerToken = floatPtr(1e-6)
	// CacheReadInputTokenCost stays nil: the datasheet has no cache-read rate.
	catalog := &fakeCatalog{
		providers: []schemas.ModelProvider{schemas.OpenAI},
		models:    map[schemas.ModelProvider][]string{schemas.OpenAI: {"haiku-like"}},
		upstream:  map[string]*datasheet.Entry{upstreamKey(schemas.OpenAI, "haiku-like", "chat"): upstream},
	}
	p := testPlugin(catalog)
	desired, err := p.desiredOverrides(payload)
	if err != nil {
		t.Fatal(err)
	}
	row, ok := desired["openai|haiku-like|chat"]
	if !ok {
		t.Fatalf("expected an override for haiku-like, got %v", desired)
	}
	var patch map[string]any
	if err := json.Unmarshal(row.PricingPatch, &patch); err != nil {
		t.Fatal(err)
	}
	for _, dropped := range []string{"input_cost_per_token", "context_length", "is_deprecated"} {
		if _, present := patch[dropped]; present {
			t.Errorf("patch carries %s=%v, which already matches the datasheet", dropped, patch[dropped])
		}
	}
	for key, want := range map[string]float64{
		"output_cost_per_token":       5e-7,
		"cache_read_input_token_cost": 1e-8,
	} {
		if got, ok := patch[key].(float64); !ok || got != want {
			t.Errorf("%s = %v, want %v", key, patch[key], want)
		}
	}
	if got := patch["max_output_tokens"]; got != float64(128000) {
		t.Errorf("max_output_tokens = %v, want 128000", got)
	}
	if len(patch) != 3 {
		t.Errorf("patch = %v, want exactly output, cache-read and max_output_tokens", patch)
	}
}

// TestDesiredOverridesSkipsModelMatchingDatasheet pins that a model whose
// models.dev values all match the datasheet produces no override at all.
func TestDesiredOverridesSkipsModelMatchingDatasheet(t *testing.T) {
	payload := modelsDevPayload{
		"openai": {ID: "openai", Models: map[string]modelsDevModel{
			"matching": {
				Limit:      modelsDevLimit{Context: 1000000, Output: 128000},
				Cost:       modelsDevCost{Input: floatPtr(0.1), Output: floatPtr(0.5)},
				Modalities: modelsDevModalities{Output: []string{"text"}},
			},
		}},
	}
	upstream := &datasheet.Entry{
		ContextLength:   intPtr(1000000),
		MaxOutputTokens: intPtr(128000),
	}
	upstream.InputCostPerToken = floatPtr(1e-7)
	upstream.OutputCostPerToken = floatPtr(5e-7)
	catalog := &fakeCatalog{
		providers: []schemas.ModelProvider{schemas.OpenAI},
		models:    map[schemas.ModelProvider][]string{schemas.OpenAI: {"matching"}},
		upstream:  map[string]*datasheet.Entry{upstreamKey(schemas.OpenAI, "matching", "chat"): upstream},
	}
	p := testPlugin(catalog)
	desired, err := p.desiredOverrides(payload)
	if err != nil {
		t.Fatal(err)
	}
	if len(desired) != 0 {
		t.Fatalf("matching model produced overrides: %v", desired)
	}
}

func TestApplyOverridesOverwritesAndPrunes(t *testing.T) {
	patch, err := marshalPatch(map[string]any{"input_cost_per_token": 2.5e-6})
	if err != nil {
		t.Fatal(err)
	}
	otherPatch, err := marshalPatch(map[string]any{"input_cost_per_token": 1e-6})
	if err != nil {
		t.Fatal(err)
	}

	desired := map[string]configstoreTables.TableDatasheetOverride{
		"openai|gpt-4o|chat": {
			ID: overrideID("openai", "gpt-4o", "chat"), Provider: "openai", Model: "gpt-4o", Mode: "chat", PricingPatch: patch,
		},
	}
	stored := []configstoreTables.TableDatasheetOverride{
		// Same target, user-owned: must be replaced so ownership is trackable.
		{ID: "user-uuid", Provider: "openai", Model: "gpt-4o", Mode: "chat", PricingPatch: otherPatch},
		// Owned by the plugin but no longer desired: must be pruned.
		{ID: overrideID("openai", "gpt-3.5", "chat"), Provider: "openai", Model: "gpt-3.5", Mode: "chat", PricingPatch: patch},
		// Unrelated user override: must be left alone.
		{ID: "other-uuid", Provider: "openai", Model: "gpt-4o-mini", Mode: "chat", PricingPatch: patch},
	}

	catalog := &fakeCatalog{}
	p := testPlugin(catalog)
	created, updated, deleted, failures := p.applyOverrides(context.Background(), desired, stored)
	if failures != 0 || created != 0 || updated != 1 || deleted != 1 {
		t.Fatalf("created=%d updated=%d deleted=%d failures=%d", created, updated, deleted, failures)
	}
	if len(catalog.deleted) != 2 || catalog.deleted[0] != "user-uuid" || catalog.deleted[1] != overrideID("openai", "gpt-3.5", "chat") {
		t.Errorf("unexpected deletes: %v", catalog.deleted)
	}
	if len(catalog.saved) != 1 || catalog.saved[0].ID != overrideID("openai", "gpt-4o", "chat") {
		t.Errorf("unexpected saves: %v", catalog.saved)
	}
}

func TestApplyOverridesSkipsUnchangedOwnedRow(t *testing.T) {
	patch, err := marshalPatch(map[string]any{"input_cost_per_token": 2.5e-6})
	if err != nil {
		t.Fatal(err)
	}
	row := configstoreTables.TableDatasheetOverride{
		ID: overrideID("openai", "gpt-4o", "chat"), Provider: "openai", Model: "gpt-4o", Mode: "chat", PricingPatch: patch,
	}
	catalog := &fakeCatalog{}
	p := testPlugin(catalog)
	created, updated, deleted, failures := p.applyOverrides(context.Background(),
		map[string]configstoreTables.TableDatasheetOverride{"openai|gpt-4o|chat": row},
		[]configstoreTables.TableDatasheetOverride{row})
	if created+updated+deleted+failures != 0 {
		t.Fatalf("unchanged row was rewritten: %d %d %d %d", created, updated, deleted, failures)
	}
}

// TestApplyOverridesEmptyDesiredPreservesStoredOverrides pins the empty-desired
// guard: with no desired rows (catalog not ready, empty upstream payload, no
// configured provider with models) applyOverrides must not prune the plugin's
// stored overrides or save anything. Provider removal is unaffected — it is
// handled earlier by pruneRemovedProviders (see
// TestSyncOncePrunesRemovedProvidersWhenFetchFails).
func TestApplyOverridesEmptyDesiredPreservesStoredOverrides(t *testing.T) {
	patch, err := marshalPatch(map[string]any{"input_cost_per_token": 2.5e-6})
	if err != nil {
		t.Fatal(err)
	}
	stored := []configstoreTables.TableDatasheetOverride{
		{ID: overrideID("openai", "gpt-4o", "chat"), Provider: "openai", Model: "gpt-4o", Mode: "chat", PricingPatch: patch},
		{ID: overrideID("anthropic", "claude", "chat"), Provider: "anthropic", Model: "claude", Mode: "chat", PricingPatch: patch},
		{ID: "user-uuid", Provider: "openai", Model: "gpt-4o-mini", Mode: "chat", PricingPatch: patch},
	}

	catalog := &fakeCatalog{}
	logger := &recordingLogger{Logger: bifrost.NewNoOpLogger()}
	p := testPlugin(catalog)
	p.logger = logger
	created, updated, deleted, failures := p.applyOverrides(context.Background(),
		map[string]configstoreTables.TableDatasheetOverride{}, stored)

	if created+updated+deleted+failures != 0 {
		t.Fatalf("empty desired set changed something: created=%d updated=%d deleted=%d failures=%d", created, updated, deleted, failures)
	}
	if len(catalog.deleted) != 0 || len(catalog.saved) != 0 {
		t.Fatalf("stored overrides were not preserved: deleted=%v saved=%v", catalog.deleted, catalog.saved)
	}
	if !hasLog(logger.warns, "desired override set is empty") {
		t.Errorf("missing empty-desired warning; got %v", logger.warns)
	}
}

// recordingLogger captures the plugin's log lines. Only Info, Debug and Warn
// are used by the sync; the embedded logger supplies the rest of schemas.Logger.
type recordingLogger struct {
	schemas.Logger
	infos  []string
	debugs []string
	warns  []string
}

func (l *recordingLogger) Warn(format string, args ...any) {
	l.warns = append(l.warns, fmt.Sprintf(format, args...))
}

func (l *recordingLogger) Info(format string, args ...any) {
	l.infos = append(l.infos, fmt.Sprintf(format, args...))
}

func (l *recordingLogger) Debug(format string, args ...any) {
	l.debugs = append(l.debugs, fmt.Sprintf(format, args...))
}

func hasLog(logs []string, substr string) bool {
	for _, line := range logs {
		if strings.Contains(line, substr) {
			return true
		}
	}
	return false
}

// TestApplyOverridesLogsEachChange pins that every individual override action has
// its own log line, carrying the override ID and the (provider, model, mode) target.
func TestApplyOverridesLogsEachChange(t *testing.T) {
	patch, err := marshalPatch(map[string]any{"input_cost_per_token": 2.5e-6})
	if err != nil {
		t.Fatal(err)
	}
	otherPatch, err := marshalPatch(map[string]any{"input_cost_per_token": 1e-6})
	if err != nil {
		t.Fatal(err)
	}
	newRow := configstoreTables.TableDatasheetOverride{
		ID: overrideID("openai", "gpt-4o", "chat"), Provider: "openai", Model: "gpt-4o", Mode: "chat", PricingPatch: patch,
	}
	replacedRow := configstoreTables.TableDatasheetOverride{
		ID: overrideID("openai", "gpt-4o-mini", "chat"), Provider: "openai", Model: "gpt-4o-mini", Mode: "chat", PricingPatch: patch,
	}
	unchangedRow := configstoreTables.TableDatasheetOverride{
		ID: overrideID("openai", "o1", "chat"), Provider: "openai", Model: "o1", Mode: "chat", PricingPatch: patch,
	}
	orphanRow := configstoreTables.TableDatasheetOverride{
		ID: overrideID("openai", "retired", "chat"), Provider: "openai", Model: "retired", Mode: "chat", PricingPatch: patch,
	}
	desired := map[string]configstoreTables.TableDatasheetOverride{
		targetKey(newRow):       newRow,
		targetKey(replacedRow):  replacedRow,
		targetKey(unchangedRow): unchangedRow,
	}
	stored := []configstoreTables.TableDatasheetOverride{
		{ID: "user-uuid", Provider: "openai", Model: "gpt-4o-mini", Mode: "chat", PricingPatch: otherPatch},
		unchangedRow,
		orphanRow,
	}
	logger := &recordingLogger{Logger: bifrost.NewNoOpLogger()}
	p := testPlugin(&fakeCatalog{})
	p.logger = logger
	p.applyOverrides(context.Background(), desired, stored)

	for _, want := range []string{
		"created override " + newRow.ID + " for openai/gpt-4o (chat)",
		"deleted override user-uuid for openai/gpt-4o-mini (chat)",
		"created override " + replacedRow.ID + " for openai/gpt-4o-mini (chat)",
		"deleted override " + orphanRow.ID + " for openai/retired (chat)",
	} {
		if !hasLog(logger.infos, want) {
			t.Errorf("missing log line %q; got %v", want, logger.infos)
		}
	}
	if !hasLog(logger.debugs, "unchanged override "+unchangedRow.ID+" for openai/o1 (chat)") {
		t.Errorf("missing unchanged log line; got %v", logger.debugs)
	}
}

// TestPruneRemovedProvidersDeletesOnlyPluginOwnedRows pins that the pre-fetch
// cleanup removes just the overrides this plugin owns for providers no longer
// configured, leaving user edits and still-configured providers alone.
func TestPruneRemovedProvidersDeletesOnlyPluginOwnedRows(t *testing.T) {
	patch, err := marshalPatch(map[string]any{"input_cost_per_token": 2.5e-6})
	if err != nil {
		t.Fatal(err)
	}
	row := func(provider, model string, own bool) configstoreTables.TableDatasheetOverride {
		id := "user-uuid-" + model
		if own {
			id = overrideID(provider, model, "chat")
		}
		return configstoreTables.TableDatasheetOverride{
			ID: id, Provider: provider, Model: model, Mode: "chat", PricingPatch: patch,
		}
	}
	keptOpenAI := row("openai", "gpt-4o", true)
	keptCaseVariant := row("OPENAI", "gpt-4o-mini", true)
	keptUser := row("anthropic", "user-edit", false)
	removedAnthropic := row("anthropic", "claude", true)
	removedGemini := row("gemini", "flash", true)
	stored := []configstoreTables.TableDatasheetOverride{keptOpenAI, keptCaseVariant, keptUser, removedAnthropic, removedGemini}

	catalog := &fakeCatalog{providers: []schemas.ModelProvider{schemas.OpenAI}}
	logger := &recordingLogger{Logger: bifrost.NewNoOpLogger()}
	p := testPlugin(catalog)
	p.logger = logger
	kept := p.pruneRemovedProviders(context.Background(), stored)

	if len(catalog.deleted) != 2 || catalog.deleted[0] != removedAnthropic.ID || catalog.deleted[1] != removedGemini.ID {
		t.Fatalf("unexpected deletes: %v", catalog.deleted)
	}
	if len(kept) != 3 || kept[0].ID != keptOpenAI.ID || kept[1].ID != keptCaseVariant.ID || kept[2].ID != keptUser.ID {
		t.Fatalf("unexpected kept rows: %v", kept)
	}
	for _, want := range []string{
		"deleted override " + removedAnthropic.ID + " for anthropic/claude (chat)",
		"deleted override " + removedGemini.ID + " for gemini/flash (chat)",
	} {
		if !hasLog(logger.infos, want) {
			t.Errorf("missing log line %q; got %v", want, logger.infos)
		}
	}
}

// TestSyncOncePrunesRemovedProvidersWhenFetchFails pins that a removed provider's
// overrides are deleted even when the catalog cannot be fetched.
func TestSyncOncePrunesRemovedProvidersWhenFetchFails(t *testing.T) {
	patch, err := marshalPatch(map[string]any{"input_cost_per_token": 2.5e-6})
	if err != nil {
		t.Fatal(err)
	}
	removed := configstoreTables.TableDatasheetOverride{
		ID: overrideID("anthropic", "claude", "chat"), Provider: "anthropic", Model: "claude", Mode: "chat", PricingPatch: patch,
	}
	catalog := &fakeCatalog{providers: []schemas.ModelProvider{schemas.OpenAI}}
	p := testPlugin(catalog)
	p.store = fakeOverrideStore{rows: []configstoreTables.TableDatasheetOverride{removed}}
	p.fetch = func(context.Context, string) (modelsDevPayload, error) {
		return nil, errors.New("catalog unavailable")
	}
	p.syncOnce(context.Background())

	if len(catalog.deleted) != 1 || catalog.deleted[0] != removed.ID {
		t.Fatalf("removed provider's override was not pruned: %v", catalog.deleted)
	}
}

// TestTriggerRunsSyncWithoutWaitingForInterval pins the on-demand path: after
// the boot sync, a Trigger must run another sync at once even though the
// periodic interval is a day away.
func TestTriggerRunsSyncWithoutWaitingForInterval(t *testing.T) {
	fetched := make(chan struct{}, 2)
	p := testPlugin(&fakeCatalog{})
	p.trigger = make(chan struct{}, 1)
	p.fetch = func(context.Context, string) (modelsDevPayload, error) {
		fetched <- struct{}{}
		return modelsDevPayload{}, nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(ctx)
	}()

	waitFetch := func() {
		t.Helper()
		select {
		case <-fetched:
		case <-time.After(2 * time.Second):
			t.Fatal("sync did not run")
		}
	}
	waitFetch() // boot sync
	p.Trigger()
	waitFetch() // triggered sync

	cancel()
	<-done
}

// TestTriggerCoalescesAndIsSafeBeforeInit pins that Trigger never blocks: a
// burst collapses into one pending sync, and a plugin whose run loop was never
// started (nil channel) ignores it.
func TestTriggerCoalescesAndIsSafeBeforeInit(t *testing.T) {
	var unstarted Plugin
	unstarted.Trigger()

	p := testPlugin(nil)
	p.trigger = make(chan struct{}, 1)
	p.Trigger()
	p.Trigger()
	if got := len(p.trigger); got != 1 {
		t.Fatalf("pending triggers = %d, want 1", got)
	}
}

func BenchmarkNoOpHooks(b *testing.B) {
	p := &Plugin{}
	req := &schemas.BifrostRequest{}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = p.PreRequestHook(nil, req)
		_, _, _ = p.PreLLMHook(nil, req)
		_, _, _ = p.PostLLMHook(nil, nil, nil)
	}
}
