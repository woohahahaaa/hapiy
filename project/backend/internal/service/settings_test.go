package service

import (
	"encoding/json"
	"testing"

	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func newSettingsServiceTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Setting{}); err != nil {
		t.Fatalf("automigrate: %v", err)
	}
	return db
}

func TestGetSetting_returnsBuiltInDefaults(t *testing.T) {
	db := newSettingsServiceTestDB(t)
	cases := map[string]string{
		"automatic_disable_recovery_minutes": "120",
		"backup_frequency":                   "daily",
		"default_model_list_endpoint":        "/v1/models",
		"own_model_list_endpoint":            "/v1/models",
		"recovery_timed_minutes":             "60",
	}
	for key, want := range cases {
		got, err := GetSetting(db, key)
		if err != nil {
			t.Fatalf("GetSetting(%s): %v", key, err)
		}
		if got != want {
			t.Fatalf("GetSetting(%s) = %q, want %q", key, got, want)
		}
	}
}

func TestEffectiveSettings_mergesDefaultsAndOverrides(t *testing.T) {
	db := newSettingsServiceTestDB(t)
	if err := db.Create(&model.Setting{Key: "backup_frequency", Value: "never"}).Error; err != nil {
		t.Fatalf("seed override: %v", err)
	}
	if err := db.Create(&model.Setting{Key: "own_model_list_endpoint", Value: ""}).Error; err != nil {
		t.Fatalf("seed empty: %v", err)
	}
	if err := db.Create(&model.Setting{Key: "custom_unknown", Value: "x"}).Error; err != nil {
		t.Fatalf("seed unknown: %v", err)
	}
	rows, err := EffectiveSettings(db)
	if err != nil {
		t.Fatalf("EffectiveSettings: %v", err)
	}
	got := make(map[string]string, len(rows))
	for _, row := range rows {
		got[row.Key] = row.Value
	}
	if got["backup_frequency"] != "never" {
		t.Fatalf("stored override lost: got %q", got["backup_frequency"])
	}
	if got["own_model_list_endpoint"] != "/v1/models" {
		t.Fatalf("empty stored value should fall back to default, got %q", got["own_model_list_endpoint"])
	}
	if got["channel_affinity"] == "" {
		t.Fatalf("channel_affinity default missing")
	}
	var affinity struct {
		Enabled         bool     `json:"enabled"`
		SessionIDFields []string `json:"session_id_fields"`
		ModelFields     []string `json:"model_fields"`
		TTLSeconds      int      `json:"ttl_seconds"`
	}
	if err := json.Unmarshal([]byte(got["channel_affinity"]), &affinity); err != nil {
		t.Fatalf("channel_affinity default is not JSON: %v", err)
	}
	if !affinity.Enabled || affinity.TTLSeconds != 1800 || len(affinity.SessionIDFields) == 0 {
		t.Fatalf("unexpected channel_affinity default: %+v", affinity)
	}
	if got["custom_unknown"] != "x" {
		t.Fatalf("unknown stored key should be preserved, got %q", got["custom_unknown"])
	}
	for _, key := range []string{"flow_light_colors", "recovery_request_handler", "token_usage_fields", "reverse_proxy_domains", "theme_registry"} {
		if !json.Valid([]byte(got[key])) {
			t.Fatalf("default %s is not valid JSON: %q", key, got[key])
		}
	}
}
