package boot

import (
	"context"
	"errors"

	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/encrypt"
	"github.com/maximhq/bifrost/transports/v2/bifrost-http/handlers"
	editionstore "github.com/twsl/bifrost/twsl/store"
	twsltypes "github.com/twsl/bifrost/twsl/types"
	"gorm.io/gorm"
)

// SessionAdminGate builds the auth middleware's session gate from the edition
// SSO store: a dashboard session linked to a provisioned user is a local
// admin only when that user is an active admin. Password sessions (no link)
// are unlinked and keep the OSS behaviour. The store is resolved through
// storeFn on each call because boot creates the config store after the
// composition root wires the option.
func SessionAdminGate(storeFn func() configstore.ConfigStore) handlers.SessionAdminGate {
	if storeFn == nil {
		return nil
	}
	return func(token string) (linked bool, admin bool, err error) {
		store := storeFn()
		if store == nil {
			return false, false, nil
		}
		link, err := editionstore.GetSessionLink(context.Background(), store, encrypt.HashSHA256(token))
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, false, nil
		}
		if err != nil {
			return false, false, err
		}
		user, err := editionstore.GetUser(context.Background(), store, link.UserID)
		if err != nil {
			return false, false, err
		}
		return true, user.Role == twsltypes.RoleAdmin && user.Active, nil
	}
}
