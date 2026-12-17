package handlers

import (
	"context"
	"strings"
	"testing"

	"github.com/fasthttp/router"
	"github.com/twsl/bifrost/twsl/plugins/authproviders"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/valyala/fasthttp"
)

type fakeAuthManager struct {
	started  authproviders.Kind
	state    string
	paste    string
	enabled  bool
	deleteID string
	missing  bool
}

func (f *fakeAuthManager) Start(_ context.Context, kind authproviders.Kind) (*authproviders.Pending, *authproviders.Start, error) {
	f.started = kind
	start := &authproviders.Start{Kind: kind, Provider: kind.Provider(), Flow: authproviders.FlowCode, State: "state-1", AuthorizeURL: "https://example.com/authorize"}
	return &authproviders.Pending{State: "state-1", Kind: kind}, start, nil
}

func (f *fakeAuthManager) CompleteCode(_ context.Context, state, paste string) (*tables.TableAuthAccount, error) {
	f.state, f.paste = state, paste
	return &tables.TableAuthAccount{ID: "acct-1", Kind: string(authproviders.KindClaude), Name: "a@example.com", Enabled: true}, nil
}

func (f *fakeAuthManager) ListAccounts(context.Context) ([]*tables.AuthAccountView, error) {
	return []*tables.AuthAccountView{{ID: "acct-1", Kind: string(authproviders.KindClaude), Enabled: true}}, nil
}

func (f *fakeAuthManager) DeleteAccount(_ context.Context, id string) error {
	f.deleteID = id
	if f.missing {
		return editionstore.ErrAuthAccountNotFound
	}
	return nil
}

func (f *fakeAuthManager) SetEnabled(_ context.Context, _ string, enabled bool) error {
	f.enabled = enabled
	return nil
}

func newAuthHandler(t *testing.T, manager AuthProvidersManager) *router.Router {
	t.Helper()
	h, err := NewAuthProvidersHandler(manager)
	if err != nil {
		t.Fatal(err)
	}
	r := router.New()
	h.RegisterRoutes(r)
	return r
}

func callAuthRoute(t *testing.T, r *router.Router, method, path, body string) *fasthttp.RequestCtx {
	t.Helper()
	ctx := &fasthttp.RequestCtx{}
	ctx.Request.Header.SetMethod(method)
	ctx.Request.SetRequestURI(path)
	ctx.Request.SetBodyString(body)
	handler, _ := r.Lookup(method, path, ctx)
	if handler == nil {
		t.Fatalf("no handler for %s %s", method, path)
	}
	handler(ctx)
	return ctx
}

func TestNewAuthProvidersHandlerRequiresManager(t *testing.T) {
	if _, err := NewAuthProvidersHandler(nil); err == nil {
		t.Fatal("expected an error for a missing manager")
	}
}

func TestAuthProviderRoutes(t *testing.T) {
	manager := &fakeAuthManager{}
	r := newAuthHandler(t, manager)
	for _, route := range []struct{ method, path string }{
		{"POST", "/api/auth-providers/{provider}/sign-in"},
		{"POST", "/api/auth-providers/{provider}/sign-in/complete"},
		{"GET", "/api/auth-providers/{provider}/accounts"},
		{"DELETE", "/api/auth-providers/{provider}/accounts/{id}"},
		{"PATCH", "/api/auth-providers/{provider}/accounts/{id}"},
	} {
		found := false
		for _, path := range r.List()[route.method] {
			if path == route.path {
				found = true
			}
		}
		if !found {
			t.Errorf("route %s %s is not registered", route.method, route.path)
		}
	}

	ctx := callAuthRoute(t, r, "POST", "/api/auth-providers/anthropic/sign-in", "")
	if ctx.Response.StatusCode() != 200 || manager.started != authproviders.KindClaude {
		t.Fatalf("claude start: status=%d kind=%s body=%s", ctx.Response.StatusCode(), manager.started, ctx.Response.Body())
	}
	ctx = callAuthRoute(t, r, "POST", "/api/auth-providers/openai/sign-in", "")
	if ctx.Response.StatusCode() != 200 || manager.started != authproviders.KindCodex {
		t.Fatalf("codex start: status=%d kind=%s", ctx.Response.StatusCode(), manager.started)
	}
	ctx = callAuthRoute(t, r, "POST", "/api/auth-providers/claude/sign-in/complete", `{"state":"state-1","code":"code#state-1"}`)
	if ctx.Response.StatusCode() != 200 || manager.paste != "code#state-1" {
		t.Fatalf("complete: status=%d body=%s", ctx.Response.StatusCode(), ctx.Response.Body())
	}
	if strings.Contains(string(ctx.Response.Body()), "refresh_token") {
		t.Fatal("the account response leaked a credential")
	}
	// Both subscriptions finish the same way: the operator pastes the code.
	ctx = callAuthRoute(t, r, "POST", "/api/auth-providers/codex/sign-in/complete", `{"state":"state-1","code":"code#state-1"}`)
	if ctx.Response.StatusCode() != 200 || manager.paste != "code#state-1" {
		t.Fatalf("codex complete: status=%d body=%s", ctx.Response.StatusCode(), ctx.Response.Body())
	}
	ctx = callAuthRoute(t, r, "DELETE", "/api/auth-providers/claude/accounts/acct-1", "")
	if ctx.Response.StatusCode() != 200 || manager.deleteID != "acct-1" {
		t.Fatalf("delete: status=%d id=%s", ctx.Response.StatusCode(), manager.deleteID)
	}
	ctx = callAuthRoute(t, r, "PATCH", "/api/auth-providers/claude/accounts/acct-1", `{"enabled":false}`)
	if ctx.Response.StatusCode() != 200 || manager.enabled {
		t.Fatalf("disable: status=%d enabled=%v", ctx.Response.StatusCode(), manager.enabled)
	}
}

func TestAuthProviderRoutesRejectWrongProvidersAndBadBodies(t *testing.T) {
	manager := &fakeAuthManager{}
	r := newAuthHandler(t, manager)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/auth-providers/gemini/sign-in", ""},
		{"POST", "/api/auth-providers/claude/sign-in/complete", `{}`},
		{"POST", "/api/auth-providers/codex/sign-in/complete", `{}`},
	} {
		ctx := callAuthRoute(t, r, tc.method, tc.path, tc.body)
		if ctx.Response.StatusCode() != fasthttp.StatusBadRequest {
			t.Errorf("%s %s: status=%d, want 400", tc.method, tc.path, ctx.Response.StatusCode())
		}
	}
	manager.missing = true
	ctx := callAuthRoute(t, r, "DELETE", "/api/auth-providers/claude/accounts/missing", "")
	if ctx.Response.StatusCode() != fasthttp.StatusNotFound {
		t.Fatalf("missing account: status=%d, want 404", ctx.Response.StatusCode())
	}
}

var _ AuthProvidersManager = (*fakeAuthManager)(nil)
