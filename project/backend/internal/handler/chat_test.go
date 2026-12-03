package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/chatproto"
	"github.com/hapiy/hapiy/internal/middleware"
	"github.com/hapiy/hapiy/internal/model"
	"github.com/hapiy/hapiy/internal/relay"
	"github.com/hapiy/hapiy/internal/service"
	"github.com/hapiy/hapiy/internal/topology"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// nonSystemMessages drops the identity prompt so tests can assert the
// conversation itself.
func nonSystemMessages(messages []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, message := range messages {
		if message["role"] == "system" {
			continue
		}
		out = append(out, message)
	}
	return out
}

func newChatTestDB(t *testing.T) *gorm.DB {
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

// newChatRouter registers the console routes plus a real relay ingress. The
// assistant POSTs back to that ingress, so the tests exercise the same token
// auth, dispatch, failover and logging an external client hits.
func newChatRouter(t *testing.T, db *gorm.DB, engine *relay.Engine, user string) *gin.Engine {
	t.Helper()
	gateway := newChatTestGateway(t, db, engine)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", user)
		c.Next()
	})
	r.GET("/chat/models", ChatModels(db, engine))
	r.GET("/chat/model-usage", ChatModelUsage(db))
	r.GET("/chat/threads", ListChatThreads(db))
	r.POST("/chat/threads", CreateChatThread(db))
	r.PATCH("/chat/threads/:id", UpdateChatThread(db))
	r.DELETE("/chat/threads/:id", DeleteChatThread(db))
	r.GET("/chat/threads/:id/messages", ListChatMessages(db))
	r.POST("/chat/threads/:id/messages", SendChatMessage(db, engine, gateway))
	return r
}

// newChatTestGateway mirrors the production /proxy/__<source> ingress on a
// real loopback listener.
func newChatTestGateway(t *testing.T, db *gorm.DB, engine *relay.Engine) string {
	t.Helper()
	gin.SetMode(gin.TestMode)
	gw := gin.New()
	proxy := gw.Group("/proxy/__:source")
	proxy.Use(func(c *gin.Context) {
		src := c.Param("source")
		service.SetSourceMark(c, "__"+src)
		rest := c.Request.URL.Path[len("/proxy/__"+src):]
		if rest == "" || rest[0] != '/' {
			rest = "/" + rest
		}
		c.Request.URL.Path = rest
		c.Next()
	})
	proxy.Use(middleware.TokenAuth(db))
	proxy.POST("/:endpoint", Relay(db, engine))
	proxy.POST("/:endpoint/*rest", Relay(db, engine))
	server := httptest.NewServer(gw)
	t.Cleanup(server.Close)
	return server.URL
}

func doJSON(t *testing.T, r http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	return rec
}

func upstreamProvider(t *testing.T, db *gorm.DB, id, name, baseURL string, status, workflow bool) {
	t.Helper()
	provider := model.Provider{
		ID:              id,
		Name:            name,
		Status:          status,
		WorkflowEnabled: workflow,
		BaseURLs:        `["` + baseURL + `"]`,
		Keys:            `["sk-test"]`,
		Endpoints:       `[{"pathSuffix":"/chat/completions"}]`,
		Models:          `[{"model":"test-model","endpoints":["/chat/completions"]}]`,
	}
	if err := db.Create(&provider).Error; err != nil {
		t.Fatal(err)
	}
	// Status/WorkflowEnabled carry `default:true`, so GORM substitutes the
	// default for a false zero value on create.
	if err := db.Model(&model.Provider{}).Where("id = ?", id).
		Updates(map[string]any{"status": status, "workflow_enabled": workflow}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestChatModelsListsEnabledProviders(t *testing.T) {
	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", "http://127.0.0.1:1", true, true)
	upstreamProvider(t, db, "p2", "Beta", "http://127.0.0.1:1", true, false)
	upstreamProvider(t, db, "p3", "Off", "http://127.0.0.1:1", false, true)

	rec := doJSON(t, newChatRouter(t, db, relay.NewEngine(db), "alice"), http.MethodGet, "/chat/models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []chatModelOption `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 1 || payload.Data[0].Model != "test-model" {
		t.Fatalf("unexpected models: %+v", payload.Data)
	}
	providers := payload.Data[0].Providers
	if len(providers) != 2 {
		t.Fatalf("disabled providers must be excluded, got %+v", providers)
	}
	if providers[0].Name != "Alpha" || providers[1].Name != "Beta" {
		t.Fatalf("providers must be sorted by name: %+v", providers)
	}
}

func TestChatModelsFollowsTheTopology(t *testing.T) {
	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", "http://127.0.0.1:1", true, true)
	upstreamProvider(t, db, "p2", "Beta", "http://127.0.0.1:1", true, true)

	tp := &topology.Topology{
		Nodes: []topology.FlatNode{
			{ID: "entry-1", Kind: topology.KindRequestEntry, Name: "入口", Enabled: true, Weight: 1},
			{ID: "pslot-1", Kind: topology.KindSlot, SlotType: "provider", Enabled: true},
			{ID: "prov-1", Kind: topology.KindProvider, Name: "Alpha", ProviderID: "p1", Enabled: true},
		},
		Wires: []topology.Wire{
			{Source: "entry-1", Target: "pslot-1"},
			{Source: "pslot-1", Target: "prov-1"},
		},
	}
	if err := topology.NewStore(db).Save(tp); err != nil {
		t.Fatal(err)
	}
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}

	rec := doJSON(t, newChatRouter(t, db, engine, "alice"), http.MethodGet, "/chat/models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []chatModelOption `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 1 {
		t.Fatalf("unexpected models: %+v", payload.Data)
	}
	providers := payload.Data[0].Providers
	if len(providers) != 1 || providers[0].Name != "Alpha" {
		t.Fatalf("only the wired provider may be offered, got %+v", providers)
	}

	// Switch the provider card off in the topology: it must drop out of the
	// picker even though the provider record is still enabled.
	tp.Nodes[2].Enabled = false
	if err := topology.NewStore(db).Save(tp); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, newChatRouter(t, db, engine, "alice"), http.MethodGet, "/chat/models", "")
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 0 {
		t.Fatalf("a switched-off card must not offer models: %+v", payload.Data)
	}
}

func TestChatThreadsAreScopedToTheAccount(t *testing.T) {
	db := newChatTestDB(t)
	engine := relay.NewEngine(db)
	alice := newChatRouter(t, db, engine, "alice")
	bob := newChatRouter(t, db, engine, "bob")

	rec := doJSON(t, alice, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	if rec := doJSON(t, bob, http.MethodGet, "/chat/threads/"+created.Data.ID+"/messages", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("another account must not read the thread, got %d", rec.Code)
	}
	if rec := doJSON(t, bob, http.MethodDelete, "/chat/threads/"+created.Data.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("another account must not delete the thread, got %d", rec.Code)
	}

	rec = doJSON(t, alice, http.MethodGet, "/chat/threads", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), created.Data.ID) {
		t.Fatalf("owner must see the thread: %d %s", rec.Code, rec.Body.String())
	}
}

func TestChatModelUsageRanksRecentRequestsOnly(t *testing.T) {
	db := newChatTestDB(t)
	router := newChatRouter(t, db, relay.NewEngine(db), "alice")

	now := time.Now()
	rows := []model.Log{
		{ID: "l1", ModelName: "model-a", CreatedAt: now.Add(-1 * time.Hour)},
		{ID: "l2", ModelName: "model-a", CreatedAt: now.Add(-2 * time.Hour)},
		{ID: "l3", ModelName: "model-b", CreatedAt: now.Add(-3 * time.Hour)},
		// Older than the two-day window: must not influence the ranking.
		{ID: "l4", ModelName: "model-c", CreatedAt: now.Add(-72 * time.Hour)},
		// Event rows carry no model name and must not show up at all.
		{ID: "l5", ModelName: "", CreatedAt: now},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}

	rec := doJSON(t, router, http.MethodGet, "/chat/model-usage", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("model usage status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []struct {
			Model string `json:"model"`
			Count int64  `json:"count"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 2 {
		t.Fatalf("usage rows=%+v, want only the two recent models", payload.Data)
	}
	if payload.Data[0].Model != "model-a" || payload.Data[0].Count != 2 {
		t.Fatalf("most used row = %+v, want model-a twice", payload.Data[0])
	}
	if payload.Data[1].Model != "model-b" || payload.Data[1].Count != 1 {
		t.Fatalf("second row = %+v, want model-b once", payload.Data[1])
	}
}

func TestSendChatMessageRunsThroughAutoDispatch(t *testing.T) {
	var seenModel string
	var seenSession string
	var seenMessages []map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Errorf("unexpected upstream path %s", r.URL.Path)
		}
		seenSession = r.Header.Get("X-Session-Id")
		var body struct {
			Model    string           `json:"model"`
			Messages []map[string]any `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel = body.Model
		seenMessages = body.Messages
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"来自上游的回复"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	// Create the thread, then send the first message.
	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"你好","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenModel != "test-model" {
		t.Fatalf("upstream saw model %q", seenModel)
	}
	if seenSession != created.Data.ID {
		t.Fatalf("session header = %q, want thread id %q", seenSession, created.Data.ID)
	}
	if len(seenMessages) < 1 || seenMessages[0]["role"] != "system" {
		t.Fatalf("identity prompt missing: %+v", seenMessages)
	}
	if identity, _ := seenMessages[0]["content"].(string); !strings.Contains(identity, "hapiy") {
		t.Fatalf("unexpected identity prompt: %q", identity)
	}
	if turns := nonSystemMessages(seenMessages); len(turns) != 1 || turns[0]["content"] != "你好" {
		t.Fatalf("unexpected messages sent upstream: %+v", seenMessages)
	}

	// The console assistant authenticates with an in-process secret, so a
	// turn must never leave a user-manageable token row behind.
	var tokenCount int64
	if err := db.Model(&model.Token{}).Count(&tokenCount).Error; err != nil {
		t.Fatal(err)
	}
	if tokenCount != 0 {
		t.Fatalf("assistant turn created %d token row(s), want 0", tokenCount)
	}

	var payload struct {
		Data struct {
			Thread           model.ChatThread  `json:"thread"`
			UserMessage      model.ChatMessage `json:"user_message"`
			AssistantMessage model.ChatMessage `json:"assistant_message"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.AssistantMessage.Content != "来自上游的回复" {
		t.Fatalf("assistant content = %q", payload.Data.AssistantMessage.Content)
	}
	// The gateway picks (and may fail over to) the provider, so the console
	// message no longer names one; 使用记录 carries the served provider.
	if payload.Data.AssistantMessage.ProviderName != "" {
		t.Fatalf("provider name = %q", payload.Data.AssistantMessage.ProviderName)
	}
	if payload.Data.Thread.Title != "你好" {
		t.Fatalf("thread title = %q", payload.Data.Thread.Title)
	}

	// The second turn must carry the persisted history upstream.
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"继续","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("second send status=%d body=%s", rec.Code, rec.Body.String())
	}
	turns := nonSystemMessages(seenMessages)
	if len(turns) != 3 {
		t.Fatalf("history not sent: %+v", seenMessages)
	}
	if turns[0]["role"] != "user" || turns[1]["role"] != "assistant" || turns[2]["content"] != "继续" {
		t.Fatalf("unexpected history: %+v", seenMessages)
	}

	var stored []model.ChatMessage
	if err := db.Where("thread_id = ?", created.Data.ID).Order("created_at asc").Find(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if len(stored) != 4 {
		t.Fatalf("expected 4 persisted messages, got %d", len(stored))
	}
}

func TestSendChatMessageForwardsReasoningEffort(t *testing.T) {
	var seenEffort string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			// OpenAI-compatible chat completions carries the level in the flat
			// reasoning_effort field.
			ReasoningEffort string `json:"reasoning_effort"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenEffort = body.ReasoningEffort
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"深入分析","model":"test-model","provider_id":"","reasoning_effort":"high"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenEffort != "high" {
		t.Fatalf("upstream reasoning.effort = %q, want high", seenEffort)
	}

	// The default level must not send the field at all.
	seenEffort = "unset"
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"普通问题","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenEffort != "" {
		t.Fatalf("default level must omit reasoning.effort, got %q", seenEffort)
	}
}

func TestSendChatMessageRejectsUnknownReasoningEffort(t *testing.T) {
	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", "http://127.0.0.1:1", true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"你好","model":"test-model","provider_id":"","reasoning_effort":"bogus"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "CHAT_REASONING_INVALID") {
		t.Fatalf("body = %s", rec.Body.String())
	}
}

// 指定供应商 is gone: a provider_id on the request or thread is ignored and the
// gateway routes by topology. A provider outside the topology must therefore
// not serve the turn even when it was pinned before the switch.
func TestSendChatMessageIgnoresPinnedProvider(t *testing.T) {
	var served bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = true
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"fixed ok"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	// workflow_enabled=false: the provider is not wired into the topology, so
	// ordinary clients cannot reach it and the console must not either.
	upstreamProvider(t, db, "fixed", "Fixed", upstream.URL, true, false)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model","provider_id":"fixed"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"hi","model":"test-model","provider_id":"fixed"}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("pinned provider outside the topology must not serve, got %d %s", rec.Code, rec.Body.String())
	}
	if served {
		t.Fatal("the pinned provider was called even though it is not in the topology")
	}
}

func TestSendChatMessageRejectsADisabledProvider(t *testing.T) {
	db := newChatTestDB(t)
	upstreamProvider(t, db, "off", "Off", "http://127.0.0.1:1", false, true)
	engine := relay.NewEngine(db)
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"hi","model":"test-model","provider_id":"off"}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("disabled provider must be rejected, got %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "test-model") {
		t.Fatalf("error should name the model, body=%s", rec.Body.String())
	}
}

func TestSendChatMessageRunsMCPToolCalls(t *testing.T) {
	var (
		requests int
		second   []map[string]any
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body struct {
			Messages []map[string]any `json:"messages"`
			Tools    []map[string]any `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if requests == 1 && len(body.Tools) == 0 {
			t.Errorf("first request must carry MCP tools")
		}
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"list_providers","arguments":"{}"}}]}}]}`))
			return
		}
		second = body.Messages
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"网关里现在没有供应商。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"现在有哪些供应商？","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if requests != 2 {
		t.Fatalf("expected a second upstream call after the tool result, got %d", requests)
	}
	toolSeen := false
	for _, message := range second {
		if message["role"] != "tool" {
			continue
		}
		toolSeen = true
		if message["tool_call_id"] != "call_1" {
			t.Fatalf("tool_call_id = %v", message["tool_call_id"])
		}
		content, _ := message["content"].(string)
		if !strings.Contains(content, "providers") {
			t.Fatalf("tool result not forwarded: %q", content)
		}
	}
	if !toolSeen {
		t.Fatalf("the tool result was not appended to the conversation: %+v", second)
	}
	if !strings.Contains(rec.Body.String(), "现在没有供应商") {
		t.Fatalf("unexpected final reply: %s", rec.Body.String())
	}
}

func TestSendChatMessageChatModeIsReadOnly(t *testing.T) {
	var (
		requests int
		second   []map[string]any
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body struct {
			Messages []map[string]any `json:"messages"`
			Tools    []map[string]any `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			names := make([]string, 0, len(body.Tools))
			for _, tool := range body.Tools {
				fn, _ := tool["function"].(map[string]any)
				name, _ := fn["name"].(string)
				names = append(names, name)
				if strings.HasPrefix(name, "ui_") || name == "create_provider" || name == "delete_provider" {
					t.Errorf("chat mode must not advertise a write tool, got %q", name)
				}
			}
			if !containsString(names, "list_providers") {
				t.Errorf("chat mode lost the read tools: %v", names)
			}
			// Hallucinate a write the model was never offered.
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"ui_create_provider","arguments":"{\"name\":\"x\"}"}}]}}]}`))
			return
		}
		second = body.Messages
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"聊天模式不能改配置，请切到执行模式。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"帮我建一个供应商","model":"test-model","mode":"chat"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	refused := false
	for _, message := range second {
		if message["role"] != "tool" {
			continue
		}
		content, _ := message["content"].(string)
		if strings.Contains(content, "聊天模式") {
			refused = true
		}
	}
	if !refused {
		t.Fatalf("a write tool call in chat mode must be refused, got %+v", second)
	}
	if len(second) == 0 {
		t.Fatalf("expected a second upstream call after the refused tool call")
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestSendChatMessageQueuesUIActions(t *testing.T) {
	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			var body struct {
				Tools []map[string]any `json:"tools"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			foundUI := false
			for _, tool := range body.Tools {
				fn, _ := tool["function"].(map[string]any)
				if fn != nil && fn["name"] == "ui_open_provider_dialog" {
					foundUI = true
				}
			}
			if !foundUI {
				t.Errorf("ui_open_provider_dialog missing from tools")
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"ui_1","type":"function","function":{"name":"ui_open_provider_dialog","arguments":"{\"provider_name\":\"Backup-GPT\"}"}}]}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"已经打开供应商编辑弹窗，改完点保存。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"帮我改一下 Backup-GPT","model":"test-model","provider_id":"","page_context":"/logs"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data struct {
			UIActions []struct {
				Type    string         `json:"type"`
				Payload map[string]any `json:"payload"`
			} `json:"ui_actions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data.UIActions) != 1 {
		t.Fatalf("expected one UI action, got %+v", payload.Data.UIActions)
	}
	action := payload.Data.UIActions[0]
	if action.Type != "open_provider_dialog" || action.Payload["provider_name"] != "Backup-GPT" {
		t.Fatalf("unexpected action: %+v", action)
	}
}

// The agent cannot create a provider on its own (no write tool by design), so
// it must be able to open the create dialog with the name already filled in.
func TestSendChatMessageQueuesCreateProviderDraft(t *testing.T) {
	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			var body struct {
				Tools []map[string]any `json:"tools"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			found := false
			for _, tool := range body.Tools {
				fn, _ := tool["function"].(map[string]any)
				if fn != nil && fn["name"] == "ui_create_provider_dialog" {
					found = true
				}
			}
			if !found {
				t.Errorf("ui_create_provider_dialog missing from tools")
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"ui_1","type":"function","function":{"name":"ui_create_provider_dialog","arguments":"{\"name\":\"test\"}"}}]}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"已经打开新建供应商弹窗，名称填好了 test，确认后点保存。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")
	threadID := createChatTestThread(t, router)

	rec := doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"帮我建一个叫 test 的供应商，其他留空","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data struct {
			UIActions []struct {
				Type    string         `json:"type"`
				Payload map[string]any `json:"payload"`
			} `json:"ui_actions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data.UIActions) != 1 {
		t.Fatalf("expected one UI action, got %+v", payload.Data.UIActions)
	}
	action := payload.Data.UIActions[0]
	if action.Type != "create_provider_dialog" || action.Payload["name"] != "test" {
		t.Fatalf("unexpected action: %+v", action)
	}
}

// A provider write is not executed by the backend for the console agent: the
// tool call becomes a ui_ action, the console walks the user path and reports
// back, and only then does the tool return to the model.
func TestSendChatMessageRunsProviderWritesThroughTheConsole(t *testing.T) {
	var (
		requests  int
		sawUI     bool
		sawDirect bool
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			var body struct {
				Tools []map[string]any `json:"tools"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, tool := range body.Tools {
				fn, _ := tool["function"].(map[string]any)
				switch fn["name"] {
				case "ui_create_provider":
					sawUI = true
				case "create_provider":
					sawDirect = true
				}
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_1","type":"function","function":{"name":"ui_create_provider","arguments":"{\"name\":\"agent-test\"}"}}]}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"控制台已经完成创建。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")
	router.POST("/chat/ui-actions/:id/result", CompleteChatUIAction())
	threadID := createChatTestThread(t, router)

	events, cancel := dashboardEventsHub.subscribe()
	defer cancel()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
			`{"content":"帮我建一个叫 agent-test 的供应商","model":"test-model","provider_id":""}`)
	}()

	var event hubEvent
	deadline := time.After(3 * time.Second)
	for event.event != "chat_ui_action" {
		select {
		case event = <-events:
		case <-deadline:
			t.Fatal("no chat_ui_action event was published")
		}
	}
	if event.event != "chat_ui_action" {
		t.Fatalf("event type = %q", event.event)
	}
	var frame struct {
		ThreadID string `json:"thread_id"`
		Action   struct {
			ID      string         `json:"id"`
			Type    string         `json:"type"`
			Payload map[string]any `json:"payload"`
		} `json:"action"`
	}
	if err := json.Unmarshal([]byte(event.data), &frame); err != nil {
		t.Fatal(err)
	}
	if frame.ThreadID != threadID || frame.Action.Type != "create_provider" || frame.Action.ID == "" {
		t.Fatalf("unexpected action frame: %+v", frame)
	}
	if frame.Action.Payload["request_id"] != frame.Action.ID {
		t.Fatalf("request_id must carry the action id: %+v", frame.Action.Payload)
	}

	// The backend must not have written anything yet: the console owns the
	// operation until it reports back.
	var count int64
	if err := db.Model(&model.Provider{}).Where("name = ?", "agent-test").Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("provider was created before the console confirmed")
	}

	rec := doJSON(t, router, http.MethodPost, "/chat/ui-actions/"+frame.Action.ID+"/result",
		`{"ok":true,"message":"界面已保存","data":{"provider_id":"p-new"}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("result status=%d body=%s", rec.Code, rec.Body.String())
	}

	select {
	case rec = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("chat request did not finish after the console result")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "控制台已经完成创建") {
		t.Fatalf("unexpected reply: %s", rec.Body.String())
	}
	if !sawUI || sawDirect {
		t.Fatalf("chat tools must expose ui_create_provider only (ui=%v direct=%v)", sawUI, sawDirect)
	}
}

func TestSendChatMessageDetectsBareChatPath(t *testing.T) {
	var seenPath string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"bare path ok"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	provider := model.Provider{
		ID:              "bare",
		Name:            "Bare",
		Status:          true,
		WorkflowEnabled: true,
		BaseURLs:        `["` + upstream.URL + `/v1"]`,
		Keys:            `["sk-test"]`,
		Endpoints:       `[]`,
		Models:          `[{"model":"test-model","endpoints":["/chat/completions"]}]`,
	}
	if err := db.Create(&provider).Error; err != nil {
		t.Fatal(err)
	}
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"hi","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenPath != "/v1/chat/completions" {
		t.Fatalf("upstream path = %q (base /v1 + declared /chat/completions)", seenPath)
	}
	if !strings.Contains(rec.Body.String(), "bare path ok") {
		t.Fatalf("unexpected body: %s", rec.Body.String())
	}
}

// The console speaks one fixed ingress path. A model that only declares the
// Responses endpoint is invisible to it (and to any chat-completions client),
// so the picker must not offer it and a send must fail, not silently switch
// protocols behind the gateway's back.
func TestChatModelsHidesNonChatCompletionsModels(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"r1","object":"response","created_at":1,"model":"test-model","status":"completed","output":[{"type":"message","id":"m1","role":"assistant","status":"completed","content":[{"type":"output_text","text":"responses ok"}]}],"usage":{"input_tokens":1,"output_tokens":2,"total_tokens":3}}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	provider := model.Provider{
		ID:              "resp",
		Name:            "Responses",
		Status:          true,
		WorkflowEnabled: true,
		BaseURLs:        `["` + upstream.URL + `"]`,
		Keys:            `["sk-test"]`,
		Endpoints:       `[]`,
		Models:          `[{"model":"test-model","endpoints":["/v1/responses"]}]`,
	}
	if err := db.Create(&provider).Error; err != nil {
		t.Fatal(err)
	}
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodGet, "/chat/models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("models status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "test-model") {
		t.Fatalf("a Responses-only model must not be offered: %s", rec.Body.String())
	}

	rec = doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"hi","model":"test-model"}`)
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "test-model") {
		t.Fatalf("error should name the model, body=%s", rec.Body.String())
	}
}

func chatModelProviders(t *testing.T, db *gorm.DB) []chatProviderOption {
	t.Helper()
	rec := doJSON(t, newChatRouter(t, db, relay.NewEngine(db), "alice"), http.MethodGet, "/chat/models", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data []chatModelOption `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Data) != 1 {
		t.Fatalf("unexpected models: %+v", payload.Data)
	}
	return payload.Data[0].Providers
}

func TestChatModelsKeepsProviderAvailableWhileOneKeyWorks(t *testing.T) {
	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", "http://127.0.0.1:1", true, true)
	if err := db.Model(&model.Provider{}).Where("id = ?", "p1").
		Update("keys", `["sk-a","sk-b"]`).Error; err != nil {
		t.Fatal(err)
	}
	disable := func(dimension, value string) {
		t.Helper()
		if err := db.Create(&model.AutoDisableState{
			ProviderID: "p1", Dimension: dimension, Value: value, Disabled: true,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}

	disable(model.FailoverDimensionKey, "sk-a")
	providers := chatModelProviders(t, db)
	if len(providers) != 1 || providers[0].AutoDisabled {
		t.Fatalf("one disabled key must not disable the provider: %+v", providers)
	}
	if providers[0].DisabledKeys != 1 || providers[0].TotalKeys != 2 || providers[0].ProviderDisabled {
		t.Fatalf("disable counters must describe the partial state: %+v", providers[0])
	}

	disable(model.FailoverDimensionKey, "sk-b")
	providers = chatModelProviders(t, db)
	if len(providers) != 1 || !providers[0].AutoDisabled {
		t.Fatalf("every key disabled must disable the provider: %+v", providers)
	}
	if providers[0].DisabledKeys != 2 || providers[0].TotalKeys != 2 {
		t.Fatalf("disable counters must describe the full state: %+v", providers[0])
	}
}

func TestChatModelsKeepsProviderAvailableWhenOnlyKeysAreDisabled(t *testing.T) {
	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", "http://127.0.0.1:1", true, true)
	if err := db.Create(&model.AutoDisableState{
		ProviderID: "p1", Dimension: model.FailoverDimensionKey, Value: "sk-test", Disabled: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	providers := chatModelProviders(t, db)
	if len(providers) != 1 || !providers[0].AutoDisabled {
		t.Fatalf("a single-key provider with that key disabled is unavailable: %+v", providers)
	}
	if providers[0].DisabledKeys != 1 || providers[0].TotalKeys != 1 || providers[0].ProviderDisabled {
		t.Fatalf("unexpected counters: %+v", providers[0])
	}
}

// The gateway's dispatch skips auto-disabled keys, so the console inherits
// that behaviour instead of resolving a channel itself.
func TestSendChatMessageSkipsAutoDisabledKeys(t *testing.T) {
	var seenAuth string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	if err := db.Model(&model.Provider{}).Where("id = ?", "p1").
		Update("keys", `["sk-dead","sk-live"]`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.AutoDisableState{
		ProviderID: "p1", Dimension: model.FailoverDimensionKey, Value: "sk-dead", Disabled: true,
	}).Error; err != nil {
		t.Fatal(err)
	}
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages",
		`{"content":"hi","model":"test-model"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenAuth != "Bearer sk-live" {
		t.Fatalf("upstream key = %q, want the first enabled key", seenAuth)
	}
}

// A console turn is a free loop: it ends when the model stops calling tools,
// not after a fixed handful of steps. Eight tool rounds is well past the old
// six-step cap, which used to answer with 502.
func TestSendChatMessageLoopsUntilTheModelStopsCallingTools(t *testing.T) {
	const toolRounds = 8
	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests <= toolRounds {
			_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_%d","type":"function","function":{"name":"list_providers","arguments":"{}"}}]}}]}`, requests)
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"供应商已经看完了。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")
	threadID := createChatTestThread(t, router)

	rec := doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"把供应商都过一遍","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if requests != toolRounds+1 {
		t.Fatalf("upstream calls = %d, want %d", requests, toolRounds+1)
	}
	if !strings.Contains(rec.Body.String(), "供应商已经看完了") {
		t.Fatalf("final reply missing: %s", rec.Body.String())
	}
}

// When the runaway valve trips, the turn must still produce a text reply: a
// tools-disabled wrap-up call summarises what happened instead of a 502.
func TestSendChatMessageWrapsUpWhenTheToolStepValveTrips(t *testing.T) {
	previous := chatMaxToolSteps
	chatMaxToolSteps = 2
	t.Cleanup(func() { chatMaxToolSteps = previous })

	var (
		requests   int
		wrapUpSeen bool
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		var body struct {
			Messages []map[string]any `json:"messages"`
			Tools    []map[string]any `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		if len(body.Tools) == 0 {
			for _, message := range body.Messages {
				if content, ok := message["content"].(string); ok && strings.Contains(content, "不要再调用任何工具") {
					wrapUpSeen = true
				}
			}
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"前两步已经完成，剩下的请稍后继续。"}}]}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"call_%d","type":"function","function":{"name":"list_providers","arguments":"{}"}}]}}]}`, requests)
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")
	threadID := createChatTestThread(t, router)

	rec := doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"一直查下去","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !wrapUpSeen {
		t.Fatalf("the wrap-up request must carry the no-more-tools prompt")
	}
	if requests != 3 {
		t.Fatalf("upstream calls = %d, want 2 tool rounds + 1 wrap-up", requests)
	}
	if !strings.Contains(rec.Body.String(), "剩下的请稍后继续") {
		t.Fatalf("wrap-up reply missing: %s", rec.Body.String())
	}
}

func createChatTestThread(t *testing.T, router *gin.Engine) string {
	t.Helper()
	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"test-model"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("create thread status=%d body=%s", rec.Code, rec.Body.String())
	}
	var created struct {
		Data model.ChatThread `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	return created.Data.ID
}

func TestSendChatMessageDirectChannelSkipsTopology(t *testing.T) {
	var seenPath, seenAuth, seenModel string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		seenAuth = r.Header.Get("Authorization")
		var body struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenModel = body.Model
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"直连回复"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")

	var created struct {
		Data model.ChatThread `json:"data"`
	}
	rec := doJSON(t, router, http.MethodPost, "/chat/threads", `{"model":"manual-model"}`)
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	body := fmt.Sprintf(`{
		"content":"你好",
		"model":"manual-model",
		"provider_id":"",
		"direct":{
			"provider_name":"Manual",
			"base_url":%q,
			"endpoint":"/custom/chat/completions",
			"key":"manual-key",
			"model":"manual-model"
		}
	}`, upstream.URL)
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+created.Data.ID+"/messages", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if seenPath != "/custom/chat/completions" {
		t.Fatalf("direct endpoint = %q", seenPath)
	}
	if seenAuth != "Bearer manual-key" {
		t.Fatalf("direct key = %q", seenAuth)
	}
	if seenModel != "manual-model" {
		t.Fatalf("direct model = %q", seenModel)
	}

	var stored model.ChatThread
	if err := db.First(&stored, "id = ?", created.Data.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !stored.Direct || stored.DirectProvider != "Manual" || stored.DirectBaseURL != upstream.URL ||
		stored.DirectEndpoint != "/custom/chat/completions" || stored.DirectKey != "manual-key" {
		t.Fatalf("direct channel not persisted: %+v", stored)
	}
}

func TestChatLogEntryCarriesUpstreamChannel(t *testing.T) {
	db := newChatTestDB(t)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = httptest.NewRequest(http.MethodPost, "/chat/threads/x/messages", nil)
	c.Set("request_id", "req-1")

	provider := &model.Provider{Name: "Alpha"}
	start := time.Now().Add(-120 * time.Millisecond)
	entry := chatLogEntry(c, db, "alice", start, chatUpstream{
		provider: provider,
		baseURL:  "https://up.example/v1",
		key:      "sk-test",
		url:      "https://up.example/v1/chat/completions",
	}, "test-model", chatproto.Result{}, "failed", "This API key has expired")

	if entry.ProviderName != "Alpha" || entry.ProviderKey != "sk-test" ||
		entry.ProviderBaseURL != "https://up.example/v1" ||
		entry.UpstreamURL != "https://up.example/v1/chat/completions" {
		t.Fatalf("upstream channel missing from log: %+v", entry)
	}
	if entry.Status != "failed" || entry.ErrorMessage != "This API key has expired" {
		t.Fatalf("failure fields missing: %+v", entry)
	}

	// A turn that never reached upstream keeps those fields empty.
	early := chatLogEntry(c, db, "alice", start, chatUpstream{}, "test-model", chatproto.Result{}, "failed", "no route")
	if early.ProviderName != "" || early.ProviderKey != "" || early.ProviderBaseURL != "" || early.UpstreamURL != "" {
		t.Fatalf("early failure must not name a channel: %+v", early)
	}
}

func TestTruncateChatToolResultKeepsRunesWhole(t *testing.T) {
	payload := strings.Repeat("供", 40)
	got := truncateChatToolResult(payload, 10)
	if !utf8.ValidString(got) {
		t.Fatalf("truncation split a rune: %q", got)
	}
	if len(got) >= len(payload) {
		t.Fatalf("payload was not truncated: %q", got)
	}
	if !strings.HasSuffix(got, "已截断)") {
		t.Fatalf("truncation marker missing: %q", got)
	}
	if short := "abc"; truncateChatToolResult(short, 10) != short {
		t.Fatalf("short payload must pass through unchanged")
	}
}

// A turn's tool calls travel with the reply and are streamed while the turn
// still runs, so the console can draw a row per call instead of only showing
// the final text.
func TestSendChatMessageReportsToolSteps(t *testing.T) {
	var requests int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/json")
		if requests == 1 {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":null,"reasoning_content":"先看一眼供应商列表。","tool_calls":[{"id":"call_1","type":"function","function":{"name":"list_providers","arguments":"{\"include_disabled\":true}"}}]}}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"目前有 1 个供应商。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")
	threadID := createChatTestThread(t, router)

	events, cancel := dashboardEventsHub.subscribe()
	defer cancel()

	rec := doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"现在有哪些供应商？","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data struct {
			AssistantMessage model.ChatMessage `json:"assistant_message"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	var steps []chatStep
	if err := json.Unmarshal([]byte(payload.Data.AssistantMessage.Steps), &steps); err != nil {
		t.Fatalf("steps %q: %v", payload.Data.AssistantMessage.Steps, err)
	}
	if len(steps) != 2 {
		t.Fatalf("expected a thinking row and a tool row, got %+v", steps)
	}
	if steps[0].Name != "thinking" || steps[0].Result != "先看一眼供应商列表。" {
		t.Fatalf("thinking row is missing its reasoning: %+v", steps[0])
	}
	step := steps[1]
	if step.Name != "list_providers" || step.Status != "ok" {
		t.Fatalf("unexpected step: %+v", step)
	}
	if step.Title == "" || step.Detail != "include_disabled=true" {
		t.Fatalf("step is missing its label or digest: %+v", step)
	}
	if step.Result == "" || step.Arguments == "" {
		t.Fatalf("step is missing its arguments or output: %+v", step)
	}

	// The row is published as the call starts and again with its outcome.
	deadline := time.After(2 * time.Second)
	running := false
	for !running {
		select {
		case event := <-events:
			if event.event != "chat_step" {
				continue
			}
			var frame struct {
				ThreadID string   `json:"thread_id"`
				Step     chatStep `json:"step"`
			}
			if err := json.Unmarshal([]byte(event.data), &frame); err != nil {
				t.Fatal(err)
			}
			if frame.ThreadID != threadID {
				t.Fatalf("unexpected step frame: %+v", frame)
			}
			if frame.Step.Name != "list_providers" {
				continue
			}
			running = frame.Step.Status == "running"
		case <-deadline:
			t.Fatal("no chat_step event was published")
		}
	}
}

// The help document rides with every console turn, is read from disk on each
// turn — an edit between two turns must show up in the second one — and follows
// the console's language.
func TestSendChatMessageCarriesTheHelpDocument(t *testing.T) {
	docPath := filepath.Join(t.TempDir(), "help.md")
	enPath := filepath.Join(t.TempDir(), "help.en.md")
	if err := os.WriteFile(docPath, []byte("# 第一版\n\n## 典型场景\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(enPath, []byte("# hapiy Help\n\n## Typical scenarios\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HAPIY_HELP_DOC", docPath)
	t.Setenv("HAPIY_HELP_DOC_EN", enPath)

	var captured []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, message := range body.Messages {
			if message.Role == "system" {
				captured = append(captured, message.Content)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"好。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")
	threadID := createChatTestThread(t, router)

	rec := doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"hapiy 能干什么？","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if len(captured) != 1 {
		t.Fatalf("expected one upstream call, got %d", len(captured))
	}
	if !strings.Contains(captured[0], "帮助文档全文") || !strings.Contains(captured[0], "第一版") {
		t.Fatalf("the document did not ride with the turn: %q", firstRunes(captured[0], 200))
	}

	// Editing the file is enough: no restart, no rebuild, no cache.
	if err := os.WriteFile(docPath, []byte("# 第二版\n\n## 典型场景\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"再说一次","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	latest := captured[len(captured)-1]
	if !strings.Contains(latest, "第二版") || strings.Contains(latest, "第一版") {
		t.Fatalf("the turn did not pick up the edited document: %q", firstRunes(latest, 200))
	}

	// An English console gets the English document.
	rec = doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"What can hapiy do?","model":"test-model","provider_id":"","lang":"en-US"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	english := captured[len(captured)-1]
	if !strings.Contains(english, "Below is the full help document") || !strings.Contains(english, "Typical scenarios") {
		t.Fatalf("the English document did not ride with the turn: %q", firstRunes(english, 200))
	}
}

// A server that cannot find the document still answers: the turn simply goes
// out without it.
func TestSendChatMessageWithoutAHelpDocument(t *testing.T) {
	t.Setenv("HAPIY_HELP_DOC", "")
	t.Setenv("HAPIY_HELP_DOC_EN", "")
	t.Setenv("HAPIY_WEB_DIST", "")
	captured := ""
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, message := range body.Messages {
			if message.Role == "system" {
				captured = message.Content
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"好。"}}]}`))
	}))
	defer upstream.Close()

	db := newChatTestDB(t)
	upstreamProvider(t, db, "p1", "Alpha", upstream.URL, true, true)
	engine := relay.NewEngine(db)
	if err := engine.LoadProviders(); err != nil {
		t.Fatal(err)
	}
	router := newChatRouter(t, db, engine, "alice")
	threadID := createChatTestThread(t, router)

	rec := doJSON(t, router, http.MethodPost, "/chat/threads/"+threadID+"/messages",
		`{"content":"hapiy 能干什么？","model":"test-model","provider_id":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("send status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(captured, "帮助文档全文") {
		t.Fatalf("no document should have been attached: %q", firstRunes(captured, 200))
	}
	if !strings.Contains(captured, "你是 hapiy 的内置 AI 助手") {
		t.Fatalf("the identity block must survive a missing document: %q", firstRunes(captured, 200))
	}
}

func firstRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}
