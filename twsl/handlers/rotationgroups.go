// This file serves the virtual-provider rotation rules. Rules live in one
// small config document: the handler owns every database read and write, then
// makes one call to the plugin so its live snapshot follows the commit.
package handlers

import (
	"context"
	"fmt"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/framework/configstore"
	ossHandlers "github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/twsl/bifrost/twsl/plugins/rotation"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/valyala/fasthttp"
)

// RotationGroupsManager is the admin handle on the rotation plugin.
type RotationGroupsManager interface {
	Reload(rotation.Settings) error
}

// RotationGroupsHandler serves /api/rotation-groups.
type RotationGroupsHandler struct {
	configStore configstore.ConfigStore
	manager     RotationGroupsManager
}

// NewRotationGroupsHandler refuses a missing store or manager: every route
// needs both.
func NewRotationGroupsHandler(manager RotationGroupsManager, store configstore.ConfigStore) (*RotationGroupsHandler, error) {
	if manager == nil {
		return nil, ossHandlers.MissingDependency("rotation groups", "manager")
	}
	if store == nil {
		return nil, ossHandlers.MissingDependency("rotation groups", "configStore")
	}
	return &RotationGroupsHandler{configStore: store, manager: manager}, nil
}

func (h *RotationGroupsHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	handle := func(method, path string, fn fasthttp.RequestHandler) {
		r.Handle(method, path, lib.ChainMiddlewares(fn, middlewares...))
	}
	handle(fasthttp.MethodGet, "/api/rotation-groups", h.list)
	handle(fasthttp.MethodPost, "/api/rotation-groups", h.create)
	handle(fasthttp.MethodPut, "/api/rotation-groups/{model}", h.update)
	handle(fasthttp.MethodDelete, "/api/rotation-groups/{model}", h.delete)
}

func (h *RotationGroupsHandler) list(ctx *fasthttp.RequestCtx) {
	settings, err := editionstore.GetRotationGroups(ctx, h.configStore)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to list rotation groups: %v", err))
		return
	}
	rules := settings.Rules
	if rules == nil {
		rules = []rotation.Rule{}
	}
	ossHandlers.SendJSON(ctx, map[string]any{"rules": rules, "count": len(rules)})
}

// saved reads the document back after a write with the same retries a reload
// uses. A failure is answered as saved-but-not-applied.
func (h *RotationGroupsHandler) saved(ctx *fasthttp.RequestCtx, saved string) (*rotation.Settings, bool) {
	settings, err := lib.ReadDBRowWithRetries(ctx, func(readCtx context.Context) (*rotation.Settings, error) {
		return editionstore.GetRotationGroups(readCtx, h.configStore)
	})
	if err != nil {
		logger.Error("failed to read back rotation groups after a write: %v", err)
		ossHandlers.SendReloadFailure(ctx, saved)
		return nil, false
	}
	return settings, true
}

func (h *RotationGroupsHandler) reload(ctx *fasthttp.RequestCtx, settings *rotation.Settings, saved string) bool {
	if err := h.manager.Reload(*settings); err != nil {
		logger.Error("failed to reload rotation groups: %v", err)
		ossHandlers.SendReloadFailure(ctx, saved)
		return false
	}
	return true
}

func (h *RotationGroupsHandler) create(ctx *fasthttp.RequestCtx) {
	var rule rotation.Rule
	if !decodeStrictJSON(ctx, &rule) {
		return
	}
	settings, err := editionstore.GetRotationGroups(ctx, h.configStore)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read rotation groups: %v", err))
		return
	}
	if _, index := findRule(settings, rule.Model); index >= 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusConflict, fmt.Sprintf("virtual provider %q already exists", rule.Model))
		return
	}
	if err := rotation.ValidateSettings(rotation.Settings{Rules: []rotation.Rule{rule}}); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, err.Error())
		return
	}
	settings.Rules = append(settings.Rules, rule)
	if err := editionstore.SetRotationGroups(ctx, h.configStore, settings); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to create virtual provider: %v", err))
		return
	}
	rec := lib.RecordAuditChange(ctx, "rotation_group.created", "rotation_group", rule.Model, rule.Model, nil, &rule)
	saved, ok := h.saved(ctx, "Virtual provider created")
	if !ok {
		return
	}
	if !h.reload(ctx, saved, "Virtual provider created") {
		return
	}
	_, index := findRule(saved, rule.Model)
	if index < 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", rule.Model))
		return
	}
	rec.SetAfter(&saved.Rules[index])
	ossHandlers.SendJSON(ctx, &saved.Rules[index])
}

func (h *RotationGroupsHandler) update(ctx *fasthttp.RequestCtx) {
	model := pathID(ctx, "model")
	var rule rotation.Rule
	if !decodeStrictJSON(ctx, &rule) {
		return
	}
	settings, err := editionstore.GetRotationGroups(ctx, h.configStore)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read rotation groups: %v", err))
		return
	}
	before, index := findRule(settings, model)
	if index < 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", model))
		return
	}
	// The model alias is the identifier: a body may repeat it but not rename it.
	if rule.Model != "" && rule.Model != model {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, "model alias in the body must match the URL")
		return
	}
	rule.Model = model
	if err := rotation.ValidateSettings(rotation.Settings{Rules: []rotation.Rule{rule}}); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusBadRequest, err.Error())
		return
	}
	settings.Rules[index] = rule
	if err := editionstore.SetRotationGroups(ctx, h.configStore, settings); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to update virtual provider: %v", err))
		return
	}
	rec := lib.RecordAuditChange(ctx, "rotation_group.updated", "rotation_group", model, model, before, &rule)
	saved, ok := h.saved(ctx, "Virtual provider updated")
	if !ok {
		return
	}
	if !h.reload(ctx, saved, "Virtual provider updated") {
		return
	}
	updated, index := findRule(saved, model)
	if index < 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", model))
		return
	}
	rec.SetAfter(updated)
	ossHandlers.SendJSON(ctx, updated)
}

func (h *RotationGroupsHandler) delete(ctx *fasthttp.RequestCtx) {
	model := pathID(ctx, "model")
	settings, err := editionstore.GetRotationGroups(ctx, h.configStore)
	if err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to read rotation groups: %v", err))
		return
	}
	before, index := findRule(settings, model)
	if index < 0 {
		ossHandlers.SendError(ctx, fasthttp.StatusNotFound, fmt.Sprintf("virtual provider %q not found", model))
		return
	}
	settings.Rules = append(settings.Rules[:index], settings.Rules[index+1:]...)
	if err := editionstore.SetRotationGroups(ctx, h.configStore, settings); err != nil {
		ossHandlers.SendError(ctx, fasthttp.StatusInternalServerError, fmt.Sprintf("failed to delete virtual provider: %v", err))
		return
	}
	lib.RecordAuditChange(ctx, "rotation_group.deleted", "rotation_group", model, model, before, nil)
	saved, ok := h.saved(ctx, "Virtual provider deleted")
	if !ok {
		return
	}
	if !h.reload(ctx, saved, "Virtual provider deleted") {
		return
	}
	ossHandlers.SendJSON(ctx, map[string]string{"status": "deleted"})
}

func findRule(settings *rotation.Settings, model string) (*rotation.Rule, int) {
	for i := range settings.Rules {
		if settings.Rules[i].Model == model {
			return &settings.Rules[i], i
		}
	}
	return nil, -1
}
