package boot

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/encrypt"
	"github.com/stretchr/testify/require"
	"github.com/twsl/bifrost/twsl/migrations"
	editionstore "github.com/twsl/bifrost/twsl/store"
	"github.com/twsl/bifrost/twsl/tables"
)

// TestSessionAdminGate pins the SSO session gate: only a linked, active
// admin user acts as a local admin; members, viewers, inactive admins and
// password sessions (no link) are not admins through the gate.
func TestSessionAdminGate(t *testing.T) {
	ctx := context.Background()
	store, err := configstore.NewConfigStore(ctx, &configstore.Config{
		Enabled: true,
		Type:    configstore.ConfigStoreTypeSQLite,
		Config:  &configstore.SQLiteConfig{Path: filepath.Join(t.TempDir(), "config.db")},
	}, migrations.NoopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { store.Close(context.Background()) })
	require.NoError(t, migrations.RegisterSSOTables(ctx, store.DB(), migrations.NoopLogger()))

	mkUser := func(subject, role string, active bool) *tables.TableSSOUser {
		t.Helper()
		user, err := editionstore.UpsertUser(ctx, store, &tables.TableSSOUser{
			Issuer: "https://issuer.example.com", Subject: subject,
			Email: subject + "@example.com", Role: role, Active: active,
		})
		require.NoError(t, err)
		return user
	}
	admin := mkUser("admin-1", "admin", true)
	member := mkUser("member-1", "member", true)
	viewer := mkUser("viewer-1", "viewer", true)
	inactiveAdmin := mkUser("inactive-1", "admin", true)
	// GORM's default:true would override a false Active on create; deactivate
	// through the update path an admin uses.
	_, err = editionstore.UpdateUser(ctx, store, inactiveAdmin.ID, map[string]any{"active": false})
	require.NoError(t, err)

	link := func(token string, userID uint) {
		t.Helper()
		require.NoError(t, editionstore.CreateSessionLink(ctx, store, encrypt.HashSHA256(token), userID, "", time.Now().Add(time.Hour)))
	}
	link("tok-admin", admin.ID)
	link("tok-member", member.ID)
	link("tok-viewer", viewer.ID)
	link("tok-inactive", inactiveAdmin.ID)

	gate := SessionAdminGate(func() configstore.ConfigStore { return store })
	require.NotNil(t, gate)

	cases := []struct {
		token  string
		linked bool
		admin  bool
	}{
		{"tok-admin", true, true},
		{"tok-member", true, false},
		{"tok-viewer", true, false},
		{"tok-inactive", true, false},
		{"tok-password-session", false, false},
	}
	for _, tc := range cases {
		linked, isAdmin, err := gate(tc.token)
		require.NoError(t, err, tc.token)
		require.Equal(t, tc.linked, linked, tc.token)
		require.Equal(t, tc.admin, isAdmin, tc.token)
	}

	require.Nil(t, SessionAdminGate(nil), "no store supplier means no gate")

	noStore := SessionAdminGate(func() configstore.ConfigStore { return nil })
	linked, isAdmin, err := noStore("tok-admin")
	require.NoError(t, err)
	require.False(t, linked)
	require.False(t, isAdmin)
}
