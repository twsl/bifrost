package tables

// UsageBudgetPreference stores an explicit opt-in or opt-out for a provider key.
type UsageBudgetPreference struct {
	KeyID   string `gorm:"primaryKey;type:varchar(255)"`
	Enabled bool   `gorm:"not null"`
}

func (UsageBudgetPreference) TableName() string { return "twsl_usage_budget_preferences" }

// UsageBudgetProviderPreference stores the provider-level switch for
// usage-synced budgets. Keys of an enabled provider are on unless their own
// preference turns them off.
type UsageBudgetProviderPreference struct {
	Provider string `gorm:"primaryKey;type:varchar(255)"`
	Enabled  bool   `gorm:"not null"`
}

func (UsageBudgetProviderPreference) TableName() string {
	return "twsl_usage_budget_provider_preferences"
}
