// This file serves the virtual providers. They live in one small config
// document: the handler owns every database read and write, then makes one call
// to the plugin so its live snapshot follows the commit.
package handlers

import (
	"context"
	"errors"
	"fmt"
	"slices"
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

// VirtualProvidersHandler serves /api/virtual-providers.
type VirtualProvidersHandler struct {
	configStore configstore.ConfigStore
	manager     VirtualProvidersManager
	// mu serializes this node's whole-document writes; the store's
	// compare-and-swap catches writers on other nodes.
	mu sync.Mutex
}

// NewVirtualProvidersHandler refuses a missing store or manager: every route
// needs both. The store also answers which provider names are already
// configured.
func NewVirtualProvidersHandler(manager VirtualProvidersManager, store configstore.ConfigStore) (*VirtualProvidersHandler, error) {
	if manager == nil {
		return nil, ossHandlers.MissingDependency("virtual providers", "manager")
	}
	if store == nil {
		return nil, ossHandlers.MissingDependency("virtual providers", "configStore")
	}
	return &VirtualProvidersHandler{configStore: store, manager: manager}, nil
}

func (h *VirtualProvidersHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	handle := func(method, path string, fn fasthttp.RequestHandler) {
		r.Handle(method, path, lib.ChainMiddlewares(fn, middlewares...))
	}
	handle(fasthttp.MethodGet, "/api/virtual-providers", h.list)
	handle(fasthttp.MethodPost, "/api/virtual-providers", h.create)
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
