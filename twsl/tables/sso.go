package tables

import "time"

// TableSSOConfig holds the edition's SSO settings as one JSON document. There
// is only ever one row: the admin API replaces the document as a whole.
type TableSSOConfig struct {
	ID         int       `gorm:"primaryKey" json:"id"`
	ConfigJSON string    `gorm:"column:config_json;type:text;not null" json:"config_json"`
	UpdatedAt  time.Time `gorm:"index;not null" json:"updated_at"`
}

// TableName pins the physical table name.
func (TableSSOConfig) TableName() string { return "sso_config" }

// TableSSOUser is one dashboard user provisioned from an IdP or created by an
// admin. (Issuer, Subject) is the stable external identity.
type TableSSOUser struct {
	ID          uint       `gorm:"primaryKey;autoIncrement" json:"id"`
	Issuer      string     `gorm:"type:varchar(512);not null;uniqueIndex:idx_sso_user_subject" json:"issuer"`
	Subject     string     `gorm:"type:varchar(512);not null;uniqueIndex:idx_sso_user_subject" json:"subject"`
	Email       string     `gorm:"type:varchar(320);index" json:"email"`
	Name        string     `gorm:"type:varchar(255)" json:"name"`
	Username    string     `gorm:"type:varchar(255);index" json:"username"`
	Role        string     `gorm:"type:varchar(32);not null;default:member" json:"role"`
	Active      bool       `gorm:"not null;default:true" json:"active"`
	Source      string     `gorm:"type:varchar(16);not null;default:idp" json:"source"`
	LastLoginAt *time.Time `json:"last_login_at,omitempty"`
	CreatedAt   time.Time  `gorm:"index;not null" json:"created_at"`
	UpdatedAt   time.Time  `gorm:"index;not null" json:"updated_at"`
}

// TableName pins the physical table name.
func (TableSSOUser) TableName() string { return "sso_users" }

// TableSSOSession links an OSS dashboard session token to the provisioned user
// and keeps the IdP refresh token server-side so a session can outlive the
// short-lived IdP access token. TokenHash is the SHA-256 of the OSS session
// token; the token itself is never stored here.
type TableSSOSession struct {
	ID           uint      `gorm:"primaryKey;autoIncrement" json:"id"`
	TokenHash    string    `gorm:"type:varchar(64);not null;uniqueIndex" json:"token_hash"`
	UserID       uint      `gorm:"not null;index" json:"user_id"`
	RefreshToken string    `gorm:"type:text" json:"-"`
	ExpiresAt    time.Time `gorm:"index;not null" json:"expires_at"`
	CreatedAt    time.Time `gorm:"index;not null" json:"created_at"`
	UpdatedAt    time.Time `gorm:"index;not null" json:"updated_at"`
}

// TableName pins the physical table name.
func (TableSSOSession) TableName() string { return "sso_sessions" }

// TableSSOAuthState is one in-flight OIDC authorization request. Rows are
// short-lived and removed when their callback arrives or their TTL passes.
type TableSSOAuthState struct {
	State        string    `gorm:"primaryKey;type:varchar(64)" json:"state"`
	Nonce        string    `gorm:"type:varchar(64);not null" json:"nonce"`
	CodeVerifier string    `gorm:"type:varchar(128);not null" json:"code_verifier"`
	RedirectTo   string    `gorm:"type:varchar(1024)" json:"redirect_to"`
	ExpiresAt    time.Time `gorm:"index;not null" json:"expires_at"`
	CreatedAt    time.Time `gorm:"index;not null" json:"created_at"`
}

// TableName pins the physical table name.
func (TableSSOAuthState) TableName() string { return "sso_auth_states" }
