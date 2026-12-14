package authproviders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/tables"
)

// Start begins a login and keeps its state server-side.
func (p *Plugin) Start(ctx context.Context, kind Kind) (*Pending, *Start, error) {
	var pending *Pending
	var started *Start
	var err error
	switch kind {
	case KindClaude:
		pending, started, err = p.engine.StartClaude(ctx)
	case KindCodex:
		pending, started, err = p.engine.StartCodex(ctx)
	default:
		return nil, nil, fmt.Errorf("unsupported authorization provider %q", kind)
	}
	if err != nil {
		return nil, nil, err
	}
	data, err := json.Marshal(pending)
	if err != nil {
		return nil, nil, err
	}
	store.PurgeExpiredAuthPending(ctx, p.store)
	if err := store.SaveAuthPending(ctx, p.store, pending.State, string(kind), data, pending.ExpiresAt); err != nil {
		return nil, nil, fmt.Errorf("save sign-in state: %w", err)
	}
	return pending, started, nil
}

// CompleteCode finishes either subscription login from the code the operator
// pasted. Both dario flows are authorization-code flows with PKCE.
func (p *Plugin) CompleteCode(ctx context.Context, state, paste string) (*tables.TableAuthAccount, error) {
	var pending Pending
	if err := store.GetAuthPending(ctx, p.store, state, &pending); err != nil {
		return nil, err
	}
	var tokens *Tokens
	var err error
	switch pending.Kind {
	case KindClaude:
		tokens, err = p.engine.CompleteClaude(ctx, &pending, paste)
	case KindCodex:
		tokens, err = p.engine.CompleteCodex(ctx, &pending, paste)
	default:
		return nil, fmt.Errorf("unsupported authorization provider %q", pending.Kind)
	}
	if err != nil {
		return nil, err
	}
	account, err := p.saveAccount(ctx, pending.Kind, tokens)
	if err != nil {
		return nil, err
	}
	_ = store.DeleteAuthPending(ctx, p.store, state)
	return account, p.Reload(ctx)
}

func (p *Plugin) saveAccount(ctx context.Context, kind Kind, tokens *Tokens) (*tables.TableAuthAccount, error) {
	if tokens == nil || tokens.AccessToken == "" {
		return nil, errors.New("authorization server returned no access token")
	}
	name := strings.TrimSpace(tokens.Email)
	if name == "" {
		name = strings.TrimSpace(tokens.AccountID)
	}
	if name == "" {
		name = string(kind)
	}
	provider := kind.Provider()
	if kind == KindClaude {
		provider = string(p.config.claudeProvider())
	} else {
		provider = string(p.config.codexProvider())
	}
	account := &tables.TableAuthAccount{
		ID:             uuid.NewString(),
		SessionID:      uuid.NewString(),
		Kind:           string(kind),
		Provider:       provider,
		Name:           name,
		Email:          tokens.Email,
		AccountID:      tokens.AccountID,
		OrganizationID: tokens.OrganizationID,
		Plan:           tokens.Plan,
		AccessToken:    tokens.AccessToken,
		RefreshToken:   tokens.RefreshToken,
		ExpiresAt:      tokens.ExpiresAt,
		Enabled:        true,
		Status:         "ready",
		LastRefresh:    time.Now().UTC(),
	}
	if err := store.SaveAuthAccount(ctx, p.store, account); err != nil {
		return nil, fmt.Errorf("save authorization account: %w", err)
	}
	return account, nil
}

// ListAccounts returns every stored account in its credential-free form.
func (p *Plugin) ListAccounts(ctx context.Context) ([]*tables.AuthAccountView, error) {
	rows, err := store.ListAuthAccounts(ctx, p.store)
	if err != nil {
		return nil, err
	}
	views := make([]*tables.AuthAccountView, 0, len(rows))
	for i := range rows {
		views = append(views, rows[i].Public())
	}
	return views, nil
}

// DeleteAccount removes an account and its in-memory handle.
func (p *Plugin) DeleteAccount(ctx context.Context, id string) error {
	if err := store.DeleteAuthAccount(ctx, p.store, id); err != nil {
		return err
	}
	p.accounts.Delete(id)
	return p.Reload(ctx)
}

// SetEnabled changes whether an account may serve inference requests.
func (p *Plugin) SetEnabled(ctx context.Context, id string, enabled bool) error {
	if err := store.SetAuthAccountEnabled(ctx, p.store, id, enabled); err != nil {
		return err
	}
	return p.Reload(ctx)
}
