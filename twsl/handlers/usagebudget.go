package handlers

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/twsl/bifrost/twsl/plugins/usagebudget"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/valyala/fasthttp"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type UsageBudgetManager interface {
	List(schemas.ModelProvider) []usagebudget.RegisteredBudget
	ListAll(onlyEnabled bool) []usagebudget.RegisteredBudget
	Status(string) (usagebudget.Status, bool)
	Refresh(context.Context, string) (usagebudget.Status, bool)
	Preview(string, schemas.ModelProvider) usagebudget.Status
	SetPreference(string, bool)
	ProviderStatus(schemas.ModelProvider) usagebudget.ProviderStatus
	SetProviderPreference(string, bool)
}

type UsageBudgetHandler struct {
	manager UsageBudgetManager
	db      *gorm.DB
	mu      sync.Mutex
}

func NewUsageBudgetHandler(manager UsageBudgetManager, db *gorm.DB) (*UsageBudgetHandler, error) {
	if manager == nil {
		return nil, handlers.MissingDependency("usage budget", "manager")
	}
	return &UsageBudgetHandler{manager: manager, db: db}, nil
}

func (h *UsageBudgetHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	r.GET("/api/provider-usage-budgets", lib.ChainMiddlewares(h.list, middlewares...))
	const path = "/api/provider-usage-budgets/{keyID}"
	r.GET(path, lib.ChainMiddlewares(h.get, middlewares...))
	r.POST(path+"/refresh", lib.ChainMiddlewares(h.refresh, middlewares...))
	r.PUT(path, lib.ChainMiddlewares(h.put, middlewares...))
	r.DELETE(path, lib.ChainMiddlewares(h.remove, middlewares...))
	const providerPath = "/api/provider-usage-budgets/providers/{provider}"
	r.GET(providerPath, lib.ChainMiddlewares(h.getProvider, middlewares...))
	r.PUT(providerPath, lib.ChainMiddlewares(h.putProvider, middlewares...))
}

// list answers the budgets of one provider when ?provider= is set, and of every
// provider otherwise. ?enabled=true keeps only the keys whose budget is on.
func (h *UsageBudgetHandler) list(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	onlyEnabled := string(ctx.QueryArgs().Peek("enabled")) == "true"
	provider := schemas.ModelProvider(ctx.QueryArgs().Peek("provider"))
	if provider == "" {
		handlers.SendJSON(ctx, h.manager.ListAll(onlyEnabled))
		return
	}
	budgets := h.manager.List(provider)
	if onlyEnabled {
		budgets = keepEnabled(budgets)
	}
	handlers.SendJSON(ctx, budgets)
}

func keepEnabled(budgets []usagebudget.RegisteredBudget) []usagebudget.RegisteredBudget {
	kept := make([]usagebudget.RegisteredBudget, 0, len(budgets))
	for _, budget := range budgets {
		if budget.Enabled {
			kept = append(kept, budget)
		}
	}
	return kept
}

func (h *UsageBudgetHandler) get(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	id, _ := ctx.UserValue("keyID").(string)
	status, ok := h.manager.Status(id)
	if !ok {
		if provider := ctx.QueryArgs().Peek("provider"); len(provider) != 0 {
			handlers.SendJSON(ctx, h.manager.Preview(id, schemas.ModelProvider(provider)))
			return
		}
		handlers.SendError(ctx, fasthttp.StatusNotFound, "Provider key not found")
		return
	}
	handlers.SendJSON(ctx, status)
}

// refresh answers POST /api/provider-usage-budgets/{keyID}/refresh: it fetches
// the key's provider usage now, ahead of its refresh interval, and answers the
// fresh status. A failed fetch still answers 200 with refresh_failed set, like
// a scheduled refresh.
func (h *UsageBudgetHandler) refresh(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	id, _ := ctx.UserValue("keyID").(string)
	status, ok := h.manager.Refresh(ctx, id)
	if !ok {
		handlers.SendError(ctx, fasthttp.StatusNotFound, "Provider key not found")
		return
	}
	handlers.SendJSON(ctx, status)
}

func (h *UsageBudgetHandler) put(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	if h.db == nil {
		handlers.SendError(ctx, fasthttp.StatusConflict, "Usage budget preferences require a config store")
		return
	}
	id, _ := ctx.UserValue("keyID").(string)
	status, ok := h.manager.Status(id)
	if !ok {
		handlers.SendError(ctx, fasthttp.StatusNotFound, "Provider key not found")
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(ctx.PostBody(), &body); err != nil || body.Enabled == nil {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, "Expected an enabled boolean")
		return
	}
	if *body.Enabled && !status.Available {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, "No usage source configured for this key")
		return
	}
	if *body.Enabled && !status.ProviderEnabled {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, "Enable usage-synced budgets for the provider first")
		return
	}
	if !h.savePreference(ctx, id, *body.Enabled, "usage_budget.preference.update", "Usage budget preference saved") {
		return
	}
	h.get(ctx)
}

// remove answers DELETE /api/provider-usage-budgets/{keyID}. Deleting a key's
// budget turns its switch off, the same as a PUT with enabled false.
func (h *UsageBudgetHandler) remove(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	if h.db == nil {
		handlers.SendError(ctx, fasthttp.StatusConflict, "Usage budget preferences require a config store")
		return
	}
	id, _ := ctx.UserValue("keyID").(string)
	if _, ok := h.manager.Status(id); !ok {
		handlers.SendError(ctx, fasthttp.StatusNotFound, "Provider key not found")
		return
	}
	if !h.savePreference(ctx, id, false, "usage_budget.preference.delete", "Usage budget removed") {
		return
	}
	h.get(ctx)
}

// savePreference stores a key's switch, records the audit event, reads the row
// back and applies it to the manager. It reports false after it has answered
// the request with the error.
func (h *UsageBudgetHandler) savePreference(ctx *fasthttp.RequestCtx, id string, enabled bool, action, reloadFailure string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	row := tables.UsageBudgetPreference{KeyID: id, Enabled: enabled}
	if err := h.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"enabled"}),
	}).Create(&row).Error; err != nil {
		handlers.SendError(ctx, fasthttp.StatusInternalServerError, "Could not save usage budget preference")
		return false
	}
	lib.RecordAuditChange(ctx, action, "provider_key", id, "", nil, row)
	saved, err := lib.ReadDBRowWithRetries(ctx, func(ctx context.Context) (tables.UsageBudgetPreference, error) {
		var saved tables.UsageBudgetPreference
		err := h.db.WithContext(ctx).Take(&saved, "key_id = ?", id).Error
		return saved, err
	})
	if err != nil {
		handlers.SendReloadFailure(ctx, reloadFailure)
		return false
	}
	h.manager.SetPreference(id, saved.Enabled)
	return true
}

func (h *UsageBudgetHandler) getProvider(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	provider, _ := ctx.UserValue("provider").(string)
	handlers.SendJSON(ctx, h.manager.ProviderStatus(schemas.ModelProvider(provider)))
}

func (h *UsageBudgetHandler) putProvider(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	if h.db == nil {
		handlers.SendError(ctx, fasthttp.StatusConflict, "Usage budget preferences require a config store")
		return
	}
	provider, _ := ctx.UserValue("provider").(string)
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.Unmarshal(ctx.PostBody(), &body); err != nil || body.Enabled == nil {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, "Expected an enabled boolean")
		return
	}
	if *body.Enabled {
		status := h.manager.ProviderStatus(schemas.ModelProvider(provider))
		if !status.Supported {
			handlers.SendError(ctx, fasthttp.StatusBadRequest, "Provider has no usage source")
			return
		}
		if !status.Available {
			handlers.SendError(ctx, fasthttp.StatusBadRequest, "No usage source configured for this provider")
			return
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	row := tables.UsageBudgetProviderPreference{Provider: provider, Enabled: *body.Enabled}
	if err := h.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "provider"}},
		DoUpdates: clause.AssignmentColumns([]string{"enabled"}),
	}).Create(&row).Error; err != nil {
		handlers.SendError(ctx, fasthttp.StatusInternalServerError, "Could not save usage budget provider preference")
		return
	}
	lib.RecordAuditChange(ctx, "usage_budget.provider_preference.update", "provider", provider, "", nil, row)
	saved, err := lib.ReadDBRowWithRetries(ctx, func(ctx context.Context) (tables.UsageBudgetProviderPreference, error) {
		var saved tables.UsageBudgetProviderPreference
		err := h.db.WithContext(ctx).Take(&saved, "provider = ?", provider).Error
		return saved, err
	})
	if err != nil {
		handlers.SendReloadFailure(ctx, "Usage budget provider preference saved")
		return
	}
	h.manager.SetProviderPreference(provider, saved.Enabled)
	h.getProvider(ctx)
}
