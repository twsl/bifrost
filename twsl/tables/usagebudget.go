package tables

// UsageBudgetPreference stores an explicit opt-in or opt-out for a provider key.
type UsageBudgetPreference struct {
	KeyID   string `gorm:"primaryKey;type:varchar(255)"`
	Enabled bool   `gorm:"not null"`
}

func (UsageBudgetPreference) TableName() string { return "twsl_usage_budget_preferences" }
