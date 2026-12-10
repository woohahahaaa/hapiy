package handler

// 托管标记（`_host_<shortid>_`）：生成的 URL 里带一段记录级标记，配置文件里
// 的托管块 / 条目因此自带归属 —— 改名、抹掉历史块名之后也认得回来；标记对应
// 不到任何托管行时就是删行留下的孤儿，下次同步顺手清掉。

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/hapiy/hapiy/internal/model"
	"github.com/tidwall/gjson"
)

// providerBlockNames lists the file's provider block names in file order.
func providerBlockNames(t *testing.T, content string) []string {
	t.Helper()
	var out []string
	gjson.Parse(content).Get("provider").ForEach(func(key, _ gjson.Result) bool {
		out = append(out, key.String())
		return true
	})
	return out
}

// flatEntryOrder lists the root array's entry ids in order.
func flatEntryOrder(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var root []map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("文件必须是裸数组: %v\n%s", err, raw)
	}
	out := make([]string, 0, len(root))
	for _, e := range root {
		id, _ := e["id"].(string)
		out = append(out, id)
	}
	return out
}

// TestManagedProviderBlockCarriesHostMark: 块里写进记录级 host 标记；改名并抹掉
// 历史块名后，下一次同步仍能按标记认回旧块（不会新旧两块并存）。
func TestManagedProviderBlockCarriesHostMark(t *testing.T) {
	db := seedManagedDB(t)
	r := newRouterForManaged(db)
	var p1 model.Provider
	if err := db.First(&p1, "name = ?", "HAPIY-A").Error; err != nil {
		t.Fatal(err)
	}
	body := managedBodyForTest([]string{p1.ID}, "HAPIY", `[{"endpoint":"/v1/chat/completions","suffix":"_c","model_sources":{}}]`)
	if w := managedCallForTest(t, r, db, "POST", "", body); w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	mid := managedProviderID(db)
	if w := managedCallForTest(t, r, db, "POST", mid+"/sync", ""); w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	mark := model.ManagedHostMark(mid)
	if content := managedFileContentForTest(t, db); !strings.Contains(content, mark) {
		t.Fatalf("生成的块必须带 host 标记 %s:\n%s", mark, content)
	}

	// 改名 + 抹掉历史块名：块名形态与历史都对不上，只剩标记能认领。
	var m model.ManagedAgentProvider
	if err := db.First(&m).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&m).Updates(map[string]any{"name": "renamed", "synced_blocks": "[]"}).Error; err != nil {
		t.Fatal(err)
	}
	if w := managedCallForTest(t, r, db, "POST", mid+"/sync", ""); w.Code != 200 {
		t.Fatalf("re-sync: %d %s", w.Code, w.Body.String())
	}
	names := providerBlockNames(t, managedFileContentForTest(t, db))
	if len(names) != 1 || names[0] != "renamed_c" {
		t.Fatalf("改名后必须按标记认回旧块并改名，不能两块并存: %v", names)
	}
}

// TestManagedProviderOrphanBlockByMarkIsCleaned: 文件里带着标记、但标记对应的
// 托管行已经不在了的块（删行时文件不可达等情况下留下的），下次同步清掉。
func TestManagedProviderOrphanBlockByMarkIsCleaned(t *testing.T) {
	db := seedManagedDB(t)
	r := newRouterForManaged(db)
	var f model.AgentConfigFile
	if err := db.First(&f).Error; err != nil {
		t.Fatal(err)
	}
	orphan := `{"provider":{"dead_c":{"options":{"baseURL":"https://gw.example.com/_host_deadbeef_/v1/chat/completions"}}}}`
	if err := writeTempFile(f.Path, orphan); err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&f).Update("content", orphan).Error; err != nil {
		t.Fatal(err)
	}

	var p1 model.Provider
	if err := db.First(&p1, "name = ?", "HAPIY-A").Error; err != nil {
		t.Fatal(err)
	}
	body := managedBodyForTest([]string{p1.ID}, "HAPIY", `[{"endpoint":"/v1/chat/completions","suffix":"_c","model_sources":{}}]`)
	if w := managedCallForTest(t, r, db, "POST", "", body); w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body.String())
	}
	if w := managedCallForTest(t, r, db, "POST", managedProviderID(db)+"/sync", ""); w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	names := providerBlockNames(t, managedFileContentForTest(t, db))
	if len(names) != 1 || names[0] != "HAPIY_c" {
		t.Fatalf("孤儿块必须被清掉: %v", names)
	}
}

// TestManagedFlatEntriesCarryHostMarkAndSurviveRename: 平铺条目带 host 标记；
// 改名 + 抹掉历史块名后仍按标记认回（不重复生成）。
func TestManagedFlatEntriesCarryHostMarkAndSurviveRename(t *testing.T) {
	user := `[{"id":"mine","vendor":"Custom","url":"https://mine.example.com/v1/chat/completions"}]`
	db, rowID, path, pid := seedFlatManagedDB(t, user)
	r := newFlatManagedRouter(db)
	createFlatManaged(t, r, rowID, pid)
	mid := managedProviderID(db)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	mark := model.ManagedHostMark(mid)
	if got, _ := flatManagedEntries(t, path)["gpt-x"]["url"].(string); !strings.Contains(got, mark) {
		t.Fatalf("条目 url 必须带 host 标记 %s: %v", mark, got)
	}

	var m model.ManagedAgentProvider
	if err := db.First(&m).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&m).Updates(map[string]any{"name": "renamed", "synced_blocks": "[]"}).Error; err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("re-sync: %d %s", w.Code, w.Body.String())
	}
	entries := flatManagedEntries(t, path)
	if len(entries) != 3 {
		t.Fatalf("改名后必须按标记认回旧条目，不能重复生成: %v", entries)
	}
	if got, _ := entries["gpt-x"]["vendor"].(string); got != "renamed-C" {
		t.Fatalf("认回后标记必须收敛到新块名: %v", got)
	}
}

// TestManagedFlatOrphanEntryByMarkIsCleaned: 标记已不属于任何托管行的条目
// （删行残留）必须清掉，用户条目留着。
func TestManagedFlatOrphanEntryByMarkIsCleaned(t *testing.T) {
	orphan := `[{"id":"orphan","vendor":"Custom","url":"https://gw.example.com/_host_deadbeef_/v1/chat/completions"},{"id":"mine","vendor":"Custom","url":"https://mine.example.com"}]`
	db, rowID, path, pid := seedFlatManagedDB(t, orphan)
	r := newFlatManagedRouter(db)
	createFlatManaged(t, r, rowID, pid)
	mid := managedProviderID(db)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	entries := flatManagedEntries(t, path)
	if entries["orphan"] != nil {
		t.Fatalf("孤儿条目必须清掉: %v", entries)
	}
	if entries["mine"] == nil || entries["gpt-x"] == nil || entries["gpt-y"] == nil {
		t.Fatalf("用户条目与托管条目都必须留着: %v", entries)
	}
}

// TestManagedFlatRewriteKeepsEntryPosition: 托管条目夹在用户条目中间时，重新
// 同步把生成条目写回原位（相对位置不变），而不是挪到文件末尾。
func TestManagedFlatRewriteKeepsEntryPosition(t *testing.T) {
	seeded := `[` +
		`{"id":"head","vendor":"Custom","url":"https://head.example.com"},` +
		`{"id":"gpt-x","vendor":"hapiying-C","url":"https://old.example.com/stale"},` +
		`{"id":"tail","vendor":"Custom","url":"https://tail.example.com"}]`
	db, rowID, path, pid := seedFlatManagedDB(t, seeded)
	r := newFlatManagedRouter(db)
	createFlatManaged(t, r, rowID, pid)
	mid := managedProviderID(db)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/agent-config-files/"+rowID+"/managed-providers/"+mid+"/sync", nil))
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body.String())
	}
	got := flatEntryOrder(t, path)
	want := []string{"head", "gpt-x", "gpt-y", "tail"}
	if len(got) != len(want) {
		t.Fatalf("条目顺序变了: got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("托管条目必须写回原位: got %v want %v", got, want)
		}
	}
}
