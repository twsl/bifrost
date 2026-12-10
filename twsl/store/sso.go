// Package store owns the edition's config-store reads and writes for SSO
// settings, provisioned users, session links and in-flight authorization
// requests. It uses the OSS ConfigStore.DB() seam rather than adding feature
// methods to the OSS interface.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/maximhq/bifrost/framework/configstore"
	configtables "github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/encrypt"
	"github.com/twsl/bifrost/twsl/tables"
	"github.com/twsl/bifrost/twsl/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const ssoConfigRowID = 1

// SSOConfigExists reports whether the settings row has been written. It lets
// boot seed the config.json entry only on a fresh database, never over an
// admin edit.
func SSOConfigExists(ctx context.Context, s configstore.ConfigStore) (bool, error) {
	var count int64
	if err := s.DB().WithContext(ctx).Model(&tables.TableSSOConfig{}).Where("id = ?", ssoConfigRowID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// secretPrefix marks a client secret stored encrypted inside the settings
// document. A value without it was written while encryption was disabled.
const secretPrefix = "enc:"

// GetSSOConfig reads the single stored settings document. A gateway with no
// row yet returns an empty config; a row this version cannot read is
// unreadable.
func GetSSOConfig(ctx context.Context, s configstore.ConfigStore) (*types.SSOConfig, error) {
	var row tables.TableSSOConfig
	if err := s.DB().WithContext(ctx).First(&row, "id = ?", ssoConfigRowID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return &types.SSOConfig{}, nil
		}
		return nil, err
	}
	cfg := &types.SSOConfig{}
	if row.ConfigJSON != "" {
		if err := json.Unmarshal([]byte(row.ConfigJSON), cfg); err != nil {
			return nil, fmt.Errorf("%w: SSO config: %w", types.ErrSSOConfigUnreadable, err)
		}
	}
	if strings.HasPrefix(cfg.ClientSecret, secretPrefix) {
		if !encrypt.IsEnabled() {
			return nil, fmt.Errorf("%w: stored SSO client secret is encrypted but no encryption key is configured", types.ErrSSOConfigUnreadable)
		}
		secret, err := encrypt.Decrypt(strings.TrimPrefix(cfg.ClientSecret, secretPrefix))
		if err != nil {
			return nil, fmt.Errorf("%w: SSO client secret: %w", types.ErrSSOConfigUnreadable, err)
		}
		cfg.ClientSecret = secret
	}
	if err := types.ValidateSSOConfig(cfg); err != nil {
		return nil, fmt.Errorf("%w: %w", types.ErrSSOConfigUnreadable, err)
	}
	return cfg, nil
}

// SetSSOConfig replaces the stored settings document in one upsert.
func SetSSOConfig(ctx context.Context, s configstore.ConfigStore, cfg *types.SSOConfig) error {
	if err := types.ValidateSSOConfig(cfg); err != nil {
		return err
	}
	toStore := *cfg
	if toStore.ClientSecret != "" {
		if encrypt.IsEnabled() {
			ciphertext, err := encrypt.Encrypt(toStore.ClientSecret)
			if err != nil {
				return fmt.Errorf("failed to encrypt SSO client secret: %w", err)
			}
			toStore.ClientSecret = secretPrefix + ciphertext
		}
	}
	data, err := json.Marshal(&toStore)
	if err != nil {
		return fmt.Errorf("failed to marshal SSO config: %w", err)
	}
	row := tables.TableSSOConfig{
		ID:         ssoConfigRowID,
		ConfigJSON: string(data),
		UpdatedAt:  time.Now().UTC(),
	}
	return s.DB().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		UpdateAll: true,
	}).Create(&row).Error
}

// ListUsers returns every provisioned user, newest first.
func ListUsers(ctx context.Context, s configstore.ConfigStore) ([]tables.TableSSOUser, error) {
	var users []tables.TableSSOUser
	if err := s.DB().WithContext(ctx).Order("id ASC").Find(&users).Error; err != nil {
		return nil, err
	}
	return users, nil
}

// GetUser reads one user by ID.
func GetUser(ctx context.Context, s configstore.ConfigStore, id uint) (*tables.TableSSOUser, error) {
	var user tables.TableSSOUser
	if err := s.DB().WithContext(ctx).First(&user, "id = ?", id).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

// FindUserBySubject reads the user for an external identity.
func FindUserBySubject(ctx context.Context, s configstore.ConfigStore, issuer, subject string) (*tables.TableSSOUser, error) {
	var user tables.TableSSOUser
	if err := s.DB().WithContext(ctx).First(&user, "issuer = ? AND subject = ?", issuer, subject).Error; err != nil {
		return nil, err
	}
	return &user, nil
}

// UpsertUser creates or refreshes the row for an IdP identity and returns the
// stored row. An admin-managed row keeps its role and source; the IdP only
// refreshes directory fields.
func UpsertUser(ctx context.Context, s configstore.ConfigStore, user *tables.TableSSOUser) (*tables.TableSSOUser, error) {
	now := time.Now().UTC()
	err := s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing tables.TableSSOUser
		err := tx.First(&existing, "issuer = ? AND subject = ?", user.Issuer, user.Subject).Error
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			user.CreatedAt, user.UpdatedAt = now, now
			return tx.Create(user).Error
		case err != nil:
			return err
		}
		updates := map[string]any{
			"email":      user.Email,
			"name":       user.Name,
			"username":   user.Username,
			"active":     existing.Active,
			"updated_at": now,
		}
		if existing.Source != types.UserSourceAdmin {
			updates["role"] = user.Role
			updates["source"] = types.UserSourceIDP
		}
		if user.LastLoginAt != nil {
			updates["last_login_at"] = user.LastLoginAt
		}
		if err := tx.Model(&existing).Updates(updates).Error; err != nil {
			return err
		}
		return tx.First(&existing, existing.ID).Error
	})
	if err != nil {
		return nil, err
	}
	return FindUserBySubject(ctx, s, user.Issuer, user.Subject)
}

// UpdateUser applies admin edits to one user row.
func UpdateUser(ctx context.Context, s configstore.ConfigStore, id uint, updates map[string]any) (*tables.TableSSOUser, error) {
	updates["updated_at"] = time.Now().UTC()
	res := s.DB().WithContext(ctx).Model(&tables.TableSSOUser{}).Where("id = ?", id).Updates(updates)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	return GetUser(ctx, s, id)
}

// DeleteUser removes one user row and every session link that names it.
func DeleteUser(ctx context.Context, s configstore.ConfigStore, id uint) error {
	return s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := revokeUserSessionsTx(tx, id); err != nil {
			return err
		}
		res := tx.Delete(&tables.TableSSOUser{}, id)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// RevokeUserSessions deletes every OSS session and session link for a user, so
// a deactivated or deleted account cannot keep using a live dashboard cookie.
func RevokeUserSessions(ctx context.Context, s configstore.ConfigStore, id uint) error {
	return s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return revokeUserSessionsTx(tx, id)
	})
}

func revokeUserSessionsTx(tx *gorm.DB, id uint) error {
	var hashes []string
	if err := tx.Model(&tables.TableSSOSession{}).Where("user_id = ?", id).Pluck("token_hash", &hashes).Error; err != nil {
		return err
	}
	if len(hashes) > 0 {
		if err := tx.Where("token_hash IN ?", hashes).Delete(&configtables.SessionsTable{}).Error; err != nil {
			return err
		}
	}
	return tx.Where("user_id = ?", id).Delete(&tables.TableSSOSession{}).Error
}

// CreateAuthState stores one in-flight authorization request.
func CreateAuthState(ctx context.Context, s configstore.ConfigStore, state *types.SSOAuthState) error {
	expires, err := time.Parse(time.RFC3339, state.ExpiresAt)
	if err != nil {
		return fmt.Errorf("invalid auth state expiry: %w", err)
	}
	row := tables.TableSSOAuthState{
		State:        state.State,
		Nonce:        state.Nonce,
		CodeVerifier: state.CodeVerifier,
		RedirectTo:   state.RedirectTo,
		ExpiresAt:    expires,
		CreatedAt:    time.Now().UTC(),
	}
	return s.DB().WithContext(ctx).Create(&row).Error
}

// ConsumeAuthState reads and deletes one authorization request. A missing or
// expired row is gorm.ErrRecordNotFound.
func ConsumeAuthState(ctx context.Context, s configstore.ConfigStore, state string) (*types.SSOAuthState, error) {
	var row tables.TableSSOAuthState
	err := s.DB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.First(&row, "state = ?", state).Error; err != nil {
			return err
		}
		return tx.Delete(&tables.TableSSOAuthState{}, "state = ?", state).Error
	})
	if err != nil {
		return nil, err
	}
	if row.ExpiresAt.Before(time.Now()) {
		return nil, gorm.ErrRecordNotFound
	}
	return &types.SSOAuthState{
		State:        row.State,
		Nonce:        row.Nonce,
		CodeVerifier: row.CodeVerifier,
		RedirectTo:   row.RedirectTo,
		ExpiresAt:    row.ExpiresAt.Format(time.RFC3339),
	}, nil
}

// PurgeExpiredAuthStates drops states whose callback never arrived.
func PurgeExpiredAuthStates(ctx context.Context, s configstore.ConfigStore) error {
	return s.DB().WithContext(ctx).Where("expires_at < ?", time.Now()).Delete(&tables.TableSSOAuthState{}).Error
}

// CreateSessionLink records which user an OSS session token belongs to and
// keeps the IdP refresh token server-side. The token is stored hashed.
func CreateSessionLink(ctx context.Context, s configstore.ConfigStore, tokenHash string, userID uint, refreshToken string, expiresAt time.Time) error {
	stored := refreshToken
	if stored != "" && encrypt.IsEnabled() {
		ciphertext, err := encrypt.Encrypt(stored)
		if err != nil {
			return fmt.Errorf("failed to encrypt SSO refresh token: %w", err)
		}
		stored = secretPrefix + ciphertext
	}
	now := time.Now().UTC()
	row := tables.TableSSOSession{
		TokenHash:    tokenHash,
		UserID:       userID,
		RefreshToken: stored,
		ExpiresAt:    expiresAt,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	return s.DB().WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "token_hash"}},
		UpdateAll: true,
	}).Create(&row).Error
}

// SSOSession is the decrypted session link.
type SSOSession struct {
	UserID       uint
	RefreshToken string
	ExpiresAt    time.Time
}

// GetSessionLink reads one session link by the OSS token hash.
func GetSessionLink(ctx context.Context, s configstore.ConfigStore, tokenHash string) (*SSOSession, error) {
	var row tables.TableSSOSession
	if err := s.DB().WithContext(ctx).First(&row, "token_hash = ?", tokenHash).Error; err != nil {
		return nil, err
	}
	refresh := row.RefreshToken
	if strings.HasPrefix(refresh, secretPrefix) {
		if !encrypt.IsEnabled() {
			return nil, fmt.Errorf("%w: stored SSO refresh token is encrypted but no encryption key is configured", types.ErrSSOConfigUnreadable)
		}
		decrypted, err := encrypt.Decrypt(strings.TrimPrefix(refresh, secretPrefix))
		if err != nil {
			return nil, err
		}
		refresh = decrypted
	}
	return &SSOSession{UserID: row.UserID, RefreshToken: refresh, ExpiresAt: row.ExpiresAt}, nil
}

// UpdateSessionRefreshToken replaces the stored refresh token and expiry.
func UpdateSessionRefreshToken(ctx context.Context, s configstore.ConfigStore, tokenHash, refreshToken string, expiresAt time.Time) error {
	stored := refreshToken
	if stored != "" && encrypt.IsEnabled() {
		ciphertext, err := encrypt.Encrypt(stored)
		if err != nil {
			return fmt.Errorf("failed to encrypt SSO refresh token: %w", err)
		}
		stored = secretPrefix + ciphertext
	}
	return s.DB().WithContext(ctx).Model(&tables.TableSSOSession{}).
		Where("token_hash = ?", tokenHash).
		Updates(map[string]any{"refresh_token": stored, "expires_at": expiresAt, "updated_at": time.Now().UTC()}).Error
}

// DeleteSessionLink removes the link for a dashboard token.
func DeleteSessionLink(ctx context.Context, s configstore.ConfigStore, tokenHash string) error {
	return s.DB().WithContext(ctx).Where("token_hash = ?", tokenHash).Delete(&tables.TableSSOSession{}).Error
}

// PurgeExpiredSessionLinks drops links whose OSS session has expired.
func PurgeExpiredSessionLinks(ctx context.Context, s configstore.ConfigStore) error {
	return s.DB().WithContext(ctx).Where("expires_at < ?", time.Now()).Delete(&tables.TableSSOSession{}).Error
}
