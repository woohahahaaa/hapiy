package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/chatdocs"
	"github.com/hapiy/hapiy/internal/chatproto"
	hapiymcp "github.com/hapiy/hapiy/internal/mcp"
	"github.com/hapiy/hapiy/internal/model"
	"github.com/hapiy/hapiy/internal/relay"
	"github.com/hapiy/hapiy/internal/service"
	"github.com/hapiy/hapiy/internal/topology"
	"github.com/hapiy/hapiy/internal/version"
	"gorm.io/gorm"
)

// The console chat speaks the OpenAI chat-completions shape and posts every
// turn back through the relay's public ingress. Auth, dispatch/topology,
// rewrites, failover, concurrency and the usage log are therefore the same
// code an external app hits — the console is just another gateway client.
const (
	chatHistoryLimit = 40
	// chatRequestTimeout is the wall clock of one turn. The tool loop is free
	// (no small step cap), so time is what bounds a runaway task — not a
	// count of steps.
	chatRequestTimeout   = 30 * time.Minute
	chatMaxResponseBytes = 8 << 20
	// A free loop appends every tool result to the next request, so unbounded
	// output — not the step count — is what actually kills a long turn
	// (context overflow). One result is cut at chatToolResultMaxBytes, and a
	// turn stops opening new steps once the sum passes chatToolBudgetMaxBytes.
	chatToolResultMaxBytes = 32 << 10
	chatToolBudgetMaxBytes = 512 << 10
	// chatWrapUpTimeout is the text-only call that summarises a turn stopped
	// by a safety valve.
	chatWrapUpTimeout     = 2 * time.Minute
	chatDefaultTitleRunes = 40
)

const chatWrapUpPrompt = "本轮的工具调用步数或输出预算已用尽。不要再调用任何工具，直接用文字回答：已经完成了哪些操作、还有哪些没做完、建议用户下一步怎么做。"

// chatUIWriteTools are exposed to the console agent as ui_* actions instead of
// direct MCP writes: the console performs the normal user path (navigate, open
// the dialog, fill, save/confirm) and reports the outcome back. External MCP
// clients keep the direct tools; the chat deliberately does not see them.
var chatUIWriteTools = map[string]bool{
	"create_provider":            true,
	"update_provider":            true,
	"delete_provider":            true,
	"set_provider_status":        true,
	"set_provider_workflow":      true,
	"set_provider_dedupe_v1":     true,
	"reset_provider_disable":     true,
	"reset_all_provider_disable": true,
}

// chatUIToolSchema drops fields the provider dialog does not expose (weight,
// priority, group). The console cannot set them through the form, so the model
// must not believe it can.
func chatUIToolSchema(name string, schema json.RawMessage) json.RawMessage {
	if name != "create_provider" && name != "update_provider" {
		return schema
	}
	var doc map[string]any
	if err := json.Unmarshal(schema, &doc); err != nil {
		return schema
	}
	if props, ok := doc["properties"].(map[string]any); ok {
		delete(props, "weight")
		delete(props, "priority")
		delete(props, "group")
	}
	trimmed, err := json.Marshal(doc)
	if err != nil {
		return schema
	}
	return trimmed
}

// chatHiddenTools are write tools the console has no user-path equivalent for
// yet. The chat must not see the direct version either, otherwise the model
// would take exactly the shortcut the console follow-along forbids.
var chatHiddenTools = map[string]bool{
	"restore_disabled_record":          true,
	"replay_disabled_record":           true,
	"extend_disabled_record_countdown": true,
}

// chatModeChat is the read-only turn: the model may look things up and answer,
// but cannot change any state. Any other value (including empty) keeps the
// full console agent, which can carry out writes through the ui_ actions.
const chatModeChat = "chat"

// chatReasoningEfforts is the set of thinking levels the composer may send.
// Empty is the provider default and is always allowed.
var chatReasoningEfforts = map[string]bool{
	"":       true,
	"low":    true,
	"medium": true,
	"high":   true,
}

// chatReadOnlyTools is the whitelist a chat-mode turn may use. Everything not
// listed here — provider writes, disabled-record actions, the ui_ follow-along
// actions — is withheld from the model and refused if it invents a call.
var chatReadOnlyTools = map[string]bool{
	"list_providers":         true,
	"get_provider":           true,
	"list_models":            true,
	"query_logs":             true,
	"get_usage_stats":        true,
	"get_topology":           true,
	"list_disabled_channels": true,
	"list_disabled_records":  true,
	"list_agent_configs":     true,
	"web_search":             true,
}

// chatMaxToolSteps is a runaway valve, not the normal exit: the loop ends when
// the model stops calling tools, the way a coding agent works. Tests lower it
// to force the valve without burning 200 upstream calls.
var chatMaxToolSteps = 200

// chatUser returns the dashboard account the request belongs to (the session
// middleware stores the username under user_id).
func chatUser(c *gin.Context) string {
	return strings.TrimSpace(c.GetString("user_id"))
}

func loadChatThread(db *gorm.DB, id, user string) (*model.ChatThread, error) {
	var thread model.ChatThread
	if err := db.Where("id = ? AND user_id = ?", id, user).First(&thread).Error; err != nil {
		return nil, err
	}
	return &thread, nil
}

// ListChatThreads serves GET /v1/dashboard/chat/threads.
func ListChatThreads(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		user := chatUser(c)
		query := db.Where("user_id = ?", user)
		if c.Query("archived") == "true" {
			query = query.Where("archived = ?", true)
		} else {
			query = query.Where("archived = ?", false)
		}
		var threads []model.ChatThread
		if err := query.Order("updated_at desc").Find(&threads).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": threads, "total": len(threads)})
	}
}

// CreateChatThread serves POST /v1/dashboard/chat/threads.
func CreateChatThread(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req struct {
			Model      string `json:"model"`
			ProviderID string `json:"provider_id"`
		}
		_ = c.ShouldBindJSON(&req)
		thread := model.ChatThread{
			UserID:     chatUser(c),
			Model:      strings.TrimSpace(req.Model),
			ProviderID: strings.TrimSpace(req.ProviderID),
		}
		if err := db.Create(&thread).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": thread})
	}
}

// UpdateChatThread serves PATCH /v1/dashboard/chat/threads/:id (rename and
// archive). The model/provider pair can also be updated here so a thread can
// switch models without sending a message first.
func UpdateChatThread(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		thread, err := loadChatThread(db, c.Param("id"), chatUser(c))
		if err != nil {
			respondError(c, http.StatusNotFound, "CHAT_THREAD_NOT_FOUND", "会话不存在")
			return
		}
		var req struct {
			Title      *string `json:"title"`
			Archived   *bool   `json:"archived"`
			Model      *string `json:"model"`
			ProviderID *string `json:"provider_id"`
			// DirectEnabled switches the thread between topology routing and
			// the manual channel in Direct; omitted leaves the mode alone.
			DirectEnabled *bool            `json:"direct_enabled"`
			Direct        *chatDirectInput `json:"direct"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		updates := map[string]any{}
		if req.Title != nil {
			title := strings.TrimSpace(*req.Title)
			if title == "" {
				respondError(c, http.StatusBadRequest, "CHAT_TITLE_REQUIRED", "标题不能为空")
				return
			}
			updates["title"] = title
		}
		if req.Archived != nil {
			updates["archived"] = *req.Archived
		}
		if req.Model != nil {
			updates["model"] = strings.TrimSpace(*req.Model)
		}
		if req.ProviderID != nil {
			updates["provider_id"] = strings.TrimSpace(*req.ProviderID)
		}
		if req.DirectEnabled != nil {
			if *req.DirectEnabled && req.Direct != nil {
				baseURL := strings.TrimRight(strings.TrimSpace(req.Direct.BaseURL), "/")
				endpoint := strings.TrimSpace(req.Direct.Endpoint)
				if endpoint != "" && !strings.HasPrefix(endpoint, "/") {
					endpoint = "/" + endpoint
				}
				updates["direct"] = true
				updates["direct_provider"] = strings.TrimSpace(req.Direct.ProviderName)
				updates["direct_base_url"] = baseURL
				updates["direct_endpoint"] = endpoint
				updates["direct_key"] = strings.TrimSpace(req.Direct.Key)
			} else {
				updates["direct"] = false
				updates["direct_provider"] = ""
				updates["direct_base_url"] = ""
				updates["direct_endpoint"] = ""
				updates["direct_key"] = ""
			}
		}
		if len(updates) == 0 {
			c.JSON(http.StatusOK, gin.H{"data": thread})
			return
		}
		if err := db.Model(&model.ChatThread{}).Where("id = ?", thread.ID).Updates(updates).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if err := db.First(thread, "id = ?", thread.ID).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": thread})
	}
}

// DeleteChatThread serves DELETE /v1/dashboard/chat/threads/:id.
func DeleteChatThread(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		thread, err := loadChatThread(db, c.Param("id"), chatUser(c))
		if err != nil {
			respondError(c, http.StatusNotFound, "CHAT_THREAD_NOT_FOUND", "会话不存在")
			return
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Where("thread_id = ?", thread.ID).Delete(&model.ChatMessage{}).Error; err != nil {
				return err
			}
			return tx.Delete(&model.ChatThread{}, "id = ?", thread.ID).Error
		}); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": gin.H{"ok": true}})
	}
}

// ListChatMessages serves GET /v1/dashboard/chat/threads/:id/messages.
func ListChatMessages(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		thread, err := loadChatThread(db, c.Param("id"), chatUser(c))
		if err != nil {
			respondError(c, http.StatusNotFound, "CHAT_THREAD_NOT_FOUND", "会话不存在")
			return
		}
		var messages []model.ChatMessage
		if err := db.Where("thread_id = ?", thread.ID).Order("created_at asc").Find(&messages).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": messages, "total": len(messages)})
	}
}

// chatProviderOption is one selectable provider for a model. The disable
// counters let the picker show what is auto-disabled (e.g. "Key 3/4") without
// exposing the key values themselves.
type chatProviderOption struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	AutoDisabled     bool   `json:"auto_disabled"`
	WorkflowOn       bool   `json:"workflow_enabled"`
	StatusEnabled    bool   `json:"status"`
	ProviderDisabled bool   `json:"provider_disabled"`
	DisabledBaseURLs int    `json:"disabled_base_urls"`
	TotalBaseURLs    int    `json:"total_base_urls"`
	DisabledKeys     int    `json:"disabled_keys"`
	TotalKeys        int    `json:"total_keys"`
}

// chatModelOption is one selectable model plus the providers that declare it.
type chatModelOption struct {
	Model     string               `json:"model"`
	Providers []chatProviderOption `json:"providers"`
}

// ChatModels serves GET /v1/dashboard/chat/models. The list is the union of
// models declared by enabled providers the current topology can route to; the
// first provider option in the UI is "自动", which dispatches through the
// topology. An empty topology (fresh install, nothing wired yet) keeps the full
// list, where picking a provider explicitly still works.
func ChatModels(db *gorm.DB, engine *relay.Engine) gin.HandlerFunc {
	return func(c *gin.Context) {
		var providers []model.Provider
		if err := db.Where("status = ?", true).Order("name asc").Find(&providers).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		var states []model.AutoDisableState
		if err := db.Where("disabled = ?", true).Find(&states).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		statesByProvider := make(map[string][]model.AutoDisableState, len(states))
		for _, state := range states {
			statesByProvider[state.ProviderID] = append(statesByProvider[state.ProviderID], state)
		}
		reachable := map[string]bool{}
		filterByTopology := false
		if tp, err := topology.NewStore(db).Load(); err == nil {
			reachable = engine.ReachableProviderIDs(tp)
			// A topology that already wires providers owns the picker even when
			// all of them are switched off (an honest empty list beats offering
			// models no request entry can reach). A fresh install has no provider
			// nodes yet and keeps the full list.
			for _, node := range tp.Nodes {
				if node.Kind == topology.KindProvider {
					filterByTopology = true
					break
				}
			}
		}
		byModel := map[string][]chatProviderOption{}
		for _, provider := range providers {
			if filterByTopology && !reachable[provider.ID] {
				continue
			}
			disable := summarizeDisables(provider, statesByProvider[provider.ID])
			option := chatProviderOption{
				ID:               provider.ID,
				Name:             provider.Name,
				AutoDisabled:     disable.unavailable(),
				WorkflowOn:       provider.WorkflowEnabled,
				StatusEnabled:    provider.Status,
				ProviderDisabled: disable.ProviderDisabled,
				DisabledBaseURLs: disable.DisabledBaseURLs,
				TotalBaseURLs:    disable.TotalBaseURLs,
				DisabledKeys:     disable.DisabledKeys,
				TotalKeys:        disable.TotalKeys,
			}
			for _, name := range parseProviderModelNames(provider.Models) {
				// The console posts one fixed ingress path; a model whose
				// declared endpoints exclude it cannot serve the console, so it
				// is not offered (an external client would hit the same limit).
				if !chatIngressServable(&provider, name) {
					continue
				}
				byModel[name] = append(byModel[name], option)
			}
		}
		models := make([]chatModelOption, 0, len(byModel))
		for name, options := range byModel {
			models = append(models, chatModelOption{Model: name, Providers: options})
		}
		sort.Slice(models, func(i, j int) bool { return models[i].Model < models[j].Model })
		c.JSON(http.StatusOK, gin.H{"data": models})
	}
}

// chatIngressServable reports whether a provider can serve the console's
// fixed ingress path for a model. No declared endpoints means unrestricted.
func chatIngressServable(provider *model.Provider, modelName string) bool {
	paths := relay.PathsForModel(provider, modelName)
	if len(paths) == 0 {
		return true
	}
	for _, path := range paths {
		if path == chatIngressPath {
			return true
		}
	}
	return false
}

// ChatModelUsage serves GET /v1/dashboard/chat/model-usage. It ranks models by
// how many requests the logs table recorded for them in the recent window
// (default 2 days), most used first, so a new conversation can start on what
// this installation actually uses. Event rows (auto-disable, recovery, admin)
// carry no model name and are skipped by the empty-name filter.
func ChatModelUsage(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		days := 2
		if raw := strings.TrimSpace(c.Query("days")); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 && parsed <= 30 {
				days = parsed
			}
		}
		since := time.Now().AddDate(0, 0, -days)
		var rows []struct {
			Model string `json:"model"`
			Count int64  `json:"count"`
		}
		if err := db.Model(&model.Log{}).
			Select("model_name AS model, COUNT(*) AS count").
			Where("model_name != '' AND created_at >= ?", since).
			Group("model_name").
			Order("count DESC, model_name ASC").
			Scan(&rows).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"data": rows, "total": len(rows)})
	}
}

// chatDisableSummary counts the auto-disabled channels of one provider. The
// provider is unusable only when it is disabled as a whole or every configured
// key (or base URL) is disabled; a partial key disable stays selectable.
type chatDisableSummary struct {
	ProviderDisabled bool
	DisabledBaseURLs int
	TotalBaseURLs    int
	DisabledKeys     int
	TotalKeys        int
}

func (s chatDisableSummary) unavailable() bool {
	if s.ProviderDisabled {
		return true
	}
	if s.TotalKeys > 0 && s.DisabledKeys == s.TotalKeys {
		return true
	}
	return s.TotalBaseURLs > 0 && s.DisabledBaseURLs == s.TotalBaseURLs
}

func summarizeDisables(provider model.Provider, states []model.AutoDisableState) chatDisableSummary {
	keys := parseStringArray(provider.Keys)
	baseURLs := parseStringArray(provider.BaseURLs)
	keySet := make(map[string]bool, len(keys))
	for _, key := range keys {
		keySet[key] = true
	}
	baseURLSet := make(map[string]bool, len(baseURLs))
	for _, baseURL := range baseURLs {
		baseURLSet[baseURL] = true
	}
	summary := chatDisableSummary{TotalBaseURLs: len(baseURLs), TotalKeys: len(keys)}
	for _, state := range states {
		switch state.Dimension {
		case model.FailoverDimensionProvider:
			if state.Value == provider.ID {
				summary.ProviderDisabled = true
			}
		case model.FailoverDimensionKey:
			// Count only configured values: a stale row for a removed key must
			// not make the provider look worse than it is.
			if keySet[state.Value] {
				summary.DisabledKeys++
			}
		case model.FailoverDimensionBaseURL:
			if baseURLSet[state.Value] {
				summary.DisabledBaseURLs++
			}
		}
	}
	return summary
}

// chatUIAction is one frontend action the model asked for (open a dialog,
// prefill fields). The console applies it after the reply arrives, so the
// agent never writes configuration on its own.
type chatUIAction struct {
	// ID dedupes the same action arriving twice: once over the live dashboard
	// event stream while the turn runs, and once in the final response.
	ID      string         `json:"id,omitempty"`
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

// pushChatUIAction publishes one action to the dashboard SSE hub so the console
// can follow the agent while the turn is still running. External MCP clients
// never see this: it is emitted by the chat handler, not by the MCP server.
func pushChatUIAction(user, threadID string, action chatUIAction) {
	dashboardEventsHub.publish("chat_ui_action", map[string]any{
		"thread_id": threadID,
		"user":      user,
		"action":    action,
	})
}

// chatDocInstruction introduces the help document that rides with every turn.
// The wording is deliberately strict about the document's edge: a console that
// invents features is worse than one that says it is unsure.
func chatDocInstruction(lang string) string {
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "en") {
		return "Below is the full help document of hapiy. Answer questions about what hapiy can do, " +
			"how a feature works or what a term means from this document, not from memory; " +
			"if the document does not cover something, say so instead of inventing it, and point the user to the Help page."
	}
	return "下面是 hapiy 的帮助文档全文。凡是「hapiy 能做什么」「某个功能怎么用」「某个词指什么」这类问题，" +
		"以本文档为准，不要凭印象回答；文档没有写到的内容不要编，直接说明不确定，或者建议用户看「帮助」页。"
}

// chatStep is one tool call of a turn, as the transcript draws it: a label and
// duration for the row, the raw arguments and the tool output behind it.
type chatStep struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Title      string `json:"title,omitempty"`
	Detail     string `json:"detail,omitempty"`
	Status     string `json:"status"`
	DurationMS int64  `json:"duration_ms"`
	Arguments  string `json:"arguments,omitempty"`
	Result     string `json:"result,omitempty"`
}

// pushChatStep publishes one tool call while the turn is still running, so the
// row appears as the call starts and gets its duration when it returns. The
// same step is stored with the reply, so a reopened thread shows it too.
func pushChatStep(user, threadID string, step chatStep) {
	dashboardEventsHub.publish("chat_step", map[string]any{
		"thread_id": threadID,
		"user":      user,
		"step":      step,
	})
}

// chatStepTitle turns a tool description into a row label: the first clause,
// cut short enough to sit beside a duration.
func chatStepTitle(description string) string {
	trimmed := strings.TrimSpace(description)
	for _, sep := range []string{"。", "：", "，", "；", "（", "("} {
		trimmed = strings.SplitN(trimmed, sep, 2)[0]
	}
	runes := []rune(strings.TrimSpace(trimmed))
	if len(runes) > 16 {
		return string(runes[:16]) + "…"
	}
	return string(runes)
}

// chatStepDetail digests a call's arguments into one line: scalars only, the
// console's own request_id dropped, long values clipped.
func chatStepDetail(arguments map[string]any) string {
	parts := make([]string, 0, len(arguments))
	for key, value := range arguments {
		if key == "request_id" {
			continue
		}
		var text string
		switch typed := value.(type) {
		case string:
			text = typed
		case bool:
			text = strconv.FormatBool(typed)
		case float64:
			text = strconv.FormatFloat(typed, 'f', -1, 64)
		default:
			continue
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		runes := []rune(text)
		if len(runes) > 40 {
			text = string(runes[:40]) + "…"
		}
		parts = append(parts, key+"="+text)
	}
	sort.Strings(parts)
	joined := strings.Join(parts, " ")
	runes := []rune(joined)
	if len(runes) > 120 {
		return string(runes[:120]) + "…"
	}
	return joined
}

// chatStepOneLine collapses a multi-line text into one row-sized line: the
// first non-empty line, whitespace squeezed, cut to a preview.
func chatStepOneLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.Join(strings.Fields(strings.TrimSpace(line)), " ")
		if trimmed == "" {
			continue
		}
		runes := []rune(trimmed)
		if len(runes) > 120 {
			return string(runes[:120]) + "…"
		}
		return trimmed
	}
	return ""
}

// chatStepArguments re-encodes a call's arguments without the internal
// request_id, so an expanded row shows what the model actually asked for.
func chatStepArguments(arguments map[string]any) string {
	display := make(map[string]any, len(arguments))
	for key, value := range arguments {
		if key == "request_id" {
			continue
		}
		display[key] = value
	}
	encoded, err := json.Marshal(display)
	if err != nil || string(encoded) == "{}" {
		return ""
	}
	return truncateChatToolResult(string(encoded), 2000)
}

// chatDirectInput is the picker's manual channel: one provider (for the label
// and price lookup) plus an editable base URL, endpoint path, key and model.
// Nothing here is read from the topology; the turn talks to exactly this
// channel.
type chatDirectInput struct {
	ProviderID   string `json:"provider_id"`
	ProviderName string `json:"provider_name"`
	BaseURL      string `json:"base_url"`
	Endpoint     string `json:"endpoint"`
	Key          string `json:"key"`
	Model        string `json:"model"`
}

// resolveDirectChat validates the manual channel and turns it into the same
// endpoint/baseURL/key tuple the topology resolver returns.
func resolveDirectChat(db *gorm.DB, in chatDirectInput) (chatproto.Endpoint, string, string, *model.Provider, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	key := strings.TrimSpace(in.Key)
	endpointPath := strings.TrimSpace(in.Endpoint)
	if endpointPath != "" && !strings.HasPrefix(endpointPath, "/") {
		endpointPath = "/" + endpointPath
	}
	if baseURL == "" {
		return chatproto.Endpoint{}, "", "", nil, fmt.Errorf("直连缺少 Base URL")
	}
	if !strings.HasPrefix(baseURL, "http://") && !strings.HasPrefix(baseURL, "https://") {
		return chatproto.Endpoint{}, "", "", nil, fmt.Errorf("Base URL 必须以 http:// 或 https:// 开头")
	}
	if key == "" {
		return chatproto.Endpoint{}, "", "", nil, fmt.Errorf("直连缺少 Key")
	}
	protocol, ok := chatproto.Detect(endpointPath)
	if !ok {
		return chatproto.Endpoint{}, "", "", nil, fmt.Errorf("端点路径不是聊天、Responses 或 Anthropic 接口")
	}
	var provider *model.Provider
	if id := strings.TrimSpace(in.ProviderID); id != "" {
		var found model.Provider
		if err := db.First(&found, "id = ?", id).Error; err == nil {
			provider = &found
		}
	}
	if provider == nil {
		provider = &model.Provider{Name: firstNonEmptyString(strings.TrimSpace(in.ProviderName), "直连")}
	}
	return chatproto.Endpoint{Path: endpointPath, Protocol: protocol}, baseURL, key, provider, nil
}

// SendChatMessage serves POST /v1/dashboard/chat/threads/:id/messages. Unless
// the turn is pinned to a 直连 channel, each step is POSTed to the relay's
// /proxy/__内置助手/chat/completions ingress, so the turn is routed, failed
// over and logged by the gateway itself. MCP tool calls execute locally and
// the user/assistant turns are persisted here.
func SendChatMessage(db *gorm.DB, engine *relay.Engine, gatewayURL string) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		user := chatUser(c)
		thread, err := loadChatThread(db, c.Param("id"), user)
		if err != nil {
			respondError(c, http.StatusNotFound, "CHAT_THREAD_NOT_FOUND", "会话不存在")
			return
		}
		var req struct {
			Content     string `json:"content"`
			Model       string `json:"model"`
			ProviderID  string `json:"provider_id"`
			PageContext string `json:"page_context"`
			// Direct pins this turn to one manually configured channel. When
			// set it replaces topology routing entirely: base URL, endpoint
			// path, key and model all come from the picker instead of the
			// provider table.
			Direct *chatDirectInput `json:"direct"`
			// Mode is "chat" for a read-only turn; empty means the full
			// execute-capable console agent.
			Mode string `json:"mode"`
			// ReasoningEffort is the per-turn thinking level; empty keeps the
			// provider/model default.
			ReasoningEffort string `json:"reasoning_effort"`
			// Lang is the console's language, which picks the help document
			// the assistant answers from ("en*" gets the English copy).
			Lang string `json:"lang"`
		}
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		readOnly := strings.TrimSpace(req.Mode) == chatModeChat
		reasoningEffort := strings.ToLower(strings.TrimSpace(req.ReasoningEffort))
		if !chatReasoningEfforts[reasoningEffort] {
			respondError(c, http.StatusBadRequest, "CHAT_REASONING_INVALID", "思考程度不支持")
			return
		}
		content := strings.TrimSpace(req.Content)
		if content == "" {
			respondError(c, http.StatusBadRequest, "CHAT_CONTENT_REQUIRED", "消息不能为空")
			return
		}
		direct := req.Direct
		modelName := firstNonEmptyString(strings.TrimSpace(req.Model), thread.Model)
		if direct != nil && strings.TrimSpace(direct.Model) != "" {
			modelName = strings.TrimSpace(direct.Model)
		}
		// 指定供应商 is gone; provider_id on the request/thread is ignored.
		providerID := ""
		if direct != nil {
			providerID = strings.TrimSpace(direct.ProviderID)
		}
		if modelName == "" {
			respondError(c, http.StatusBadRequest, "CHAT_MODEL_REQUIRED", "先选择一个模型")
			return
		}

		var history []model.ChatMessage
		if err := db.Where("thread_id = ? AND role IN ? AND error = ''", thread.ID, []string{"user", "assistant"}).
			Order("created_at asc").Find(&history).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		if len(history) > chatHistoryLimit {
			history = history[len(history)-chatHistoryLimit:]
		}
		messages := make([]chatproto.Message, 0, len(history)+2)
		// The identity block is always present so a plain "你好" introduces
		// hapiy the same way the empty state does.
		systemLines := []string{
			"你是 hapiy 的内置 AI 助手。hapiy 是一个 AI 中转站：把 DeepSeek、Claude、GPT 等各家模型接到同一个入口，统一分配请求、自动切换线路，还能看用量和花费。",
			"用户不用看说明书，直接描述需求即可；你先判断 hapiy 能不能做，不要夸大能力；能做的在右侧面板按真实操作一步步完成。" +
				"需要网关之外的事实、最新信息或出处时，用 web_search 联网搜索，并在回答里带上来源链接。",
			"查询用只读工具；所有写操作（新建/修改/删除/启停/恢复）一律调用 ui_ 执行工具" +
				"（ui_create_provider、ui_update_provider、ui_delete_provider、ui_set_provider_*、ui_reset_*），由控制台按用户操作路径完成并返回结果，" +
				"不要走直连写工具。汇报时以界面返回的结果为准，不要假设没有返回结果的操作已经完成。" +
				"只有用户明确说要自己填写 Key 时，才用 ui_open_provider_dialog / ui_create_provider_dialog 打开界面预填。",
		}
		if readOnly {
			// Chat mode overrides the write instructions above: it must answer
			// from read-only lookups and hand any change back to the user.
			systemLines = append(systemLines,
				"当前处于「聊天模式」：这是只读模式，只能查询和回答，不能新建、修改、删除、启停或恢复任何配置；"+
					"不要调用任何写工具，也不要声称已经完成改动。用户要求改动时，说明需要切换到「任务模式」后再操作。")
		}
		// The console's help document travels with every turn: it is the same
		// text the Help page renders, so capability and how-to answers come
		// from the manual instead of from the model's guesses.
		if doc := chatdocs.Text(req.Lang); doc != "" {
			systemLines = append(systemLines, chatDocInstruction(req.Lang), doc)
		}
		if page := strings.TrimSpace(req.PageContext); page != "" {
			systemLines = append([]string{"用户当前在控制台页面 " + page + "。"}, systemLines...)
		}
		messages = append(messages, chatproto.Message{Role: "system", Content: strings.Join(systemLines, "\n")})
		for _, message := range history {
			text := strings.TrimSpace(message.Content)
			if text == "" {
				continue
			}
			messages = append(messages, chatproto.Message{Role: message.Role, Content: text})
		}
		messages = append(messages, chatproto.Message{Role: "user", Content: content})

		ctx, cancel := context.WithTimeout(c.Request.Context(), chatRequestTimeout)
		defer cancel()

		// Two ways to reach a model: 直连 (explicitly outside the gateway) or
		// the gateway itself. The gateway path resolves nothing locally — it
		// POSTs to the relay URL and lets dispatch/rewrite/failover decide,
		// exactly like any external client.
		gateway := newChatGateway(gatewayURL)
		var (
			endpoint   chatproto.Endpoint
			baseURL    string
			apiKey     string
			provider   *model.Provider
			resolveErr error
		)
		if direct != nil {
			endpoint, baseURL, apiKey, provider, resolveErr = resolveDirectChat(db, *direct)
			if resolveErr != nil {
				writeChatLog(c, db, user, start, chatUpstream{}, modelName, chatproto.Result{}, "failed", resolveErr.Error())
				c.JSON(http.StatusBadRequest, gin.H{"error": resolveErr.Error()})
				return
			}
		} else {
			// 指定供应商 was removed: every turn now goes through the gateway
			// and the topology decides, so providerID from the request or a
			// stored thread is deliberately ignored. The call authenticates
			// with the console's in-process secret, not a downstream token.
			providerID = ""
		}
		// Only 直连 writes its own usage row; gateway turns are logged by the
		// relay with the full failover/rewrite detail.
		upstream := chatUpstream{
			provider: provider,
			baseURL:  baseURL,
			key:      apiKey,
			url:      chatproto.UpstreamURL(baseURL, endpoint.Path),
		}

		// Remember the channel before the upstream call: reopening a thread
		// after a failed turn must keep the same choice instead of silently
		// falling back to topology routing.
		directProvider := ""
		directBaseURL, directEndpoint, directKey := "", "", ""
		if direct != nil {
			directProvider = firstNonEmptyString(strings.TrimSpace(direct.ProviderName), provider.Name)
			directBaseURL = baseURL
			directEndpoint = endpoint.Path
			directKey = apiKey
			if strings.TrimSpace(direct.ProviderID) != "" {
				providerID = strings.TrimSpace(direct.ProviderID)
			}
		}
		if err := db.Model(&model.ChatThread{}).Where("id = ?", thread.ID).Updates(map[string]any{
			"model":           modelName,
			"provider_id":     providerID,
			"direct":          direct != nil,
			"direct_provider": directProvider,
			"direct_base_url": directBaseURL,
			"direct_endpoint": directEndpoint,
			"direct_key":      directKey,
			"updated_at":      time.Now(),
		}).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}

		// Expose the MCP tools to the model through the same registry /mcp uses.
		runner, err := hapiymcp.NewToolRunner(ctx, db, engine, version.Version)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "初始化 MCP 工具失败: " + err.Error()})
			return
		}
		defer runner.Close()
		listed, err := runner.Tools(ctx)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "读取 MCP 工具失败: " + err.Error()})
			return
		}
		tools := make([]chatproto.Tool, 0, len(listed))
		// toolTitles maps an exposed tool name to a row label, so a step can
		// say "列出网关里的供应商" instead of "list_providers".
		toolTitles := make(map[string]string, len(listed))
		for _, tool := range listed {
			schema, marshalErr := json.Marshal(tool.InputSchema)
			if marshalErr != nil {
				continue
			}
			if chatHiddenTools[tool.Name] {
				continue
			}
			// Chat mode only sees read-only lookups: no ui_ write actions and
			// no direct writes, so the model cannot even propose one.
			if readOnly && !chatReadOnlyTools[tool.Name] {
				continue
			}
			if chatUIWriteTools[tool.Name] {
				// Same schema and arguments, different execution path: the
				// console runs it as a user would.
				tools = append(tools, chatproto.Tool{
					Name:        "ui_" + tool.Name,
					Description: tool.Description + "（由控制台界面按用户操作路径执行，完成后返回结果）",
					Schema:      chatUIToolSchema(tool.Name, schema),
				})
				toolTitles["ui_"+tool.Name] = tool.Description
				continue
			}
			tools = append(tools, chatproto.Tool{Name: tool.Name, Description: tool.Description, Schema: schema})
			toolTitles[tool.Name] = tool.Description
		}
		if !readOnly {
			tools = append(tools, chatproto.Tool{
				Name:        "ui_open_provider_dialog",
				Description: "在控制台右侧打开供应商编辑弹窗并定位到该供应商，由用户确认后保存。用于“帮我改供应商 X”的操作。",
				Schema:      json.RawMessage(`{"type":"object","properties":{"provider_id":{"type":"string","description":"供应商 id，已知时优先传"},"provider_name":{"type":"string","description":"供应商名称，id 未知时用名称匹配"}}}`),
			})
			tools = append(tools, chatproto.Tool{
				Name:        "ui_create_provider_dialog",
				Description: "在控制台打开“新建供应商”弹窗并预填给定字段，由用户确认后保存。供应商还不存在、需要新建时用它；不要声称已经保存。",
				Schema:      json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","description":"新供应商名称，必填；其余字段留空由用户填写"}},"required":["name"]}`),
			})
			toolTitles["ui_open_provider_dialog"] = "在控制台右侧打开供应商编辑弹窗并定位到该供应商，由用户确认后保存。"
			toolTitles["ui_create_provider_dialog"] = "在控制台打开“新建供应商”弹窗并预填给定字段，由用户确认后保存。"
		}

		steps := make([]chatStep, 0)
		uiActions := make([]chatUIAction, 0)
		actionSeq := 0
		nextAction := func(actionType string, payload map[string]any) chatUIAction {
			actionSeq++
			return chatUIAction{
				ID:      fmt.Sprintf("%s-%d-%d", thread.ID, start.UnixNano(), actionSeq),
				Type:    actionType,
				Payload: payload,
			}
		}
		reply := ""
		var usage chatproto.Result
		toolBytes := 0
		for step := 0; step < chatMaxToolSteps; step++ {
			var (
				result      chatproto.Result
				completeErr error
			)
			upstreamStarted := time.Now()
			if direct != nil {
				result, completeErr = chatproto.Complete(ctx, chatproto.Request{
					Endpoint:        endpoint,
					BaseURL:         baseURL,
					Key:             apiKey,
					Model:           modelName,
					Messages:        messages,
					Tools:           tools,
					SessionID:       thread.ID,
					ReasoningEffort: reasoningEffort,
				})
			} else {
				result, completeErr = gateway.complete(ctx, user, thread.ID, modelName, messages, tools, reasoningEffort)
			}
			if completeErr != nil {
				message := completeErr.Error()
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					message = "本轮已超过 " + chatRequestTimeout.String() + " 上限，工具调用被中止"
					if direct != nil {
						writeChatLog(c, db, user, start, upstream, modelName, usage, "failed", message)
					}
					c.JSON(http.StatusGatewayTimeout, gin.H{"error": message})
					return
				}
				if direct != nil {
					writeChatLog(c, db, user, start, upstream, modelName, usage, "failed", message)
				}
				c.JSON(http.StatusBadGateway, gin.H{"error": message})
				return
			}
			// Every step is a separate upstream call, so the turn's usage is
			// the sum, not the last step's.
			usage.PromptTokens += result.PromptTokens
			usage.CompletionTokens += result.CompletionTokens
			usage.TotalTokens += result.TotalTokens
			// The model's thinking travels as its own row, ahead of the calls
			// it explains. Providers that return no reasoning simply add none.
			if reasoning := strings.TrimSpace(result.Reasoning); reasoning != "" {
				thinkingStep := chatStep{
					ID:         fmt.Sprintf("think-%d", step),
					Name:       "thinking",
					Status:     "ok",
					DurationMS: time.Since(upstreamStarted).Milliseconds(),
					Detail:     chatStepOneLine(reasoning),
					Result:     truncateChatToolResult(reasoning, 4000),
				}
				steps = append(steps, thinkingStep)
				pushChatStep(user, thread.ID, thinkingStep)
			}
			if len(result.ToolCalls) == 0 {
				reply = result.Text
				break
			}
			messages = append(messages, chatproto.Message{
				Role:      "assistant",
				Content:   result.Text,
				ToolCalls: result.ToolCalls,
			})
			for _, call := range result.ToolCalls {
				arguments := map[string]any{}
				if strings.TrimSpace(call.Arguments) != "" {
					_ = json.Unmarshal([]byte(call.Arguments), &arguments)
				}
				// The row goes out before the call runs, so the console shows
				// the step while it is still working; the same entry is
				// published again with its outcome and duration.
				step := chatStep{
					ID:        call.ID,
					Name:      call.Name,
					Title:     chatStepTitle(toolTitles[call.Name]),
					Detail:    chatStepDetail(arguments),
					Status:    "running",
					Arguments: chatStepArguments(arguments),
				}
				stepStarted := time.Now()
				steps = append(steps, step)
				stepIndex := len(steps) - 1
				pushChatStep(user, thread.ID, step)
				var payload string
				if readOnly && !chatReadOnlyTools[call.Name] {
					// Safety net: chat mode never runs a write, even if the
					// model invents a tool it was not offered.
					payload = `{"error":"当前是聊天模式（只读），不能执行写操作；请让用户切换到任务模式后再试"}`
				} else if strings.HasPrefix(call.Name, "ui_") {
					actionType := strings.TrimPrefix(call.Name, "ui_")
					action := nextAction(actionType, arguments)
					var waiter chan chatUIActionResult
					if chatUIWriteTools[actionType] {
						arguments["request_id"] = action.ID
						// Register before publishing: the console may answer
						// as soon as it receives the event.
						waiter = registerChatUIAction(user, action.ID)
					}
					uiActions = append(uiActions, action)
					pushChatUIAction(user, thread.ID, action)
					if waiter != nil {
						// Block until the console has walked the user path and
						// reported the outcome, so the model cannot claim a
						// result the UI has not produced.
						result, waitErr := awaitChatUIAction(ctx, action.ID, waiter)
						switch {
						case waitErr != nil:
							payload = `{"error":` + strconv.Quote(waitErr.Error()) + `}`
						case !result.OK:
							payload = `{"error":` + strconv.Quote(firstNonEmptyString(result.Message, "界面执行失败")) + `}`
						default:
							payload = hapiymcp.MarshalToolResult(result)
						}
					} else {
						payload = `{"ok":true,"note":"action queued for the console UI"}`
					}
				} else if chatUIWriteTools[call.Name] {
					// Safety net: the direct write tools are not advertised to
					// the chat, and must not be callable even if hallucinated.
					payload = `{"error":"该操作必须通过控制台界面执行，请调用对应的 ui_ 工具"}`
				} else {
					value, callErr := runner.Call(ctx, call.Name, arguments)
					if callErr != nil {
						payload = `{"error":` + strconv.Quote(callErr.Error()) + `}`
					} else {
						payload = hapiymcp.MarshalToolResult(value)
					}
				}
				payload = truncateChatToolResult(payload, chatToolResultMaxBytes)
				toolBytes += len(payload)
				step.Status = "ok"
				if strings.HasPrefix(strings.TrimSpace(payload), `{"error"`) {
					step.Status = "error"
				}
				step.DurationMS = time.Since(stepStarted).Milliseconds()
				step.Result = truncateChatToolResult(payload, 1200)
				steps[stepIndex] = step
				pushChatStep(user, thread.ID, step)
				messages = append(messages, chatproto.Message{
					Role:       "tool",
					ToolCallID: call.ID,
					Content:    payload,
				})
			}
			if toolBytes >= chatToolBudgetMaxBytes {
				break
			}
		}
		if strings.TrimSpace(reply) == "" {
			// The loop stopped on a safety valve (step count or tool output
			// budget) while the model was still working. Ask for a text-only
			// wrap-up so the user learns what happened instead of a bare error.
			wrapCtx, cancelWrap := context.WithTimeout(ctx, chatWrapUpTimeout)
			defer cancelWrap()
			wrapMessages := append(messages, chatproto.Message{Role: "user", Content: chatWrapUpPrompt})
			var final chatproto.Result
			var finalErr error
			if direct != nil {
				final, finalErr = chatproto.Complete(wrapCtx, chatproto.Request{
					Endpoint:        endpoint,
					BaseURL:         baseURL,
					Key:             apiKey,
					Model:           modelName,
					Messages:        wrapMessages,
					SessionID:       thread.ID,
					ReasoningEffort: reasoningEffort,
				})
			} else {
				final, finalErr = gateway.complete(wrapCtx, user, thread.ID, modelName, wrapMessages, nil, reasoningEffort)
			}
			if finalErr != nil {
				message := "本轮没有正常结束: " + finalErr.Error()
				if direct != nil {
					writeChatLog(c, db, user, start, upstream, modelName, usage, "failed", message)
				}
				c.JSON(http.StatusBadGateway, gin.H{"error": message})
				return
			}
			usage.PromptTokens += final.PromptTokens
			usage.CompletionTokens += final.CompletionTokens
			usage.TotalTokens += final.TotalTokens
			reply = final.Text
		}
		if strings.TrimSpace(reply) == "" {
			if direct != nil {
				writeChatLog(c, db, user, start, upstream, modelName, usage, "failed", "上游没有返回文本回复")
			}
			c.JSON(http.StatusBadGateway, gin.H{"error": "上游没有返回文本回复"})
			return
		}

		userMessage := model.ChatMessage{
			ThreadID: thread.ID,
			Role:     "user",
			Content:  content,
			Model:    modelName,
		}
		assistantMessage := model.ChatMessage{
			ThreadID: thread.ID,
			Role:     "assistant",
			Content:  reply,
			Model:    modelName,
		}
		if len(steps) > 0 {
			if encoded, encodeErr := json.Marshal(steps); encodeErr == nil {
				assistantMessage.Steps = string(encoded)
			}
		}
		if provider != nil {
			assistantMessage.ProviderID = provider.ID
			assistantMessage.ProviderName = provider.Name
		}
		updates := map[string]any{
			"updated_at":  time.Now(),
			"model":       modelName,
			"provider_id": providerID,
		}
		if strings.TrimSpace(thread.Title) == "" {
			thread.Title = chatTitle(content)
			updates["title"] = thread.Title
		}
		if err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&userMessage).Error; err != nil {
				return err
			}
			if err := tx.Create(&assistantMessage).Error; err != nil {
				return err
			}
			return tx.Model(&model.ChatThread{}).Where("id = ?", thread.ID).Updates(updates).Error
		}); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		thread.Model = modelName
		thread.ProviderID = providerID
		thread.Direct = direct != nil
		thread.DirectProvider = directProvider
		thread.DirectBaseURL = directBaseURL
		thread.DirectEndpoint = directEndpoint
		thread.DirectKey = directKey

		if direct != nil {
			writeChatLog(c, db, user, start, upstream, modelName, usage, "success", "")
		}

		// Write actions are executed while the turn runs (the console reports
		// back before the tool returns), so replaying them from the final
		// response would execute them a second time. Only dialog-only actions
		// travel with the response as a fallback for a dropped event stream.
		responseActions := make([]chatUIAction, 0, len(uiActions))
		for _, action := range uiActions {
			if chatUIWriteTools[action.Type] {
				continue
			}
			responseActions = append(responseActions, action)
		}

		c.JSON(http.StatusOK, gin.H{"data": gin.H{
			"thread":            thread,
			"user_message":      userMessage,
			"assistant_message": assistantMessage,
			"ui_actions":        responseActions,
		}})
	}
}

// chatUpstream is the provider channel one chat turn actually used. Empty
// fields mean the turn never reached upstream (bad request, no route, all keys
// disabled), matching the relay path's "empty until the upstream call" rule.
type chatUpstream struct {
	provider *model.Provider
	baseURL  string
	key      string
	url      string
}

// writeChatLog records one console-chat turn in 使用记录. Successful turns carry
// the summed usage of every tool step; failed turns are recorded too, so a
// request that never produced a reply still shows up instead of vanishing. The
// upstream channel travels with the row so the detail dialog can name the
// provider key and URL that failed, not just the provider.
func writeChatLog(c *gin.Context, db *gorm.DB, user string, start time.Time, upstream chatUpstream, modelName string, usage chatproto.Result, status, errorMessage string) {
	entry := chatLogEntry(c, db, user, start, upstream, modelName, usage, status, errorMessage)
	if writer := service.Logs(); writer != nil {
		writer.Write(&entry)
	}
}

func chatLogEntry(c *gin.Context, db *gorm.DB, user string, start time.Time, upstream chatUpstream, modelName string, usage chatproto.Result, status, errorMessage string) model.Log {
	entry := model.Log{
		UserID:           user,
		ModelName:        modelName,
		Source:           service.LogSourceAgent,
		Status:           status,
		IP:               c.ClientIP(),
		RequestID:        c.GetString("request_id"),
		UseTime:          int(time.Since(start).Milliseconds()),
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		ErrorMessage:     errorMessage,
		ProviderKey:      upstream.key,
		ProviderBaseURL:  upstream.baseURL,
		UpstreamURL:      upstream.url,
	}
	// A failed turn that already had an upstream channel was the provider's
	// error (transport, HTTP status, empty reply); one logged before a
	// channel was resolved was rejected gateway-side.
	if status == "failed" {
		entry.ErrorOrigin = model.LogErrorOriginLocal
		if upstream.url != "" {
			entry.ErrorOrigin = model.LogErrorOriginUpstream
		}
	}
	if upstream.provider != nil {
		entry.ProviderName = upstream.provider.Name
	}
	if upstream.provider != nil && usage.PromptTokens+usage.CompletionTokens > 0 {
		entry.Quota, entry.Currency = computeQuota(db, quotaRequest{
			provider:  upstream.provider,
			modelName: modelName,
			usage: &relay.UsageInfo{
				PromptTokens:     usage.PromptTokens,
				CompletionTokens: usage.CompletionTokens,
				TotalTokens:      usage.TotalTokens,
			},
		})
		if entry.Currency == "" {
			entry.Currency = service.GetBillingCurrency(db)
		}
	}
	return entry
}

// chatToolCall mirrors the OpenAI tool_calls entry.
type chatToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// chatResponseMessage is one upstream assistant turn: text, or tool calls.
type chatResponseMessage struct {
	Text      string
	Content   json.RawMessage
	ToolCalls []chatToolCall
}

func parseChatResponse(raw []byte) (chatResponseMessage, error) {
	var parsed struct {
		Choices []struct {
			Message struct {
				Content   json.RawMessage `json:"content"`
				ToolCalls []chatToolCall  `json:"tool_calls"`
			} `json:"message"`
			Text string `json:"text"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return chatResponseMessage{}, fmt.Errorf("解析上游响应失败: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return chatResponseMessage{}, errors.New("上游没有返回任何结果")
	}
	choice := parsed.Choices[0]
	text, _ := messageText(choice.Message.Content)
	if text == "" {
		text = choice.Text
	}
	return chatResponseMessage{Text: text, Content: choice.Message.Content, ToolCalls: choice.Message.ToolCalls}, nil
}

// messageText reads the assistant text from a content value that may be a
// plain string or an array of {type,text} parts.
func messageText(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text, nil
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var builder strings.Builder
		for _, part := range parts {
			builder.WriteString(part.Text)
		}
		return builder.String(), nil
	}
	return "", nil
}

func chatTitle(content string) string {
	runes := []rune(strings.TrimSpace(content))
	if len(runes) > chatDefaultTitleRunes {
		runes = runes[:chatDefaultTitleRunes]
	}
	return string(runes)
}

// truncateChatToolResult cuts one tool result on a rune boundary so a single
// long listing cannot push the next request past the model's context window.
func truncateChatToolResult(payload string, maxBytes int) string {
	if len(payload) <= maxBytes {
		return payload
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(payload[cut]) {
		cut--
	}
	return payload[:cut] + "\n…(结果过长，已截断)"
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}
