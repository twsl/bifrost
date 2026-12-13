package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/bytedance/sonic"
	"github.com/fasthttp/router"
	"github.com/maximhq/bifrost/core/schemas"
	ossHandlers "github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/lib"
	"github.com/twsl/bifrost/twsl/plugins/authproviders"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/valyala/fasthttp"
)

// AuthProvidersManager is the plugin surface the sign-in and account routes
// need. The handler owns only HTTP concerns; the plugin owns tokens and state.
type AuthProvidersManager interface {
	Start(ctx context.Context, kind authproviders.Kind) (*authproviders.Pending, *authproviders.Start, error)
	CompleteCode(ctx context.Context, state, paste string) (*tables.TableAuthAccount, error)
	ListAccounts(ctx context.Context) ([]*tables.AuthAccountView, error)
	DeleteAccount(ctx context.Context, id string) error
	SetEnabled(ctx context.Context, id string, enabled bool) error
}

// AuthProvidersHandler serves subscription sign-in and account management. Its
// paths live under /api/auth-providers so they never shadow OSS provider-key
// routes, including the existing Copilot sign-in endpoints.
type AuthProvidersHandler struct {
	manager AuthProvidersManager
}

// NewAuthProvidersHandler refuses a missing manager.
func NewAuthProvidersHandler(manager AuthProvidersManager) (*AuthProvidersHandler, error) {
	if manager == nil {
		return nil, ossHandlers.MissingDependency("auth-providers", "manager")
	}
	return &AuthProvidersHandler{manager: manager}, nil
}

// RegisterRoutes adds the sign-in, polling and account routes.
func (h *AuthProvidersHandler) RegisterRoutes(r *router.Router, middlewares ...schemas.BifrostHTTPMiddleware) {
	r.POST("/api/auth-providers/{provider}/sign-in", lib.ChainMiddlewares(h.start, middlewares...))
	r.POST("/api/auth-providers/{provider}/sign-in/complete", lib.ChainMiddlewares(h.complete, middlewares...))
	r.GET("/api/auth-providers/{provider}/accounts", lib.ChainMiddlewares(h.list, middlewares...))
	r.DELETE("/api/auth-providers/{provider}/accounts/{id}", lib.ChainMiddlewares(h.remove, middlewares...))
	r.PATCH("/api/auth-providers/{provider}/accounts/{id}", lib.ChainMiddlewares(h.setEnabled, middlewares...))
}

func (h *AuthProvidersHandler) kind(ctx *fasthttp.RequestCtx) (authproviders.Kind, bool) {
	provider, _ := ctx.UserValue("provider").(string)
	kind, ok := authproviders.ParseKind(provider)
	if !ok {
		ossHandlers.SendError(ctx, http.StatusBadRequest, "sign-in is only available for claude (anthropic) and codex (openai)")
	}
	return kind, ok
}

func (h *AuthProvidersHandler) start(ctx *fasthttp.RequestCtx) {
	kind, ok := h.kind(ctx)
	if !ok {
		return
	}
	_, started, err := h.manager.Start(ctx, kind)
	if err != nil {
		ossHandlers.SendError(ctx, http.StatusBadGateway, "could not start sign-in: "+err.Error())
		return
	}
	ossHandlers.SendJSON(ctx, started)
}

func (h *AuthProvidersHandler) complete(ctx *fasthttp.RequestCtx) {
	if _, ok := h.kind(ctx); !ok {
		return
	}
	var body struct {
		State string `json:"state"`
		Code  string `json:"code"`
	}
	if err := sonic.Unmarshal(ctx.PostBody(), &body); err != nil || strings.TrimSpace(body.State) == "" || strings.TrimSpace(body.Code) == "" {
		ossHandlers.SendError(ctx, http.StatusBadRequest, "state and code are required")
		return
	}
	account, err := h.manager.CompleteCode(ctx, body.State, body.Code)
	if err != nil {
		sendAuthError(ctx, err)
		return
	}
	ossHandlers.SendJSON(ctx, account.Public())
}

func (h *AuthProvidersHandler) list(ctx *fasthttp.RequestCtx) {
	kind, ok := h.kind(ctx)
	if !ok {
		return
	}
	accounts, err := h.manager.ListAccounts(ctx)
	if err != nil {
		sendAuthError(ctx, err)
		return
	}
	filtered := make([]*tables.AuthAccountView, 0, len(accounts))
	for _, account := range accounts {
		if account.Kind == string(kind) {
			filtered = append(filtered, account)
		}
	}
	ossHandlers.SendJSON(ctx, map[string]any{"accounts": filtered, "count": len(filtered)})
}

func (h *AuthProvidersHandler) remove(ctx *fasthttp.RequestCtx) {
	if _, ok := h.kind(ctx); !ok {
		return
	}
	id, _ := ctx.UserValue("id").(string)
	if err := h.manager.DeleteAccount(ctx, id); err != nil {
		sendAuthError(ctx, err)
		return
	}
	ossHandlers.SendJSON(ctx, map[string]string{"status": "success"})
}

func (h *AuthProvidersHandler) setEnabled(ctx *fasthttp.RequestCtx) {
	if _, ok := h.kind(ctx); !ok {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := sonic.Unmarshal(ctx.PostBody(), &body); err != nil || body.Enabled == nil {
		ossHandlers.SendError(ctx, http.StatusBadRequest, "enabled is required")
		return
	}
	id, _ := ctx.UserValue("id").(string)
	if err := h.manager.SetEnabled(ctx, id, *body.Enabled); err != nil {
		sendAuthError(ctx, err)
		return
	}
	accounts, err := h.manager.ListAccounts(ctx)
	if err != nil {
		sendAuthError(ctx, err)
		return
	}
	for _, account := range accounts {
		if account.ID == id {
			ossHandlers.SendJSON(ctx, account)
			return
		}
	}
	ossHandlers.SendJSON(ctx, map[string]string{"status": "success"})
}

func sendAuthError(ctx *fasthttp.RequestCtx, err error) {
	if errors.Is(err, editionstore.ErrAuthAccountNotFound) {
		ossHandlers.SendError(ctx, http.StatusNotFound, "authorization account not found")
		return
	}
	ossHandlers.SendError(ctx, http.StatusBadGateway, "authorization provider request failed: "+err.Error())
}
