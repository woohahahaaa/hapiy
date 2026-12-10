package handler

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/model"
)

// managedListRow 是托管供应商列表响应用到的字段子集。
type managedListRow struct {
	ID           string             `json:"id"`
	Groups       []managedListGroup `json:"groups"`
	HiddenGroups []struct {
		Endpoint string `json:"endpoint"`
	} `json:"hidden_groups"`
	PendingSync bool `json:"pending_sync"`
}

type managedListGroup struct {
	Endpoint   string   `json:"endpoint"`
	Suffix     string   `json:"suffix"`
	Hits       []string `json:"hits"`
	ModelCount int      `json:"model_count"`
	Pending    bool     `json:"pending"`
}

func listManaged(t *testing.T, r *gin.Engine, rowID string) []managedListRow {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/agent-config-files/"+rowID+"/managed-providers", nil))
	if w.Code != 200 {
		t.Fatalf("list: %d %s", w.Code, w.Body.String())
	}
	var payload struct {
		Data []managedListRow `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode list: %v\n%s", err, w.Body.String())
	}
	return payload.Data
}

func oneManagedRow(t *testing.T, r *gin.Engine, rowID string) managedListRow {
	t.Helper()
	rows := listManaged(t, r, rowID)
	if len(rows) != 1 {
		t.Fatalf("want exactly one managed provider, got %d: %+v", len(rows), rows)
	}
	return rows[0]
}

// TestManagedProviderEndpointDriftKeepsGroup 复现线上问题：供应商的模型端点
// 从 /chat/completions 改成 /v1/chat/completions 后，托管行只有一条分组、且
// 该分组没记自己的 provider_ids（老记录），此前列表会把它判成 no members →
// hidden → 整行不渲染（用户以为「托管供应商不见了」）。修复后：分组仍在，
// 端点为生成时实际使用的那个（跟随供应商声明），hidden 为空。
func TestManagedProviderEndpointDriftKeepsGroup(t *testing.T) {
	db := seedManagedDB(t)
	r := newRouterForManaged(db)

	var p1 model.Provider
	if err := db.First(&p1, "name = ?", "HAPIY-A").Error; err != nil {
		t.Fatal(err)
	}
	// 老记录：分组 endpoint 是旧的 /chat/completions，供应商现在声明 /v1/chat/completions。
	body := `{"name":"HAPIY","provider_ids":` + idsJSON([]string{p1.ID}) + `,"api_key":"sk-token-1","groups":[{"endpoint":"/chat/completions","suffix":"-C","model_sources":{}}]}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/agent-config-files/"+fileID(db)+"/managed-providers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}

	row := oneManagedRow(t, r, fileID(db))
	if len(row.HiddenGroups) != 0 {
		t.Fatalf("端点不一致不该判成隐藏分组: %+v", row.HiddenGroups)
	}
	if len(row.Groups) != 1 {
		t.Fatalf("分组必须仍可见（这正是「托管供应商消失」的修复点）: %+v", row)
	}
	if row.Groups[0].Endpoint != "/v1/chat/completions" {
		t.Fatalf("分组端点必须跟随供应商声明: got %q", row.Groups[0].Endpoint)
	}

	// 同步：文件按新端点生成，DB 分组端点写回，列表收敛。
	if w := managedCallForTest(t, r, db, "POST", managedProviderID(db)+"/sync", ""); w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	var m model.ManagedAgentProvider
	if err := db.First(&m).Error; err != nil {
		t.Fatal(err)
	}
	groups, err := m.GetGroups()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Endpoint != "/v1/chat/completions" {
		t.Fatalf("同步后必须把生效端点写回 DB: %+v", groups)
	}
}

// TestManagedProviderAllMembersGoneStillHidden 保证修复没有把「真的没了」也
// 藏起来：记录级供应商全被删除时，分组仍进 hidden_groups。
func TestManagedProviderAllMembersGoneStillHidden(t *testing.T) {
	db := seedManagedDB(t)
	r := newRouterForManaged(db)
	var p1 model.Provider
	if err := db.First(&p1, "name = ?", "HAPIY-A").Error; err != nil {
		t.Fatal(err)
	}
	body := `{"name":"HAPIY","provider_ids":` + idsJSON([]string{p1.ID}) + `,"api_key":"sk-token-1","groups":[{"endpoint":"/v1/chat/completions","suffix":"-C","model_sources":{}}]}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/agent-config-files/"+fileID(db)+"/managed-providers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if err := db.Delete(&model.Provider{}, "id = ?", p1.ID).Error; err != nil {
		t.Fatal(err)
	}

	row := oneManagedRow(t, r, fileID(db))
	if len(row.Groups) != 0 || len(row.HiddenGroups) != 1 {
		t.Fatalf("供应商全删后分组必须进 hidden_groups: %+v", row)
	}
}

// TestManagedFlatEndpointDriftKeepsGroup 是 WorkBuddy（平铺结构，规则没有
// protocol 兜底）的真实场景：供应商端点改了，托管条目必须仍在、URL 用新端点。
func TestManagedFlatEndpointDriftKeepsGroup(t *testing.T) {
	user := `[{"id":"mine","vendor":"Custom","url":"https://mine.example.com/v1/chat/completions","apiKey":"sk-mine"}]`
	db, rowID, path, pid := seedFlatManagedDB(t, user)
	r := newFlatManagedRouter(db)

	// 老记录：分组 endpoint /chat/completions ≠ 供应商声明的 /v1/chat/completions。
	body := `{"name":"hapiying","base_url":"https://gw.example.com","api_key":"sk-token-1","provider_ids":` +
		idsJSON([]string{pid}) + `,"groups":[{"endpoint":"/chat/completions","suffix":"-C"}]}`
	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}

	row := oneManagedRow(t, r, rowID)
	if len(row.HiddenGroups) != 0 || len(row.Groups) != 1 {
		t.Fatalf("平铺行也必须仍可见: %+v", row)
	}
	if row.Groups[0].Endpoint != "/v1/chat/completions" {
		t.Fatalf("平铺分组端点必须跟随供应商声明: got %q", row.Groups[0].Endpoint)
	}

	mid := managedProviderID(db)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	entries := flatManagedEntries(t, path)
	for _, id := range []string{"gpt-x", "gpt-y"} {
		e := entries[id]
		if e == nil {
			t.Fatalf("托管条目 %s 仍在: %v", id, entries)
		}
		if got, _ := e["url"].(string); got != expectedManagedURL(t, db, "https://gw.example.com", "/v1/chat/completions") {
			t.Fatalf("条目 %s 的 url 必须用供应商声明的端点: %v", id, got)
		}
	}
	// 同步后收敛：pending_sync=false，且端点已写回 DB。
	if rowAfter := oneManagedRow(t, r, rowID); rowAfter.PendingSync {
		t.Fatalf("同步后必须收敛:\n%s", mustReadFile(t, path))
	}
	var m model.ManagedAgentProvider
	if err := db.First(&m).Error; err != nil {
		t.Fatal(err)
	}
	groups, err := m.GetGroups()
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 1 || groups[0].Endpoint != "/v1/chat/completions" {
		t.Fatalf("同步后必须把生效端点写回 DB: %+v", groups)
	}
}

func mustReadFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
