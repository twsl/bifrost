package tables

import "time"

// TableAuthAccount is one subscription login whose tokens Bifrost manages. The
// access token is the credential inference uses; the refresh token is kept so
// the plugin can mint a new access token before the old one expires. Both are
// never returned by the management API.
type TableAuthAccount struct {
	ID             string `gorm:"primaryKey;type:varchar(64)" json:"id"`
	Kind           string `gorm:"type:varchar(16);not null;index" json:"kind"`
	Provider       string `gorm:"type:varchar(64);not null;index" json:"provider"`
	Name           string `gorm:"type:varchar(255);not null" json:"name"`
	Email          string `gorm:"type:varchar(320);index" json:"email"`
	AccountID      string `gorm:"type:varchar(255);index" json:"account_id"`
	OrganizationID string `gorm:"type:varchar(255)" json:"organization_id"`
	Plan           string `gorm:"type:varchar(64)" json:"plan"`
	// SessionID is the stable Claude Code session identity dario sends with
	// every inference request for an account.
	SessionID    string    `gorm:"type:varchar(64)" json:"-"`
	AccessToken  string    `gorm:"type:text;not null" json:"-"`
	RefreshToken string    `gorm:"type:text;not null" json:"-"`
	ExpiresAt    time.Time `gorm:"index;not null" json:"expires_at"`
	Enabled      bool      `gorm:"not null;default:true" json:"enabled"`
	Status       string    `gorm:"type:varchar(32);not null;default:ready" json:"status"`
	LastRefresh  time.Time `json:"last_refresh"`
	LastError    string    `gorm:"type:text" json:"last_error,omitempty"`
	CreatedAt    time.Time `gorm:"index;not null" json:"created_at"`
	UpdatedAt    time.Time `gorm:"index;not null" json:"updated_at"`
}

// TableName pins the physical table name.
func (TableAuthAccount) TableName() string { return "auth_accounts" }

// Public returns a copy safe to send over the management API: credentials are
// omitted, so a listing cannot leak a subscription token.
func (a *TableAuthAccount) Public() *AuthAccountView {
	if a == nil {
		return nil
	}
	return &AuthAccountView{
		ID:             a.ID,
		Kind:           a.Kind,
		Provider:       a.Provider,
		Name:           a.Name,
		Email:          a.Email,
		AccountID:      a.AccountID,
		OrganizationID: a.OrganizationID,
		Plan:           a.Plan,
		ExpiresAt:      a.ExpiresAt,
		Enabled:        a.Enabled,
		Status:         a.Status,
		LastRefresh:    a.LastRefresh,
		LastError:      a.LastError,
		CreatedAt:      a.CreatedAt,
		UpdatedAt:      a.UpdatedAt,
	}
}

// TableAuthPending is one in-flight authorization request. The state and PKCE
// verifier stay server-side so the browser only ever sees an authorize URL or
// a device code. Rows are removed when the login completes or expires.
type TableAuthPending struct {
	State     string    `gorm:"primaryKey;type:varchar(64)" json:"state"`
	Kind      string    `gorm:"type:varchar(16);not null" json:"kind"`
	DataJSON  string    `gorm:"type:text;not null" json:"-"`
	ExpiresAt time.Time `gorm:"index;not null" json:"expires_at"`
	CreatedAt time.Time `gorm:"not null" json:"created_at"`
}

// TableName pins the physical table name.
func (TableAuthPending) TableName() string { return "auth_pending" }

// AuthAccountView is the credential-free shape returned by the API.
type AuthAccountView struct {
	ID             string    `json:"id"`
	Kind           string    `json:"kind"`
	Provider       string    `json:"provider"`
	Name           string    `json:"name"`
	Email          string    `json:"email,omitempty"`
	AccountID      string    `json:"account_id,omitempty"`
	OrganizationID string    `json:"organization_id,omitempty"`
	Plan           string    `json:"plan,omitempty"`
	ExpiresAt      time.Time `json:"expires_at"`
	Enabled        bool      `json:"enabled"`
	Status         string    `json:"status"`
	LastRefresh    time.Time `json:"last_refresh,omitempty"`
	LastError      string    `json:"last_error,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}
