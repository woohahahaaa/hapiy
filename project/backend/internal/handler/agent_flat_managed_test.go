package handler

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/gorm"
)

// seedFlatManagedDB 建一套平铺规则（WorkBuddy 形状：provider 留空、模型容
// 器就是文件里的数组）+ 一个真实供应商 + 配置文件，供托管同步测试。
func seedFlatManagedDB(t *testing.T, fileContent string) (*gorm.DB, string, string, string) {
	t.Helper()
	db := openFlatTestDB(t)
	rule := model.AgentTypeRule{Name: "WorkBuddy"}
	if err := rule.SetJsonPaths(model.AgentJsonPaths{Model: "models", ModelsContainer: "array"}); err != nil {
		t.Fatal(err)
	}
	if err := rule.SetRecommendations([]model.AgentRecommendation{
		{Scope: "model", Key: "id", Required: true},
		{Scope: "model", Key: "name"},
		// endpointFieldFor / apiKeyFieldFor 就按这张表解析 url 与 apiKey 字段。
		{Scope: "model", Key: "url"},
		{Scope: "model", Key: "apiKey", Required: true},
	}); err != nil {
		t.Fatal(err)
	}
	if err := rule.SetModelInfoFields(model.AgentModelInfoFieldPaths{
		MaxContext:     model.ModelInfoPath("maxInputTokens"),
		MaxOutputToken: model.ModelInfoPath("maxOutputTokens"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&rule).Error; err != nil {
		t.Fatal(err)
	}

	p := model.Provider{
		Name:      "HAPIY-A",
		Endpoints: `[{"pathSuffix":"/v1/chat/completions"}]`,
		Models:    `[{"model":"gpt-x"},{"model":"gpt-y"}]`,
		Keys:      `["sk-a"]`,
	}
	if err := db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "models.json")
	if err := writeFile(path, fileContent); err != nil {
		t.Fatal(err)
	}
	row := model.AgentConfigFile{RecordName: "wb", AgentType: "WorkBuddy", Mode: "local", TargetOS: "mac", Path: path}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}

	// models.dev 快照：新鲜的空快照，让 load() 不走网络。
	modelsDev.mu.Lock()
	modelsDev.cached = &modelsDevSnapshot{fetchedAt: time.Now()}
	modelsDev.mu.Unlock()
	return db, row.ID, path, p.ID
}

func newFlatManagedRouter(db *gorm.DB) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/agent-config-files/:id/managed-providers", CreateManagedProvider(db, nil))
	r.GET("/agent-config-files/:id/managed-providers", ListManagedProviders(db, nil))
	r.POST("/agent-config-files/:id/managed-providers/:mid/sync", SyncManagedProvider(db, nil))
	r.DELETE("/agent-config-files/:id/managed-providers/:mid", DeleteManagedProvider(db, nil))
	return r
}

// createFlatManaged creates the managed provider row through the API
// (creation must be allowed for flat rules).
func createFlatManaged(t *testing.T, r *gin.Engine, rowID, pid string) {
	t.Helper()
	body := `{"name":"hapiying","base_url":"https://gw.example.com","api_key":"sk-token-1","provider_ids":` +
		idsJSON([]string{pid}) + `,"groups":[{"endpoint":"/v1/chat/completions","suffix":"-C"}]}`
	req := httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("create managed: %d %s", w.Code, w.Body.String())
	}
}

// expectedManagedURL builds the URL a managed record generates for one
// endpoint: base + 托管标记 + endpoint（标记按记录 id 派生）。
func expectedManagedURL(t *testing.T, db *gorm.DB, base, endpoint string) string {
	t.Helper()
	var m model.ManagedAgentProvider
	if err := db.First(&m).Error; err != nil {
		t.Fatal(err)
	}
	return base + model.ManagedHostMark(m.ID) + endpoint
}

// flatManagedEntries reads the file and returns its entries keyed by id.
func flatManagedEntries(t *testing.T, path string) map[string]map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("written file must stay valid JSON: %v\n%s", err, raw)
	}
	out := map[string]map[string]any{}
	switch c := root.(type) {
	case []any:
		for _, item := range c {
			e, _ := item.(map[string]any)
			id, _ := e["id"].(string)
			if id != "" {
				out[id] = e
			}
		}
	case map[string]any:
		models, _ := c["models"].([]any)
		for _, item := range models {
			e, _ := item.(map[string]any)
			id, _ := e["id"].(string)
			if id != "" {
				out[id] = e
			}
		}
	default:
		t.Fatalf("unexpected root shape: %s", raw)
	}
	return out
}

func flatPendingSync(t *testing.T, r *gin.Engine, rowID string) bool {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/agent-config-files/"+rowID+"/managed-providers", nil))
	if w.Code != 200 {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var payload struct {
		Data []struct {
			PendingSync bool `json:"pending_sync"`
			Groups      []struct {
				Pending       bool `json:"pending"`
				PendingFields int  `json:"pending_fields"`
			} `json:"groups"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 1 {
		t.Fatalf("want one managed provider: %s", w.Body.String())
	}
	return payload.Data[0].PendingSync
}

// TestFlatManagedSyncBareArray: 平铺结构的托管同步把网关模型条目写进裸数组
// 文件（WorkBuddy 当前形状）：用户条目保留、生成条目标上归属 vendor、带
// url/apiKey、同步后收敛，删除托管行时生成条目清干净。
func TestFlatManagedSyncBareArray(t *testing.T) {
	user := `[{"id":"mine","vendor":"Custom","url":"https://mine.example.com/v1/chat/completions","apiKey":"sk-mine"}]`
	db, rowID, path, pid := seedFlatManagedDB(t, user)
	r := newFlatManagedRouter(db)

	createFlatManaged(t, r, rowID, pid)
	mid := managedProviderID(db)

	// 未同步：pending。
	if !flatPendingSync(t, r, rowID) {
		t.Fatal("a freshly created managed provider must be pending before sync")
	}

	// 同步。
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(raw)), "[") {
		t.Fatalf("bare-array file shape must be preserved:\n%s", raw)
	}
	entries := flatManagedEntries(t, path)
	if len(entries) != 3 {
		t.Fatalf("want user + 2 managed entries, got %v\n%s", entries, raw)
	}
	if entries["mine"] == nil || entries["mine"]["vendor"] != "Custom" {
		t.Fatalf("user entry must survive untouched:\n%s", raw)
	}
	for _, id := range []string{"gpt-x", "gpt-y"} {
		e := entries[id]
		if e == nil {
			t.Fatalf("managed entry %s missing:\n%s", id, raw)
		}
		if got, _ := e["vendor"].(string); got != "hapiying-C" {
			t.Fatalf("entry %s marker wrong: %v", id, e["vendor"])
		}
		if got, _ := e["url"].(string); got != expectedManagedURL(t, db, "https://gw.example.com", "/v1/chat/completions") {
			t.Fatalf("entry %s url wrong: %v", id, e["url"])
		}
		if got, _ := e["apiKey"].(string); got != "sk-token-1" {
			t.Fatalf("entry %s apiKey wrong: %v", id, e["apiKey"])
		}
	}

	// 同步收敛 + 幂等：再同步一次内容逐字节一致。
	if flatPendingSync(t, r, rowID) {
		t.Fatalf("sync must converge (pending_sync=false):\n%s", raw)
	}
	first := string(raw)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("second sync: %d %s", w.Code, w.Body.String())
	}
	again, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != first {
		t.Fatalf("sync must be byte-stable:\n--- first\n%s\n--- again\n%s", first, again)
	}

	// 删除托管行：生成条目清掉，用户条目保留。
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("DELETE", "/agent-config-files/"+rowID+"/managed-providers/"+mid, nil))
	if w.Code != 200 {
		t.Fatalf("delete: %d %s", w.Code, w.Body.String())
	}
	entries = flatManagedEntries(t, path)
	if len(entries) != 1 || entries["mine"] == nil {
		t.Fatalf("managed entries must be removed on delete, user entry kept: %v", entries)
	}
}

// TestFlatManagedSyncWrappedShape: {models:[…]} 形状的文件同步后还是这个
// 形状，顶层的其他键（availableModels）不受影响。
func TestFlatManagedSyncWrappedShape(t *testing.T) {
	user := `{"models":[{"id":"mine","vendor":"Custom"}],"availableModels":["mine"]}`
	db, rowID, path, pid := seedFlatManagedDB(t, user)
	r := newFlatManagedRouter(db)

	createFlatManaged(t, r, rowID, pid)
	mid := managedProviderID(db)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("wrapped shape must stay an object: %v\n%s", err, raw)
	}
	if _, ok := parsed["models"].([]any); !ok {
		t.Fatalf("models key must stay an array:\n%s", raw)
	}
	avail, _ := parsed["availableModels"].([]any)
	if len(avail) != 1 || avail[0] != "mine" {
		t.Fatalf("availableModels must be preserved:\n%s", raw)
	}
	entries := flatManagedEntries(t, path)
	if len(entries) != 3 || entries["gpt-x"] == nil {
		t.Fatalf("managed entries missing:\n%s", raw)
	}
	if got, _ := entries["gpt-x"]["vendor"].(string); got != "hapiying-C" {
		t.Fatalf("marker wrong: %v", entries["gpt-x"]["vendor"])
	}
}
