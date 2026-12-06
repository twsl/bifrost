package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/twsl/bifrost/twsl/types"
	"gorm.io/gorm"
)

func newSSOTestStore(t *testing.T) configstore.ConfigStore {
	t.Helper()
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, migrations.NoopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	require.NoError(t, migrations.RegisterSSOTables(ctx, store.DB(), migrations.NoopLogger()))
	return store
}

func TestSSOConfigStoreRoundTrip(t *testing.T) {
	store := newSSOTestStore(t)
	ctx := context.Background()

	exists, err := SSOConfigExists(ctx, store)
	require.NoError(t, err)
	require.False(t, exists)

	empty, err := GetSSOConfig(ctx, store)
	require.NoError(t, err)
	require.False(t, empty.Enabled)

	cfg := &types.SSOConfig{
		Enabled:      true,
		IssuerURL:    "https://logto.example.com/oidc",
		ClientID:     "client",
		ClientSecret: "secret",
		AdminRoles:   []string{"admin"},
	}
	require.NoError(t, SetSSOConfig(ctx, store, cfg))

	exists, err = SSOConfigExists(ctx, store)
	require.NoError(t, err)
	require.True(t, exists)

	stored, err := GetSSOConfig(ctx, store)
	require.NoError(t, err)
	require.True(t, stored.Enabled)
	require.Equal(t, "secret", stored.ClientSecret)
	require.Equal(t, []string{"admin"}, stored.AdminRoles)
}

func TestSSOConfigRejectsUnreadableRow(t *testing.T) {
	store := newSSOTestStore(t)
	ctx := context.Background()
	require.NoError(t, store.DB().Create(&tables.TableSSOConfig{
		ID:         1,
		ConfigJSON: `{"enabled":true,"issuer_url":"not a url"}`,
		UpdatedAt:  time.Now(),
	}).Error)
	_, err := GetSSOConfig(ctx, store)
	require.ErrorIs(t, err, types.ErrSSOConfigUnreadable)
}

func TestUserUpsertKeepsAdminEdits(t *testing.T) {
	store := newSSOTestStore(t)
	ctx := context.Background()

	user, err := UpsertUser(ctx, store, &tables.TableSSOUser{
		Issuer: "https://idp", Subject: "sub-1", Email: "a@example.com", Role: types.RoleMember, Active: true, Source: types.UserSourceIDP,
	})
	require.NoError(t, err)
	require.NotZero(t, user.ID)

	// An admin promotes the user; a later login refreshes directory fields
	// but not the role or source.
	_, err = UpdateUser(ctx, store, user.ID, map[string]any{"role": types.RoleAdmin, "source": types.UserSourceAdmin})
	require.NoError(t, err)

	again, err := UpsertUser(ctx, store, &tables.TableSSOUser{
		Issuer: "https://idp", Subject: "sub-1", Email: "b@example.com", Role: types.RoleMember, Active: true, Source: types.UserSourceIDP,
	})
	require.NoError(t, err)
	require.Equal(t, user.ID, again.ID)
	require.Equal(t, "b@example.com", again.Email)
	require.Equal(t, types.RoleAdmin, again.Role)
	require.Equal(t, types.UserSourceAdmin, again.Source)

	// A deactivated user stays deactivated across logins.
	_, err = UpdateUser(ctx, store, user.ID, map[string]any{"active": false})
	require.NoError(t, err)
	again, err = UpsertUser(ctx, store, &tables.TableSSOUser{
		Issuer: "https://idp", Subject: "sub-1", Email: "c@example.com", Role: types.RoleMember, Active: true, Source: types.UserSourceIDP,
	})
	require.NoError(t, err)
	require.False(t, again.Active)
}

func TestAuthStateConsume(t *testing.T) {
	store := newSSOTestStore(t)
	ctx := context.Background()
	state := &types.SSOAuthState{
		State:        "state-1",
		Nonce:        "nonce",
		CodeVerifier: "verifier",
		RedirectTo:   "/workspace",
		ExpiresAt:    time.Now().Add(time.Minute).UTC().Format(time.RFC3339),
	}
	require.NoError(t, CreateAuthState(ctx, store, state))

	consumed, err := ConsumeAuthState(ctx, store, "state-1")
	require.NoError(t, err)
	require.Equal(t, "verifier", consumed.CodeVerifier)
	require.Equal(t, "/workspace", consumed.RedirectTo)

	// Consuming twice fails: the row is gone.
	_, err = ConsumeAuthState(ctx, store, "state-1")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestExpiredAuthStateIsRefused(t *testing.T) {
	store := newSSOTestStore(t)
	ctx := context.Background()
	require.NoError(t, CreateAuthState(ctx, store, &types.SSOAuthState{
		State: "expired", Nonce: "n", CodeVerifier: "v",
		ExpiresAt: time.Now().Add(-time.Minute).UTC().Format(time.RFC3339),
	}))
	_, err := ConsumeAuthState(ctx, store, "expired")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestSessionLink(t *testing.T) {
	store := newSSOTestStore(t)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)
	require.NoError(t, CreateSessionLink(ctx, store, "hash-1", 7, "refresh-1", expires))

	link, err := GetSessionLink(ctx, store, "hash-1")
	require.NoError(t, err)
	require.Equal(t, uint(7), link.UserID)
	require.Equal(t, "refresh-1", link.RefreshToken)

	require.NoError(t, UpdateSessionRefreshToken(ctx, store, "hash-1", "refresh-2", expires))
	link, err = GetSessionLink(ctx, store, "hash-1")
	require.NoError(t, err)
	require.Equal(t, "refresh-2", link.RefreshToken)

	require.NoError(t, DeleteSessionLink(ctx, store, "hash-1"))
	_, err = GetSessionLink(ctx, store, "hash-1")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

func TestDeleteUserRemovesSessions(t *testing.T) {
	store := newSSOTestStore(t)
	ctx := context.Background()
	user, err := UpsertUser(ctx, store, &tables.TableSSOUser{
		Issuer: "https://idp", Subject: "sub", Role: types.RoleMember, Active: true, Source: types.UserSourceIDP,
	})
	require.NoError(t, err)
	require.NoError(t, CreateSessionLink(ctx, store, "hash", user.ID, "", time.Now().Add(time.Hour)))

	require.NoError(t, DeleteUser(ctx, store, user.ID))
	_, err = GetUser(ctx, store, user.ID)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = GetSessionLink(ctx, store, "hash")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
}
