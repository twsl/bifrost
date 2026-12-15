// This file serves the virtual providers. They live in one small config
// document: the handler owns every database read and write, then makes one call
// to the plugin so its live snapshot follows the commit.
package handlers

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	ossHandlers "github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/valyala/fasthttp"
)

// VirtualProvidersManager is the admin handle on the rotation plugin.
type VirtualProvidersManager interface {
	Reload(rotation.Settings) error
	Limits(*schemas.BifrostContext, []rotation.VirtualProvider) map[string][]rotation.EntryLimit
}

// VirtualProvidersCatalog is the part of the model catalog the auto blueprint
// reads: the configured providers and the models each of them serves. The
// model catalog satisfies it. It is optional: without one, the auto blueprint
// cannot build its entries and only providers written with their own entries
// can be created.
type VirtualProvidersCatalog interface {
	ConfiguredProviders() []schemas.ModelProvider
	GetModelsForProvider(provider schemas.ModelProvider) []string
	IsVirtualProvider(provider schemas.ModelProvider) bool
}

// VirtualProvidersHandler serves /api/virtual-providers.
type VirtualProvidersHandler struct {
	configStore configstore.ConfigStore
	manager     VirtualProvidersManager
	catalog     VirtualProvidersCatalog
	// mu serializes this node's whole-document writes; the store's
	// compare-and-swap catches writers on other nodes.
	mu sync.Mutex
}

// NewVirtualProvidersHandler refuses a missing store or manager: every route
// needs both. The store also answers which provider names are already
// configured. The catalog may be nil (a gateway without a model catalog);
// the auto blueprint then refuses to build entries of its own.
func NewVirtualProvidersHandler(manager VirtualProvidersManager, store configstore.ConfigStore, catalog VirtualProvidersCatalog) (*VirtualProvidersHandler, error) {
	if manager == nil {
		return nil, ossHandlers.MissingDependency("virtual providers", "manager")
	}
	if store == nil {
		return nil, ossHandlers.MissingDependency("virtual providers", "configStore")
	}
	return &VirtualProvidersHandler{configStore: store, manager: manager, catalog: catalog}, nil
}

func (h *VirtualProvidersHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	handle := func(method, path string, fn fasthttp.RequestHandler) {
		r.Handle(method, path, lib.ChainMiddlewares(fn, middlewares...))
	}
	handle(fasthttp.MethodGet, "/api/virtual-providers", h.list)
	handle(fasthttp.MethodGet, "/api/virtual-providers/proposal", h.proposal)
	handle(fasthttp.MethodPost, "/api/virtual-providers", h.create)
	handle(fasthttp.MethodPost, "/api/virtual-providers/{name}/refresh-models", h.refreshModels)
	handle(fasthttp.MethodPut, "/api/virtual-providers/{name}", h.update)
	handle(fasthttp.MethodDelete, "/api/virtual-providers/{name}", h.delete)
}

func (h *VirtualProvidersHandler) list(ctx *fasthttp.RequestCtx) {
	settings, err := editionstore.GetRotationGroups(ctx, h.configStore)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to list virtual providers: %v", err))
		return
	}
	providers := settings.Providers
	if providers == nil {
		providers = []rotation.VirtualProvider{}
	}
	// limited is this node's state right now, kept apart from the providers so
	// they can be written back as they were read.
	limited := h.manager.Limits(schemas.NewBifrostContext(context.Background(), schemas.NoDeadline), providers)
	ossHandlers.SendJSON(ctx, map[string]any{"providers": providers, "count": len(providers), "limited": limited})
}

// saved reads the document back after a write with the same retries a reload
// uses. A failure is answered as saved-but-not-applied.
func (h *VirtualProvidersHandler) saved(ctx *fasthttp.RequestCtx, saved string) (*rotation.Settings, bool) {
	settings, err := lib.ReadDBRowWithRetries(ctx, func(readCtx context.Context) (*rotation.Settings, error) {
		return editionstore.GetRotationGroups(readCtx, h.configStore)
	})
	if err != nil {
		logger.Error("failed to read back virtual providers after a write: %v", err)
		ossHandlers.SendReloadFailure(ctx, saved)
		return nil, false
	}
	return settings, true
}

func (h *VirtualProvidersHandler) reload(ctx *fasthttp.RequestCtx, settings *rotation.Settings, saved string) bool {
	if err := h.manager.Reload(*settings); err != nil {
		logger.Error("failed to reload virtual providers: %v", err)
		ossHandlers.SendReloadFailure(ctx, saved)
		return false
	}
	return true
}

// sendCASConflict answers a failed compare-and-swap write. A concurrent
// writer (another node) changed the document after this handler read it:
// nothing was written, and the caller retries against the new document.
func sendCASConflict(ctx *fasthttp.RequestCtx, err error, action string) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, editionstore.ErrRotationGroupsConflict) {
		ossHandlers.SendError(ctx, fasthttp.StatusConflict, "virtual providers changed concurrently; retry the request")
		return true
	}
	ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("%s: %v", action, err))
	return true
}

// sendInvalidProvider answers a rejected virtual provider. Taking a real
// provider's name is a conflict, not a malformed request.
func sendInvalidProvider(ctx *fasthttp.RequestCtx, err error) {
	status := fasthttp.StatusBadRequest
	if errors.Is(err, rotation.ErrNameIsRealProvider) {
		status = fasthttp.StatusConflict
	}
	ossHandlers.SendError(ctx, status, err.Error())
}

// validateProvider checks one provider in the shape the stored document uses
// and returns it with its defaults filled in.
func validateProvider(provider rotation.VirtualProvider) (rotation.VirtualProvider, error) {
	candidate := rotation.Settings{Providers: []rotation.VirtualProvider{provider}}
	if err := rotation.ValidateSettings(candidate); err != nil {
		return rotation.VirtualProvider{}, err
	}
	return candidate.Providers[0], nil
}

// catalogModels lists every model the configured real providers serve, for
// the auto blueprint. Virtual providers are left out: their models are
// stripped names other providers already serve, and proposing them would make
// a provider rotate into itself.
func (h *VirtualProvidersHandler) catalogModels() []rotation.CatalogModel {
	var models []rotation.CatalogModel
	for _, provider := range h.catalog.ConfiguredProviders() {
		if h.catalog.IsVirtualProvider(provider) {
			continue
		}
		for _, model := range h.catalog.GetModelsForProvider(provider) {
			models = append(models, rotation.CatalogModel{Provider: string(provider), Model: model})
		}
	}
	return models
}

// buildAutoProvider proposes the provider the auto blueprint builds under
// name from the current catalog. The proposal may hold no entries when no
// model name is shared; callers that persist it decide whether that is an
// error.
func (h *VirtualProvidersHandler) buildAutoProvider(name string) (rotation.VirtualProvider, error) {
	if h.catalog == nil {
		return rotation.VirtualProvider{}, fmt.Errorf("blueprint %q needs the model catalog to build its entries; supply entries explicitly or configure a model catalog", rotation.BlueprintAuto)
	}
	return rotation.AutoProvider(name, h.catalogModels()), nil
}

// expandBlueprint fills a provider written with the auto blueprint and no
// entries from the catalog. Round-robin is only the proposal's default
// strategy: a strategy the write names wins. A provider that already carries
// entries — a proposal the operator edited, or a stored provider being
// updated — is kept as written, so the blueprint proposes once and never
// overwrites edits.
func (h *VirtualProvidersHandler) expandBlueprint(provider rotation.VirtualProvider) (rotation.VirtualProvider, error) {
	normalized := rotation.VirtualProvider{Name: provider.Name, Strategy: provider.Strategy, Blueprint: strings.ToLower(strings.TrimSpace(provider.Blueprint)), Entries: provider.Entries}
	if normalized.Blueprint != rotation.BlueprintAuto || len(normalized.Entries) > 0 {
		return provider, nil
	}
	built, err := h.buildAutoProvider(normalized.Name)
	if err != nil {
		return rotation.VirtualProvider{}, err
	}
	if len(built.Entries) == 0 {
		return rotation.VirtualProvider{}, fmt.Errorf("no model is served by more than one provider under the same stripped name; the %q blueprint has nothing to propose", rotation.BlueprintAuto)
	}
	if strings.TrimSpace(normalized.Strategy) != "" {
		built.Strategy = normalized.Strategy
	}
	return built, nil
}

// proposal answers GET /api/virtual-providers/proposal: the provider the
// named blueprint would create right now, without storing it. The blueprint
// defaults to auto and the name to the blueprint's own, so the create dialog
// can preview a proposal before the operator settles either. Nothing is
// written or reloaded.
func (h *VirtualProvidersHandler) proposal(ctx *fasthttp.RequestCtx) {
	blueprint := strings.ToLower(strings.TrimSpace(string(ctx.QueryArgs().Peek("blueprint"))))
	if blueprint == "" {
		blueprint = rotation.BlueprintAuto
	}
	if blueprint != rotation.BlueprintAuto {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, fmt.Sprintf("unknown blueprint %q; %q is the only blueprint", blueprint, rotation.BlueprintAuto))
		return
	}
	if h.catalog == nil {
		ossHandlers.SendError(ctx, fasthttp.StatusNotImplemented, "the model catalog is not available; the auto blueprint cannot build a proposal")
		return
	}
	proposed, err := h.buildAutoProvider(string(ctx.QueryArgs().Peek("name")))
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to build the %q proposal: %v", rotation.BlueprintAuto, err))
		return
	}
	validated, err := validateProvider(proposed)
	if err != nil {
		sendInvalidProvider(ctx, err)
		return
	}
	ossHandlers.SendJSON(ctx, &validated)
}

// nameTakenBy names what already uses a provider name, or returns an empty
// string when the name is free. Standard providers and configured providers are
// reserved: a virtual provider cannot shadow them.
func (h *VirtualProvidersHandler) nameTakenBy(ctx context.Context, name string, settings *rotation.Settings) (string, error) {
	if _, index := findProvider(settings, name); index >= 0 {
		return "a virtual provider", nil
	}
	if slices.Contains(schemas.StandardProviders, schemas.ModelProvider(name)) {
		return "a standard provider", nil
	}
	configured, err := h.configStore.GetProvidersConfig(ctx)
	if err != nil {
		return "", err
	}
	if _, ok := configured[schemas.ModelProvider(name)]; ok {
		return "a configured provider", nil
	}
	return "", nil
}

func (h *VirtualProvidersHandler) create(ctx *fasthttp.RequestCtx) {
	var body rotation.VirtualProvider
	if !decodeStrictJSON(ctx, &body) {
		return
	}
	body, err := h.expandBlueprint(body)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, err.Error())
		return
	}
	provider, err := validateProvider(body)
	if err != nil {
		sendInvalidProvider(ctx, err)
		return
	}
	h.mu.Lock()
	settings, version, err := editionstore.GetRotationGroupsAndVersion(ctx, h.configStore)
	if err != nil {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read virtual providers: %v", err))
		return
	}
	taken, err := h.nameTakenBy(ctx, provider.Name, settings)
	if err != nil {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to check provider names: %v", err))
		return
	}
	if taken != "" {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusConflict, fmt.Sprintf("name %q is already used by %s", provider.Name, taken))
		return
	}
	settings.Providers = append(settings.Providers, provider)
	err = editionstore.SetRotationGroupsCAS(ctx, h.configStore, settings, version)
	h.mu.Unlock()
	if sendCASConflict(ctx, err, "failed to create virtual provider") {
		return
	}
	rec := lib.RecordAuditChange(ctx, "virtual_provider.created", "virtual_provider", provider.Name, provider.Name, nil, &provider)
	saved, ok := h.saved(ctx, "Virtual provider created")
	if !ok {
		return
	}
	if !h.reload(ctx, saved, "Virtual provider created") {
		return
	}
	_, index := findProvider(saved, provider.Name)
	if index < 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", provider.Name))
		return
	}
	rec.SetAfter(&saved.Providers[index])
	ossHandlers.SendJSON(ctx, &saved.Providers[index])
}

func (h *VirtualProvidersHandler) update(ctx *fasthttp.RequestCtx) {
	name := pathID(ctx, "name")
	var body rotation.VirtualProvider
	if !decodeStrictJSON(ctx, &body) {
		return
	}
	h.mu.Lock()
	settings, version, err := editionstore.GetRotationGroupsAndVersion(ctx, h.configStore)
	if err != nil {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read virtual providers: %v", err))
		return
	}
	stored, index := findProvider(settings, name)
	if index < 0 {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", name))
		return
	}
	// The audit snapshot is a copy: the slot it came from is overwritten below.
	before := *stored
	// The name is the identifier: the body must repeat it, it cannot rename.
	if body.Name != name {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, "virtual provider name in the body must match the URL")
		return
	}
	// An update written with the auto blueprint and no entries rebuilds them
	// from the catalog; one carrying entries keeps them as written.
	body, err = h.expandBlueprint(body)
	if err != nil {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, err.Error())
		return
	}
	provider, err := validateProvider(body)
	if err != nil {
		h.mu.Unlock()
		sendInvalidProvider(ctx, err)
		return
	}
	settings.Providers[index] = provider
	err = editionstore.SetRotationGroupsCAS(ctx, h.configStore, settings, version)
	h.mu.Unlock()
	if sendCASConflict(ctx, err, "failed to update virtual provider") {
		return
	}
	rec := lib.RecordAuditChange(ctx, "virtual_provider.updated", "virtual_provider", name, name, &before, &provider)
	saved, ok := h.saved(ctx, "Virtual provider updated")
	if !ok {
		return
	}
	if !h.reload(ctx, saved, "Virtual provider updated") {
		return
	}
	updated, index := findProvider(saved, name)
	if index < 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", name))
		return
	}
	rec.SetAfter(updated)
	ossHandlers.SendJSON(ctx, updated)
}

// refreshModels answers POST /api/virtual-providers/{name}/refresh-models:
// it rebuilds an auto provider's entries from the catalog as it stands now
// and stores the result, keeping the stored provider's strategy and the edits
// a refresh can keep (see rotation.RefreshAutoProvider). A provider written
// without the auto blueprint has no proposal to rebuild from.
func (h *VirtualProvidersHandler) refreshModels(ctx *fasthttp.RequestCtx) {
	name := pathID(ctx, "name")
	if h.catalog == nil {
		ossHandlers.SendError(ctx, fasthttp.StatusNotImplemented, "the model catalog is not available; the auto blueprint cannot rebuild entries")
		return
	}
	h.mu.Lock()
	settings, version, err := editionstore.GetRotationGroupsAndVersion(ctx, h.configStore)
	if err != nil {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read virtual providers: %v", err))
		return
	}
	stored, index := findProvider(settings, name)
	if index < 0 {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", name))
		return
	}
	if stored.Blueprint != rotation.BlueprintAuto {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, fmt.Sprintf("virtual provider %q has no %q blueprint to refresh from", name, rotation.BlueprintAuto))
		return
	}
	// The audit snapshot is a copy: the slot it came from is overwritten below.
	before := *stored
	refreshed := rotation.RefreshAutoProvider(*stored, h.catalogModels())
	if len(refreshed.Entries) == 0 {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, fmt.Sprintf("no model is served by more than one provider under the same stripped name; the %q blueprint has nothing to propose", rotation.BlueprintAuto))
		return
	}
	provider, err := validateProvider(refreshed)
	if err != nil {
		h.mu.Unlock()
		sendInvalidProvider(ctx, err)
		return
	}
	settings.Providers[index] = provider
	err = editionstore.SetRotationGroupsCAS(ctx, h.configStore, settings, version)
	h.mu.Unlock()
	if sendCASConflict(ctx, err, "failed to refresh virtual provider") {
		return
	}
	rec := lib.RecordAuditChange(ctx, "virtual_provider.refreshed", "virtual_provider", name, name, &before, &provider)
	saved, ok := h.saved(ctx, "Virtual provider refreshed")
	if !ok {
		return
	}
	if !h.reload(ctx, saved, "Virtual provider refreshed") {
		return
	}
	updated, index := findProvider(saved, name)
	if index < 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", name))
		return
	}
	rec.SetAfter(updated)
	ossHandlers.SendJSON(ctx, updated)
}

func (h *VirtualProvidersHandler) delete(ctx *fasthttp.RequestCtx) {
	name := pathID(ctx, "name")
	h.mu.Lock()
	settings, version, err := editionstore.GetRotationGroupsAndVersion(ctx, h.configStore)
	if err != nil {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read virtual providers: %v", err))
		return
	}
	stored, index := findProvider(settings, name)
	if index < 0 {
		h.mu.Unlock()
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", name))
		return
	}
	before := *stored
	settings.Providers = append(settings.Providers[:index], settings.Providers[index+1:]...)
	err = editionstore.SetRotationGroupsCAS(ctx, h.configStore, settings, version)
	h.mu.Unlock()
	if sendCASConflict(ctx, err, "failed to delete virtual provider") {
		return
	}
	lib.RecordAuditChange(ctx, "virtual_provider.deleted", "virtual_provider", name, name, &before, nil)
	saved, ok := h.saved(ctx, "Virtual provider deleted")
	if !ok {
		return
	}
	if !h.reload(ctx, saved, "Virtual provider deleted") {
		return
	}
	ossHandlers.SendJSON(ctx, map[string]string{"status": "success"})
}

func findProvider(settings *rotation.Settings, name string) (*rotation.VirtualProvider, int) {
	for i := range settings.Providers {
		if settings.Providers[i].Name == name {
			return &settings.Providers[i], i
		}
	}
	return nil, -1
}
