package service

import (
	"errors"
	"sort"

	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/gorm"
)

// defaultSettings contains the built-in default values for system settings.
// These are returned when the database has no value for a key, and are also
// merged into the settings list so every consumer sees one effective value.
var defaultSettings = map[string]string{
	"active_requests_retention_minutes":  "5",
	"automatic_disable_recovery_minutes": "120",
	"backup_frequency":                   BackupFrequencyDaily,
	"backup_modules":                     defaultBackupModulesJSON,
	"backup_path":                        DefaultBackupPath,
	"base_url_suffix":                    "",
	"billing_currency":                   "CNY",
	"channel_affinity":                   `{"enabled":true,"session_id_fields":["X-Conversation-Id","X-Session-Id","x-opencode-session"],"model_fields":["model"],"ttl_seconds":1800}`,
	"debug_executor_node_info":           "false",
	"debug_flow_lights":                  "false",
	"default_model_list_endpoint":        "/v1/models",
	"exchange_rate_api_url":              "https://open.er-api.com/v6/latest/USD",
	"exchange_rate_auto_refresh":         "true",
	"exchange_rate_field":                "rates.CNY",
	"exchange_rate_usd_cny":              "7.2",
	"flow_light_colors":                  `["#00D2D3","#FF9F1A","#1DD1A1","#EE5A24","#0984E3","#6C5CE7","#FD79A8","#FDCB6E","#00B894","#E17055","#74B9FF"]`,
	"mcp_enabled":                        "false",
	"onboarding_skipped":                 "false",
	"own_model_list_endpoint":            "/v1/models",
	"overload_enabled":                   "true",
	"overload_memory_percent":            "90",
	"recovery_mode":                      "probe",
	"recovery_request_handler":           recoveryRequestHandlerDefaultJSON,
	"recovery_timed_minutes":             "60",
	"recovery_ttfb_seconds":              "50",
	"reverse_proxy_domains":              "[]",
	"theme_dark":                         "default",
	"theme_light":                        "default",
	"theme_registry":                     "[]",
	"token_usage_fields":                 `{"prompt_tokens":["usage.prompt_tokens","usage.input_tokens"],"cache_write_tokens":["usage.prompt_cache_miss_tokens","usage.cache_creation_input_tokens"],"cache_read_tokens":["usage.prompt_cache_hit_tokens","usage.cache_read_input_tokens","usage.prompt_tokens_details.cached_tokens"],"completion_tokens":["usage.completion_tokens","usage.output_tokens"]}`,
	"topology_active_requests_height":    "300",
	"ui_language":                        "zh",
	"web_search_url":                     "",
}

// Default recovery request rewriter: strips bulky user content, multimodal
// base64 payloads and tool schemas before replaying a recorded request, and
// delays replay of body-less records by two hours.
const recoveryRequestHandlerDefaultJSON = `{"ops":[` +
	`{"path":"messages.#.content","action":"replace","value":"你好"},` +
	`{"path":"input.#.content","action":"replace","value":"你好"},` +
	`{"path":"messages.#.content.#(type==\"text\").text","action":"replace","value":"你好"},` +
	`{"path":"input.#.content.#(type==\"input_text\").text","action":"replace","value":"你好"},` +
	`{"path":"messages.#.content.#(type==\"image_url\").image_url.url","action":"delete","value":""},` +
	`{"path":"messages.#.content.#(type==\"input_audio\").input_audio.data","action":"delete","value":""},` +
	`{"path":"messages.#.content.#(type==\"file\").file.file_data","action":"delete","value":""},` +
	`{"path":"input.#.content.#(type==\"input_image\").image_url","action":"delete","value":""},` +
	`{"path":"input.#.content.#(type==\"input_file\").file_data","action":"delete","value":""},` +
	`{"path":"messages.#.content.#(type==\"image\").source.data","action":"delete","value":""},` +
	`{"path":"messages.#.content.#(type==\"document\").source.data","action":"delete","value":""},` +
	`{"path":"messages.#(role==\"system\").content","action":"replace","value":"你好"},` +
	`{"path":"messages.#(role==\"developer\").content","action":"replace","value":"你好"},` +
	`{"path":"instructions","action":"replace","value":"你好"},` +
	`{"path":"system","action":"replace","value":"你好"},` +
	`{"path":"system.#.text","action":"replace","value":"你好"},` +
	`{"path":"tools","action":"delete","value":""},` +
	`{"path":"functions","action":"delete","value":""}` +
	`],"timeout_hours":2}`

// DefaultSettingValue returns the built-in default for a setting key.
func DefaultSettingValue(key string) (string, bool) {
	value, ok := defaultSettings[key]
	return value, ok
}

// GetSetting returns the value for a system setting key.
// Priority: database value > hardcoded default > "".
func GetSetting(db *gorm.DB, key string) (string, error) {
	var setting model.Setting
	err := db.Where("key = ?", key).First(&setting).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if def, ok := defaultSettings[key]; ok {
			return def, nil
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if setting.Value == "" {
		if def, ok := defaultSettings[key]; ok {
			return def, nil
		}
	}
	return setting.Value, nil
}

// EffectiveSettings returns every stored setting merged over the built-in
// defaults, ordered by key. Stored rows win unless their value is empty, in
// which case the built-in default applies. Unknown stored keys are preserved.
func EffectiveSettings(db *gorm.DB) ([]model.Setting, error) {
	var rows []model.Setting
	if err := db.Find(&rows).Error; err != nil {
		return nil, err
	}
	stored := make(map[string]model.Setting, len(rows))
	for _, row := range rows {
		stored[row.Key] = row
	}
	merged := make([]model.Setting, 0, len(rows)+len(defaultSettings))
	seen := make(map[string]bool, len(defaultSettings))
	for key, def := range defaultSettings {
		seen[key] = true
		value := def
		if row, ok := stored[key]; ok && row.Value != "" {
			value = row.Value
		}
		merged = append(merged, model.Setting{Key: key, Value: value})
	}
	for _, row := range rows {
		if !seen[row.Key] {
			merged = append(merged, row)
		}
	}
	sort.Slice(merged, func(i, j int) bool { return merged[i].Key < merged[j].Key })
	return merged, nil
}
