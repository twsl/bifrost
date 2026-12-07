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
	Status(string) (usagebudget.Status, bool)
	Preview(string, schemas.ModelProvider) usagebudget.Status
	SetPreference(string, bool)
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
	r.PUT(path, lib.ChainMiddlewares(h.put, middlewares...))
}

func (h *UsageBudgetHandler) list(ctx *fasthttp.RequestCtx) {
	noStore(ctx)
	provider := schemas.ModelProvider(ctx.QueryArgs().Peek("provider"))
	if provider == "" {
		handlers.SendError(ctx, fasthttp.StatusBadRequest, "Expected a provider")
		return
	}
	handlers.SendJSON(ctx, h.manager.List(provider))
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
	h.mu.Lock()
	defer h.mu.Unlock()
	row := tables.UsageBudgetPreference{KeyID: id, Enabled: *body.Enabled}
	if err := h.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "key_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"enabled"}),
	}).Create(&row).Error; err != nil {
		handlers.SendError(ctx, fasthttp.StatusInternalServerError, "Could not save usage budget preference")
		return
	}
	lib.RecordAuditChange(ctx, "usage_budget.preference.update", "provider_key", id, "", nil, row)
	saved, err := lib.ReadDBRowWithRetries(ctx, func(ctx context.Context) (tables.UsageBudgetPreference, error) {
		var saved tables.UsageBudgetPreference
		err := h.db.WithContext(ctx).Take(&saved, "key_id = ?", id).Error
		return saved, err
	})
	if err != nil {
		handlers.SendReloadFailure(ctx, "Usage budget preference saved")
		return
	}
	h.manager.SetPreference(id, saved.Enabled)
	h.get(ctx)
}
