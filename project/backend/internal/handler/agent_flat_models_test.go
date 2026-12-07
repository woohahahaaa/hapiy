package handler

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// openFlatTestDB opens the in-memory sqlite DB used by the flat-model
// tests (same pattern as the other handler tests).
func openFlatTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := model.AutoMigrate(db); err != nil {
		t.Fatal(err)
	}
	return db
}

// seedFlatModelsFile stores a rule + config file row for the GET models
// endpoint and returns the DB and the row id.
func seedFlatModelsFile(t *testing.T, rule model.AgentTypeRule, content string) (*gorm.DB, string) {
	t.Helper()
	db := openFlatTestDB(t)
	if err := db.Create(&rule).Error; err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "models.json")
	if err := writeFile(path, content); err != nil {
		t.Fatal(err)
	}
	row := model.AgentConfigFile{RecordName: "flat", AgentType: rule.Name, Mode: "local", Path: path}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	return db, row.ID
}

// TestGetAgentConfigFileModels_flatStructure covers the WorkBuddy-shaped
// rule: provider path empty (no provider layer), model path pointing at a
// flat model container. The endpoint must read only the model container
// and answer with a flat list instead of providers. Both shapes are
// covered: the wrapped {"models":[...]} document and the bare top-level
// array WorkBuddy currently writes.
func TestGetAgentConfigFileModels_flatStructure(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name    string
		content string
	}{
		{"wrapped models key", `{"models":[{"id":"a","url":"https://api.example.com/v1/chat/completions"},{"id":"b"}]}`},
		{"bare top-level array", `[{"id":"a","url":"https://api.example.com/v1/chat/completions"},{"id":"b"}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rule := model.AgentTypeRule{Name: "WorkBuddy"}
			if err := rule.SetJsonPaths(model.AgentJsonPaths{Model: "models", ModelsContainer: "array"}); err != nil {
				t.Fatal(err)
			}
			db, rowID := seedFlatModelsFile(t, rule, tc.content)

			r := gin.New()
			r.GET("/agent-config-files/:id/models", GetAgentConfigFileModels(db, nil))
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest("GET", "/agent-config-files/"+rowID+"/models", nil))
			if w.Code != 200 {
				t.Fatalf("status %d: %s", w.Code, w.Body.String())
			}
			var resp struct {
				Data struct {
					Flat      bool `json:"flat"`
					Providers []any
					Models    []struct {
						ID     string          `json:"id"`
						Config json.RawMessage `json:"config"`
					} `json:"models"`
				} `json:"data"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if !resp.Data.Flat {
				t.Fatalf("flat must be true: %s", w.Body.String())
			}
			if len(resp.Data.Providers) != 0 {
				t.Fatalf("flat answer must carry no providers: %s", w.Body.String())
			}
			if len(resp.Data.Models) != 2 || resp.Data.Models[0].ID != "a" || resp.Data.Models[1].ID != "b" {
				t.Fatalf("flat models wrong: %s", w.Body.String())
			}
			if !strings.Contains(string(resp.Data.Models[0].Config), "/chat/completions") {
				t.Fatalf("model config must be the full entry: %s", resp.Data.Models[0].Config)
			}
		})
	}
}

// TestGetAgentConfigFileModels_providerModeUnchanged: rules with a
// provider path keep the old answer shape (flat=false, providers filled).
func TestGetAgentConfigFileModels_providerModeUnchanged(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rule := model.AgentTypeRule{Name: "opencode-v1"}
	if err := rule.SetJsonPaths(model.AgentJsonPaths{
		Provider:        "provider",
		Model:           "provider.{provider_id}.models",
		ModelsContainer: "object",
	}); err != nil {
		t.Fatal(err)
	}
	db, rowID := seedFlatModelsFile(t, rule, `{"provider":{"wooh":{"options":{"apiKey":"k"},"models":{"gpt-x":{"limit":{"context":1}}}}}}`)

	r := gin.New()
	r.GET("/agent-config-files/:id/models", GetAgentConfigFileModels(db, nil))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/agent-config-files/"+rowID+"/models", nil))
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			Flat      bool `json:"flat"`
			Providers []struct {
				ProviderID string `json:"provider_id"`
				Models     []struct {
					ID string `json:"id"`
				} `json:"models"`
			} `json:"providers"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Data.Flat {
		t.Fatalf("provider-mode rule must not be flat: %s", w.Body.String())
	}
	if len(resp.Data.Providers) != 1 || resp.Data.Providers[0].ProviderID != "wooh" {
		t.Fatalf("providers wrong: %s", w.Body.String())
	}
	if len(resp.Data.Providers[0].Models) != 1 || resp.Data.Providers[0].Models[0].ID != "gpt-x" {
		t.Fatalf("provider models wrong: %s", w.Body.String())
	}
}

// TestGetAgentConfigFileModels_modelPathUnconfigured: a rule with no
// model path at all stays an error (e.g. TOML-only agents whose rule
// declares no JSON paths).
func TestGetAgentConfigFileModels_modelPathUnconfigured(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rule := model.AgentTypeRule{Name: "ChatGPT"}
	if err := rule.SetJsonPaths(model.AgentJsonPaths{}); err != nil {
		t.Fatal(err)
	}
	db, rowID := seedFlatModelsFile(t, rule, `{}`)

	r := gin.New()
	r.GET("/agent-config-files/:id/models", GetAgentConfigFileModels(db, nil))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/agent-config-files/"+rowID+"/models", nil))
	if w.Code != 400 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "AGENT_TYPE_JSON_PATHS_UNCONFIGURED_DETAIL") {
		t.Fatalf("want unconfigured code, got %s", w.Body.String())
	}
}

// TestGetAgentConfigFileModels_flatPathMiss: a flat rule whose model path
// misses on a non-array root is a rule/config error, not an empty list.
func TestGetAgentConfigFileModels_flatPathMiss(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rule := model.AgentTypeRule{Name: "WorkBuddy"}
	if err := rule.SetJsonPaths(model.AgentJsonPaths{Model: "models", ModelsContainer: "array"}); err != nil {
		t.Fatal(err)
	}
	db, rowID := seedFlatModelsFile(t, rule, `{}`)

	r := gin.New()
	r.GET("/agent-config-files/:id/models", GetAgentConfigFileModels(db, nil))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/agent-config-files/"+rowID+"/models", nil))
	if w.Code != 400 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
}

// TestCreateManagedProvider_flatRuleRejected: a flat model structure has
// no provider layer, so 添加托管供应商 fails fast with a dedicated code
// instead of only failing at sync time.
func TestCreateManagedProvider_flatRuleRejected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rule := model.AgentTypeRule{Name: "WorkBuddy"}
	if err := rule.SetJsonPaths(model.AgentJsonPaths{Model: "models", ModelsContainer: "array"}); err != nil {
		t.Fatal(err)
	}
	db, rowID := seedFlatModelsFile(t, rule, `[]`)

	r := gin.New()
	r.POST("/agent-config-files/:id/managed-providers", CreateManagedProvider(db, nil))
	body := `{"name":"hapiying","provider_ids":["p1"],"groups":[{"endpoint":"/v1/chat/completions"}]}`
	req := httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 400 {
		t.Fatalf("status %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "MANAGED_FLAT_UNSUPPORTED") {
		t.Fatalf("want MANAGED_FLAT_UNSUPPORTED, got %s", w.Body.String())
	}
}
