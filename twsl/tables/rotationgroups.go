package tables

import "time"

// TableRotationGroupsConfig holds the virtual-provider rotation rules as one
// JSON document. There is only ever one row; the management API replaces it.
type TableRotationGroupsConfig struct {
	ID        int       `gorm:"primaryKey" json:"id"`
	RulesJSON string    `gorm:"column:rules_json;type:text;not null" json:"rules_json"`
	UpdatedAt time.Time `gorm:"index;not null" json:"updated_at"`
}

// TableName pins the physical table name.
func (TableRotationGroupsConfig) TableName() string { return "rotation_groups_config" }
