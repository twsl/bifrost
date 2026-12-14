package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/twsl/bifrost/twsl/tables"
	"gorm.io/gorm"
)

// ErrAuthAccountNotFound means no account has the requested id.
var ErrAuthAccountNotFound = errors.New("authorization account not found")

// ListAuthAccounts returns every stored account, newest first.
func ListAuthAccounts(ctx context.Context, s configstore.ConfigStore) ([]tables.TableAuthAccount, error) {
	var rows []tables.TableAuthAccount
	err := s.DB().WithContext(ctx).Order("created_at desc").Find(&rows).Error
	return rows, err
}

// ListAuthAccountsByProvider returns the accounts that can serve a provider.
func ListAuthAccountsByProvider(ctx context.Context, s configstore.ConfigStore, provider string) ([]tables.TableAuthAccount, error) {
	var rows []tables.TableAuthAccount
	err := s.DB().WithContext(ctx).Where("provider = ? AND enabled = ?", provider, true).Order("created_at asc").Find(&rows).Error
	return rows, err
}

// GetAuthAccount reads one account by id.
func GetAuthAccount(ctx context.Context, s configstore.ConfigStore, id string) (*tables.TableAuthAccount, error) {
	var row tables.TableAuthAccount
	if err := s.DB().WithContext(ctx).First(&row, "id = ?", id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrAuthAccountNotFound
		}
		return nil, err
	}
	return &row, nil
}

// SaveAuthAccount inserts or replaces an account. The id is generated when
// empty; an existing row keeps its creation time.
func SaveAuthAccount(ctx context.Context, s configstore.ConfigStore, account *tables.TableAuthAccount) error {
	if account == nil {
		return errors.New("account is required")
	}
	now := time.Now().UTC()
	if strings.TrimSpace(account.ID) == "" {
		account.ID = uuid.NewString()
	}
	if account.CreatedAt.IsZero() {
		account.CreatedAt = now
	}
	account.UpdatedAt = now
	return s.DB().WithContext(ctx).Save(account).Error
}

// UpdateAuthAccountTokens writes the rotated token pair and refresh metadata
// for one account. It does not touch operator-owned fields such as Enabled, so
// a background refresh can never override an administrator's decision.
func UpdateAuthAccountTokens(ctx context.Context, s configstore.ConfigStore, id, accessToken, refreshToken string, expiresAt time.Time, status, lastError string) error {
	now := time.Now().UTC()
	updates := map[string]any{
		"access_token":  accessToken,
		"refresh_token": refreshToken,
		"expires_at":    expiresAt,
		"last_refresh":  now,
		"status":        status,
		"last_error":    lastError,
		"updated_at":    now,
	}
	result := s.DB().WithContext(ctx).Model(&tables.TableAuthAccount{}).Where("id = ?", id).Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrAuthAccountNotFound
	}
	return nil
}

// SetAuthAccountEnabled changes only an account's enabled flag.
func SetAuthAccountEnabled(ctx context.Context, s configstore.ConfigStore, id string, enabled bool) error {
	result := s.DB().WithContext(ctx).Model(&tables.TableAuthAccount{}).Where("id = ?", id).
		Updates(map[string]any{"enabled": enabled, "updated_at": time.Now().UTC()})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrAuthAccountNotFound
	}
	return nil
}

// DeleteAuthAccount removes one account by id.
func DeleteAuthAccount(ctx context.Context, s configstore.ConfigStore, id string) error {
	result := s.DB().WithContext(ctx).Delete(&tables.TableAuthAccount{}, "id = ?", id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrAuthAccountNotFound
	}
	return nil
}

// SaveAuthPending stores an in-flight login. The caller owns the JSON encoding
// so the store has no dependency on the OAuth flow's concrete types.
func SaveAuthPending(ctx context.Context, s configstore.ConfigStore, state, kind string, data []byte, expiresAt time.Time) error {
	row := tables.TableAuthPending{
		State:     state,
		Kind:      kind,
		DataJSON:  string(data),
		ExpiresAt: expiresAt.UTC(),
		CreatedAt: time.Now().UTC(),
	}
	return s.DB().WithContext(ctx).Save(&row).Error
}

// GetAuthPending reads an in-flight login and decodes it into data.
func GetAuthPending(ctx context.Context, s configstore.ConfigStore, state string, data any) error {
	var row tables.TableAuthPending
	if err := s.DB().WithContext(ctx).First(&row, "state = ?", state).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrAuthAccountNotFound
		}
		return err
	}
	if time.Now().After(row.ExpiresAt) {
		return ErrAuthAccountNotFound
	}
	return json.Unmarshal([]byte(row.DataJSON), data)
}

// DeleteAuthPending removes a login once it has completed or expired.
func DeleteAuthPending(ctx context.Context, s configstore.ConfigStore, state string) error {
	return s.DB().WithContext(ctx).Delete(&tables.TableAuthPending{}, "state = ?", state).Error
}

// PurgeExpiredAuthPending drops stale login rows. It is best effort: a failed
// purge never blocks a sign-in.
func PurgeExpiredAuthPending(ctx context.Context, s configstore.ConfigStore) {
	_ = s.DB().WithContext(ctx).Where("expires_at < ?", time.Now().UTC()).Delete(&tables.TableAuthPending{}).Error
}
