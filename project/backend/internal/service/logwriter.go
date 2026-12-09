package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/model"
	"gorm.io/gorm"
)

// LogWriter batches log writes to reduce database pressure.
// Reference: New API model/utils.go - accumulate in memory map, merge to DB every 5s.
type LogWriter struct {
	db       *gorm.DB
	mu       sync.Mutex
	pending  []*model.Log
	ticker   *time.Ticker
	stopCh   chan struct{}
	doneCh   chan struct{}
	flushSec int
}

var globalLogWriter *LogWriter
var logWriterOnce sync.Once

// InitLogWriter initializes the global batched log writer.
func InitLogWriter(db *gorm.DB) {
	logWriterOnce.Do(func() {
		globalLogWriter = &LogWriter{
			db:       db,
			pending:  make([]*model.Log, 0, 128),
			ticker:   time.NewTicker(5 * time.Second),
			stopCh:   make(chan struct{}),
			doneCh:   make(chan struct{}),
			flushSec: 5,
		}
		go globalLogWriter.loop()
	})
}

// Logs returns the global log writer. Must call InitLogWriter first.
func Logs() *LogWriter {
	return globalLogWriter
}

// Write queues a log entry for batched insertion. Non-blocking on hot path.
func (w *LogWriter) Write(entry *model.Log) {
	w.mu.Lock()
	w.pending = append(w.pending, entry)
	shouldFlush := len(w.pending) >= 500
	w.mu.Unlock()

	if shouldFlush {
		go w.Flush()
	}
}

func (w *LogWriter) loop() {
	defer close(w.doneCh)
	for {
		select {
		case <-w.ticker.C:
			w.Flush()
		case <-w.stopCh:
			w.Flush()
			return
		}
	}
}

// Flush writes all pending logs to the database in one batch, then
// records the same flush's aggregates twice: atomically upserted into
// usage_counters (lifetime totals) and appended as one time-stamped row
// into usage_stats (the 活动监视 page's per-batch stats history).
// Aggregates are computed from the in-memory batch — no extra DB
// reads. Historical log data is NOT back-filled; the counter
// intentionally reflects only what this writer has flushed since the
// last counter reset (counters and logs are decoupled).
func (w *LogWriter) Flush() {
	w.mu.Lock()
	if len(w.pending) == 0 {
		w.mu.Unlock()
		return
	}
	batch := w.pending
	w.pending = make([]*model.Log, 0, 128)
	w.mu.Unlock()

	// Batch insert; GORM creates a multi-row INSERT
	if err := w.db.CreateInBatches(batch, 100).Error; err != nil {
		// On failure, log to stdout as fallback; do not re-queue to avoid infinite growth
		println("logwriter: batch insert failed:", err.Error())
		return
	}

	// Aggregate the same batch in memory. Channel/management event rows
	// (Status == "") are excluded from usage stats.
	var (
		reqCount       int64
		succCount      int64
		failCount      int64
		interruptCount int64
		totalTokens    int64
		promptTokens   int64
		totalCost      float64
		cacheHit       int64
		cacheMiss      int64
		totalMs        int64
	)
	for _, l := range batch {
		switch l.Status {
		case "":
			// Event row — skip.
			continue
		case "success", "interrupted":
			// 中断（客户端断开/掐断）既不算成功也不算失败，但已消耗的
			// token/费用与耗时仍计入总量。
			if l.Status == "success" {
				succCount++
			} else {
				interruptCount++
			}
			totalTokens += int64(l.PromptTokens + l.CompletionTokens)
			promptTokens += int64(l.PromptTokens)
			cacheHit += int64(l.PromptCacheHitTokens)
			cacheMiss += int64(l.PromptCacheMissTokens)
			totalMs += int64(l.UseTime)
			totalCost += l.Quota
		case "failed":
			failCount++
		}
		reqCount++
	}

	if reqCount == 0 {
		return
	}

	// SQLite UPSERT into row id=1. Counter only advances after the log
	// batch insert succeeds, keeping the two stores in sync.
	err := w.db.Exec(`
		INSERT INTO usage_counters
			(id, total_requests, success_count, failed_count, interrupted_count, total_tokens, prompt_tokens, total_cost, cache_hit_tokens, cache_miss_tokens, total_use_time_ms, updated_at)
		VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			total_requests    = total_requests    + excluded.total_requests,
			success_count     = success_count     + excluded.success_count,
			failed_count      = failed_count      + excluded.failed_count,
			interrupted_count = interrupted_count + excluded.interrupted_count,
			total_tokens      = total_tokens      + excluded.total_tokens,
			prompt_tokens     = prompt_tokens     + excluded.prompt_tokens,
			total_cost        = total_cost        + excluded.total_cost,
			cache_hit_tokens  = cache_hit_tokens  + excluded.cache_hit_tokens,
			cache_miss_tokens = cache_miss_tokens + excluded.cache_miss_tokens,
			total_use_time_ms = total_use_time_ms + excluded.total_use_time_ms,
			updated_at        = excluded.updated_at
	`, reqCount, succCount, failCount, interruptCount, totalTokens, promptTokens, totalCost, cacheHit, cacheMiss, totalMs, time.Now()).Error
	if err != nil {
		println("logwriter: usage counter upsert failed:", err.Error())
	}

	// Append the same aggregates as one time-stamped usage_stats row so
	// 活动监视 can aggregate by time window without touching the logs
	// table. Written right after the counter upsert so both stores stay
	// in lockstep; a failure here is logged, not retried.
	if err := w.db.Create(&model.UsageStat{
		TotalRequests:    reqCount,
		SuccessCount:     succCount,
		FailedCount:      failCount,
		InterruptedCount: interruptCount,
		TotalTokens:      totalTokens,
		PromptTokens:     promptTokens,
		TotalCost:        totalCost,
		CacheHitTokens:   cacheHit,
		CacheMissTokens:  cacheMiss,
		TotalUseTimeMs:   totalMs,
		CreatedAt:        time.Now(),
	}).Error; err != nil {
		println("logwriter: usage stat insert failed:", err.Error())
	}
}

// Stop flushes remaining logs and stops the background loop.
func (w *LogWriter) Stop() {
	close(w.stopCh)
	<-w.doneCh
}

// LogRelayFailureInput is the argument bag for LogRelayFailure. Every
// caller — the relay handler, the token-auth middleware — passes the
// fields it can produce and leaves the rest zero-valued.
type LogRelayFailureInput struct {
	UserID        string
	TokenName     string
	ProviderName  string
	ModelName     string
	RequestID     string
	IP            string
	DownstreamURL string
	UseTimeMs     int
	Error         error
	// Source is the ingress source mark (e.g. "__opencode") recorded on the
	// usage row; empty leaves the column blank.
	Source string
	// Origin is model.LogErrorOriginLocal / Upstream. Empty defaults to
	// local: the callers that don't classify are token rejections and
	// request-parsing failures, which never reached an upstream.
	Origin string
}

// sourceMarkContextKey is the gin context key carrying the 来源标记 captured
// from the `/proxy/__<source>` prefix. The mark travels in the gin context —
// never as an injected request header — so the gateway never modifies the
// request the client sent.
const sourceMarkContextKey = "hapiy_source_mark"

// proxyIngressContextKey flags that the request arrived through the `/proxy`
// ingress (bare or marked). RequestURL uses it to rebuild the client URL with
// the /proxy prefix even when no source mark is present.
const proxyIngressContextKey = "hapiy_proxy_ingress"

// SetProxyIngress records that this request arrived through /proxy.
func SetProxyIngress(c *gin.Context) {
	if c == nil {
		return
	}
	c.Set(proxyIngressContextKey, true)
}

// ProxyIngress reports whether the request arrived through /proxy.
func ProxyIngress(c *gin.Context) bool {
	if c == nil {
		return false
	}
	if v, ok := c.Get(proxyIngressContextKey); ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

// SetSourceMark records the source mark ("__<name>") for this request. The
// proxy prefix middleware calls it once per relayed request.
func SetSourceMark(c *gin.Context, mark string) {
	if c == nil || mark == "" {
		return
	}
	c.Set(sourceMarkContextKey, mark)
}

// SourceMark returns the source mark recorded for this request; empty when
// the request bypassed the `/proxy/__<source>` prefix.
func SourceMark(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if v, ok := c.Get(sourceMarkContextKey); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	return ""
}

// RequestURL rebuilds the gateway-side URL the caller used from the
// request's scheme/host plus the source-marked proxy prefix and the request
// path. sourceMark is the 来源标记 (e.g. "__macOpenchamber") returned by
// SourceMark(c); pass "" for the direct /v1 entry. Falls back to the bare
// path when no host is known. Feeds the 使用记录 详情页's 下游 URL.
func RequestURL(c *gin.Context, sourceMark, path string) string {
	if path == "" {
		return ""
	}
	scheme := "http"
	if c.Request.TLS != nil {
		scheme = "https"
	}
	if forwarded := strings.TrimSpace(c.GetHeader("X-Forwarded-Proto")); forwarded != "" {
		scheme = forwarded
	}
	host := strings.TrimSpace(c.GetHeader("X-Forwarded-Host"))
	if host == "" {
		host = c.Request.Host
	}
	prefix := ""
	if ProxyIngress(c) {
		// The client reached hapiy through /proxy (bare or __<source>-marked).
		prefix = "/proxy"
		if sourceMark != "" {
			prefix += "/" + sourceMark
		}
	} else if sourceMark != "" {
		prefix = "/proxy/" + sourceMark
	}
	if host == "" {
		return prefix + path
	}
	return scheme + "://" + host + prefix + path
}

// LogRelayFailure queues a single "failed" log row for batched insertion.
// No-op when the log writer is not yet initialised or Error is nil —
// callers can fire it unconditionally without guarding for boot order.
// Used by both the relay handler and the token-auth middleware so every
// rejected request shows up in the logs table.
func LogRelayFailure(in LogRelayFailureInput) {
	if globalLogWriter == nil || in.Error == nil {
		return
	}
	origin := in.Origin
	if origin == "" {
		origin = model.LogErrorOriginLocal
	}
	globalLogWriter.Write(&model.Log{
		UserID:        in.UserID,
		TokenName:     in.TokenName,
		ProviderName:  in.ProviderName,
		ModelName:     in.ModelName,
		Source:        in.Source,
		Status:        "failed",
		ErrorOrigin:   origin,
		IP:            in.IP,
		RequestID:     in.RequestID,
		DownstreamURL: in.DownstreamURL,
		ErrorMessage:  in.Error.Error(),
		UseTime:       in.UseTimeMs,
	})
}

// Channel/management event sources written into the usage-logs table by
// the "使用记录" feature. Source carries the Chinese event type label.
const (
	LogSourceChannelDisabled        = "故障转移"
	LogSourceChannelDisabledManual  = "手动禁用"
	LogSourceChannelRecoveredAuto   = "自动恢复"
	LogSourceChannelRecoveredManual = "手动恢复"
	LogSourceSystemAdmin            = "系统管理"
	// LogSourceAgent marks traffic from the built-in assistant. Gateway turns
	// carry it as an ingress source mark; 直连 turns write it directly. It is
	// not an event row: successful turns count towards usage stats.
	LogSourceAgent = "__内置助手"
)

// LogSourceUnmarked is the dashboard filter sentinel for "no source mark":
// rows whose source column is empty/NULL. A real source can never equal this
// value because it starts with "__" and carries the literal marker.
const LogSourceUnmarked = "__unmarked__"

// MigrateLogSources renames historical log-source marks after a source
// rename. The source value is stored verbatim in the logs column, so an
// event-type rename must rewrite old rows or dashboards fail to group
// them under the new label. Idempotent: only touches the legacy value.
func MigrateLogSources(db *gorm.DB) error {
	result := db.Model(&model.Log{}).
		Where("source = ?", "自动禁用").
		Update("source", LogSourceChannelDisabled)
	if result.Error != nil {
		return fmt.Errorf("rename legacy 自动禁用 log sources: %w", result.Error)
	}
	if result.RowsAffected > 0 {
		log.Printf("migrated %d log rows from source 自动禁用 to 故障转移", result.RowsAffected)
	}
	agent := db.Model(&model.Log{}).
		Where("source IN ?", []string{"内置Agent", "内置助手"}).
		Update("source", LogSourceAgent)
	if agent.Error != nil {
		return fmt.Errorf("rename legacy assistant log sources: %w", agent.Error)
	}
	if agent.RowsAffected > 0 {
		log.Printf("migrated %d log rows to source %s", agent.RowsAffected, LogSourceAgent)
	}
	return nil
}

// MigrateLogErrorOrigins backfills the error_origin column for failed rows
// written before it existed. The dashboard then shows hapiy 报错 / 上游报错
// instead of the plain 报错 on old data. A failure that recorded an upstream
// URL reached the upstream (or tried to, for transport errors), so it is
// upstream; everything else was rejected or failed gateway-side. Idempotent:
// only touches failed rows whose origin is still empty.
func MigrateLogErrorOrigins(db *gorm.DB) error {
	upstream := db.Model(&model.Log{}).
		Where("status = ? AND (error_origin IS NULL OR error_origin = '') AND COALESCE(upstream_url, '') != ''", "failed").
		Update("error_origin", model.LogErrorOriginUpstream)
	if upstream.Error != nil {
		return fmt.Errorf("backfill upstream log error origins: %w", upstream.Error)
	}
	local := db.Model(&model.Log{}).
		Where("status = ? AND (error_origin IS NULL OR error_origin = '')", "failed").
		Update("error_origin", model.LogErrorOriginLocal)
	if local.Error != nil {
		return fmt.Errorf("backfill local log error origins: %w", local.Error)
	}
	if upstream.RowsAffected+local.RowsAffected > 0 {
		log.Printf("migrated %d log rows to error origins (%d upstream, %d local)",
			upstream.RowsAffected+local.RowsAffected, upstream.RowsAffected, local.RowsAffected)
	}
	return nil
}

// DimensionLabel maps a failover dimension key to its display label.
// Unknown dimensions are returned verbatim.
func DimensionLabel(dimension string) string {
	switch dimension {
	case "provider":
		return "供应商"
	case "base_url":
		return "BaseURL"
	case "key":
		return "Key"
	}
	return dimension
}

// ChannelEventMessage builds the event description for a channel
// disable/recover event. The provider dimension (or an empty value) is
// described by the label alone; otherwise the value is appended, e.g.
// "Key：sk-xxx".
func ChannelEventMessage(dimension, value string) string {
	label := DimensionLabel(dimension)
	if dimension == "provider" || value == "" {
		return label
	}
	return label + "：" + value
}

// LogEvent queues a channel/management event row for batched
// insertion. No-op when the log writer is not yet initialised, so
// callers can fire it unconditionally without guarding for boot order.
// detail is a free-text, multi-line explanation of why the event
// fired (matched rule + condition, probe outcome, action kind, etc.);
// pass "" when the message alone is enough.
func LogEvent(source, providerName, message, detail string) {
	if globalLogWriter == nil {
		return
	}
	globalLogWriter.Write(&model.Log{
		Source:       source,
		ProviderName: providerName,
		ErrorMessage: message,
		EventDetail:  detail,
		Status:       "",
	})
}

// ExtractModelFromRequestBody reads c.Request.Body to extract the JSON
// "model" field, then replaces the body with a fresh reader so the
// downstream handler can re-read the same bytes. Returns "" on any
// error (no body, read failure, malformed JSON, missing model field) —
// logging the failed request must never block the rejection path.
func ExtractModelFromRequestBody(c *gin.Context) string {
	if c == nil || c.Request == nil || c.Request.Body == nil {
		return ""
	}
	bodyBytes, err := io.ReadAll(c.Request.Body)
	if err != nil {
		return ""
	}
	c.Request.Body = io.NopCloser(bytes.NewBuffer(bodyBytes))
	var probe struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(bodyBytes, &probe); err != nil {
		return ""
	}
	return probe.Model
}
