package common

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hapiy/hapiy/internal/sysmem"
)

// Metrics provides lock-free performance metrics collection.
// Reference: New API pkg/perf_metrics - sync.Map + atomic hot path, zero locks.
type Metrics struct {
	requestsTotal   atomic.Int64
	requestsSuccess atomic.Int64
	requestsFailed  atomic.Int64
	activeRequests  atomic.Int64
	queuedRequests  atomic.Int64
	totalLatencyMs  atomic.Int64
	totalTokens     atomic.Int64

	// Per-model counters via sync.Map (no lock on hot path)
	modelCounters sync.Map // map[string]*modelCounter

	// Active request entries keyed by requestID (string) -> *ActiveRequest.
	// Stored pointers are immutable: EndRequest replaces the pointer with a
	// copy (copy-on-write) instead of mutating the shared value.
	activeEntries sync.Map

	// requestCancels maps requestID -> *requestCancelEntry so the dashboard
	// kill endpoint can abort an in-flight request by cancelling the context
	// the relay handler registered under that ID.
	requestCancels sync.Map

	// retentionMinutes keeps finished request entries visible for this many
	// minutes after they end (0 = evict immediately). Configurable at runtime.
	// A float64 (not an int64) because sub-minute retentions such as 30s are
	// valid. Guarded by retentionMu; write frequency is negligible.
	retentionMinutes float64
	retentionMu      sync.Mutex

	startTime time.Time
}

type modelCounter struct {
	requests atomic.Int64
	tokens   atomic.Int64
	latency  atomic.Int64
}

// ActiveRequest describes an in-flight request for the monitoring API.
// EndTime is nil while the request is running and set when it finishes.
// Stage/ChunkCount/BytesReceived describe live progress for in-flight
// requests and are refreshed periodically by the relay handler.
type ActiveRequest struct {
	RequestID  string `json:"request_id"`
	Model      string `json:"model"`
	TokenName  string `json:"token_name"`
	UserID     string `json:"user_id"`
	Provider   string `json:"provider"`
	ProviderID string `json:"provider_id"`
	// KeyIndex / BaseURLIndex identify the provider channel currently serving
	// the request; -1 until dispatch resolves one.
	KeyIndex      int        `json:"key_index"`
	BaseURLIndex  int        `json:"base_url_index"`
	Source        string     `json:"source"`
	Stream        bool       `json:"stream"`
	StartTime     time.Time  `json:"start_time"`
	ElapsedMs     int64      `json:"elapsed_ms"`
	FirstByteMs   *int64     `json:"first_byte_ms,omitempty"`
	EndTime       *time.Time `json:"end_time"`
	Outcome       string     `json:"outcome"`
	Stage         string     `json:"stage"`
	ChunkCount    int64      `json:"chunk_count"`
	BytesReceived int64      `json:"bytes_received"`
	// Token usage is filled in as soon as the upstream reports it (live
	// streams that carry usage mid-stream, or the final response usage) and
	// stays on the entry after the request ends so the retention window can
	// still show tokens and speed.
	PromptTokens     int      `json:"prompt_tokens"`
	CompletionTokens int      `json:"completion_tokens"`
	TotalTokens      int      `json:"total_tokens"`
	CacheWriteTokens int      `json:"cache_write_tokens"`
	CacheReadTokens  int      `json:"cache_read_tokens"`
	PathNodeIds      []string `json:"path_node_ids"`
	AffinityReuse    string   `json:"affinity_reuse"`
}

var globalMetrics = NewMetrics()

func NewMetrics() *Metrics {
	m := &Metrics{startTime: time.Now()}
	m.retentionMinutes = 5
	return m
}

// SetRetentionMinutes updates how long finished requests stay visible.
// 0 evicts finished requests immediately.
func (m *Metrics) SetRetentionMinutes(minutes float64) {
	m.retentionMu.Lock()
	m.retentionMinutes = minutes
	m.retentionMu.Unlock()
}

func (m *Metrics) RetentionMinutes() float64 {
	m.retentionMu.Lock()
	defer m.retentionMu.Unlock()
	return m.retentionMinutes
}

func Global() *Metrics {
	return globalMetrics
}

// BeginRequest marks the start of a request. Returns nothing; call EndRequest when done.
func (m *Metrics) BeginRequest() {
	m.requestsTotal.Add(1)
	m.activeRequests.Add(1)
}

// TrackActiveRequest records an in-flight request entry keyed by its requestID.
// Call EndRequest (with the same requestID) to remove it when the request finishes.
func (m *Metrics) TrackActiveRequest(req ActiveRequest) {
	m.activeEntries.Store(req.RequestID, &req)
}

// requestCancelEntry pairs a request's context cancel func with a flag set by
// the kill endpoint. killed is set before cancel() runs so the relay handler
// can classify the outcome as "killed" instead of a generic upstream error.
type requestCancelEntry struct {
	cancel context.CancelFunc
	killed atomic.Bool
}

// TrackCancel registers the cancel func a request's context will be cancelled
// with when the dashboard kills it. The relay handler registers right before
// the upstream call and clears it via ClearCancel when the handler returns.
func (m *Metrics) TrackCancel(requestID string, cancel context.CancelFunc) {
	if requestID == "" || cancel == nil {
		return
	}
	m.requestCancels.Store(requestID, &requestCancelEntry{cancel: cancel})
}

// CancelRequest kills an in-flight request: it marks the entry killed and
// invokes the registered cancel func, aborting the upstream request (and any
// concurrency-gate wait). Returns false when no in-flight entry exists (the
// request already finished or never reached the relay stage).
func (m *Metrics) CancelRequest(requestID string) bool {
	if requestID == "" {
		return false
	}
	v, ok := m.requestCancels.Load(requestID)
	if !ok {
		return false
	}
	entry := v.(*requestCancelEntry)
	entry.killed.Store(true)
	entry.cancel()
	return true
}

// ClearCancel unregisters a request's cancel entry once its handler returns.
func (m *Metrics) ClearCancel(requestID string) {
	m.requestCancels.Delete(requestID)
}

// WasKilled reports whether the request's cancel entry was marked by the kill
// endpoint. Safe to call after CancelRequest deleted nothing: entries are only
// removed by ClearCancel when the handler completes.
func (m *Metrics) WasKilled(requestID string) bool {
	if requestID == "" {
		return false
	}
	v, ok := m.requestCancels.Load(requestID)
	return ok && v.(*requestCancelEntry).killed.Load()
}

// UpdateActiveRequestProgress refreshes the live progress fields (stage, chunk
// count, bytes received) of an in-flight request. The stored entry is replaced
// copy-on-write; no progress fields are touched when the request has finished.
func (m *Metrics) UpdateActiveRequestProgress(requestID, stage string, chunks, bytesReceived int64) {
	if requestID == "" {
		return
	}
	v, ok := m.activeEntries.Load(requestID)
	if !ok {
		return
	}
	req := *v.(*ActiveRequest)
	if req.EndTime != nil {
		return
	}
	req.Stage = stage
	req.ChunkCount = chunks
	req.BytesReceived = bytesReceived
	m.activeEntries.Store(requestID, &req)
}

// UpdateActiveRequestUsage records token usage on an in-flight request entry.
// The relay handler calls it when a streamed response yields usage before the
// request ends and again with the final usage; finished entries are left
// alone because EndRequest has already kept the values copied in.
func (m *Metrics) UpdateActiveRequestUsage(requestID string, promptTokens, completionTokens, cacheWriteTokens, cacheReadTokens int) {
	if requestID == "" {
		return
	}
	v, ok := m.activeEntries.Load(requestID)
	if !ok {
		return
	}
	req := *v.(*ActiveRequest)
	if req.EndTime != nil {
		return
	}
	req.PromptTokens = promptTokens
	req.CompletionTokens = completionTokens
	req.TotalTokens = promptTokens + completionTokens
	req.CacheWriteTokens = cacheWriteTokens
	req.CacheReadTokens = cacheReadTokens
	m.activeEntries.Store(requestID, &req)
}

// UpdateActiveRequestFirstByte records the first-byte latency (ms) for an
// in-flight request entry once the first upstream body byte is received.
// Negative values (first byte never arrived) are ignored.
func (m *Metrics) UpdateActiveRequestFirstByte(requestID string, firstByteMs int64) {
	if requestID == "" || firstByteMs < 0 {
		return
	}
	v, ok := m.activeEntries.Load(requestID)
	if !ok {
		return
	}
	req := *v.(*ActiveRequest)
	if req.EndTime != nil {
		return
	}
	ms := firstByteMs
	req.FirstByteMs = &ms
	m.activeEntries.Store(requestID, &req)
}

// UpdateActiveRequestAffinity records the channel-affinity outcome on an
// in-flight request entry. Like the progress updaters it leaves finished
// entries alone: the usage log (not the live card) is their source of truth.
func (m *Metrics) UpdateActiveRequestAffinity(requestID, state string) {
	if requestID == "" || state == "" {
		return
	}
	v, ok := m.activeEntries.Load(requestID)
	if !ok {
		return
	}
	req := *v.(*ActiveRequest)
	if req.EndTime != nil {
		return
	}
	req.AffinityReuse = state
	m.activeEntries.Store(requestID, &req)
}

// UpdateActiveRequestChannel records the provider channel (key/base URL
// indices) an in-flight request is currently using. The engine calls it right
// before each upstream attempt, so the balanced key/base URL strategies see an
// up-to-date load. Finished entries are left alone.
func (m *Metrics) UpdateActiveRequestChannel(requestID string, keyIndex, baseURLIndex int) {
	if requestID == "" {
		return
	}
	v, ok := m.activeEntries.Load(requestID)
	if !ok {
		return
	}
	req := *v.(*ActiveRequest)
	if req.EndTime != nil {
		return
	}
	req.KeyIndex = keyIndex
	req.BaseURLIndex = baseURLIndex
	m.activeEntries.Store(requestID, &req)
}

// EndRequest records completion of a request. The active entry (if any) is
// kept with its EndTime set so the monitoring API can show finished requests
// for the configured retention period. Outcome classifies how it ended:
// completed | upstream_error | client_disconnected | queued_rejected |
// invalid_request | failed.
func (m *Metrics) EndRequest(requestID, model string, success bool, latencyMs int64, tokens int64, outcome string) {
	m.activeRequests.Add(-1)
	m.totalLatencyMs.Add(latencyMs)
	m.totalTokens.Add(tokens)

	if requestID != "" {
		if v, ok := m.activeEntries.Load(requestID); ok {
			req := *v.(*ActiveRequest)
			now := time.Now()
			req.EndTime = &now
			req.Outcome = outcome
			m.activeEntries.Store(requestID, &req)
		}
	}

	if success {
		m.requestsSuccess.Add(1)
	} else {
		m.requestsFailed.Add(1)
	}

	if model != "" {
		v, _ := m.modelCounters.LoadOrStore(model, &modelCounter{})
		mc := v.(*modelCounter)
		mc.requests.Add(1)
		mc.tokens.Add(tokens)
		mc.latency.Add(latencyMs)
	}
}

// evictExpired removes finished entries whose EndTime has passed the
// configured retention window.
func (m *Metrics) evictExpired(retention time.Duration) {
	cutoff := time.Now().Add(-retention)
	var stale []string
	m.activeEntries.Range(func(k, v interface{}) bool {
		req := v.(*ActiveRequest)
		if req.EndTime != nil && req.EndTime.Before(cutoff) {
			stale = append(stale, req.RequestID)
		}
		return true
	})
	for _, id := range stale {
		m.activeEntries.Delete(id)
	}
}

// ActiveRequests returns a snapshot of all visible request entries (in-flight
// plus finished ones still within the retention window), evicting expired
// entries first. ElapsedMs is the total duration for finished requests.
func (m *Metrics) ActiveRequests() []ActiveRequest {
	m.evictExpired(time.Duration(m.RetentionMinutes()) * time.Minute)
	now := time.Now()
	out := make([]ActiveRequest, 0)
	m.activeEntries.Range(func(k, v interface{}) bool {
		req := *v.(*ActiveRequest)
		if req.EndTime != nil {
			req.ElapsedMs = req.EndTime.Sub(req.StartTime).Milliseconds()
		} else {
			req.ElapsedMs = now.Sub(req.StartTime).Milliseconds()
		}
		out = append(out, req)
		return true
	})
	return out
}

// ProviderInFlight returns how many in-flight requests are currently bound to
// providerID. Finished entries kept for the retention window are not counted.
// The provider slot's balanced strategy uses it to prefer the idlest provider.
func (m *Metrics) ProviderInFlight(providerID string) int {
	if providerID == "" {
		return 0
	}
	n := 0
	m.activeEntries.Range(func(_, v interface{}) bool {
		req := v.(*ActiveRequest)
		if req.EndTime == nil && req.ProviderID == providerID {
			n++
		}
		return true
	})
	return n
}

// KeyInFlight returns how many in-flight requests of providerID currently use
// the key at keyIndex. The provider's balanced key strategy uses it to prefer
// the idlest key.
func (m *Metrics) KeyInFlight(providerID string, keyIndex int) int {
	if keyIndex < 0 {
		return 0
	}
	return m.channelInFlight(providerID, func(req *ActiveRequest) bool {
		return req.KeyIndex == keyIndex
	})
}

// BaseURLInFlight returns how many in-flight requests of providerID currently
// use the base URL at baseURLIndex. The provider's balanced base URL strategy
// uses it to prefer the idlest base URL.
func (m *Metrics) BaseURLInFlight(providerID string, baseURLIndex int) int {
	if baseURLIndex < 0 {
		return 0
	}
	return m.channelInFlight(providerID, func(req *ActiveRequest) bool {
		return req.BaseURLIndex == baseURLIndex
	})
}

func (m *Metrics) channelInFlight(providerID string, match func(*ActiveRequest) bool) int {
	if providerID == "" {
		return 0
	}
	n := 0
	m.activeEntries.Range(func(_, v interface{}) bool {
		req := v.(*ActiveRequest)
		if req.EndTime == nil && req.ProviderID == providerID && match(req) {
			n++
		}
		return true
	})
	return n
}

// StartEvictionLoop periodically removes expired finished entries so the map
// cannot grow unbounded while nobody is polling the monitoring API. The
// returned function stops the loop.
func (m *Metrics) StartEvictionLoop(interval time.Duration) func() {
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				m.evictExpired(time.Duration(m.RetentionMinutes()) * time.Minute)
			case <-stop:
				return
			}
		}
	}()
	return func() { close(stop) }
}

// IncQueued / DecQueued track queued requests for concurrency control.
func (m *Metrics) IncQueued() { m.queuedRequests.Add(1) }
func (m *Metrics) DecQueued() { m.queuedRequests.Add(-1) }

// Snapshot returns current metric values.
type Snapshot struct {
	UptimeSeconds   int64            `json:"uptime_seconds"`
	RequestsTotal   int64            `json:"requests_total"`
	RequestsSuccess int64            `json:"requests_success"`
	RequestsFailed  int64            `json:"requests_failed"`
	ActiveRequests  int64            `json:"active_requests"`
	QueuedRequests  int64            `json:"queued_requests"`
	AvgLatencyMs    int64            `json:"avg_latency_ms"`
	TotalTokens     int64            `json:"total_tokens"`
	Models          map[string]int64 `json:"models"`
	// Memory figures exist to make a future "why did it get slow / why is it
	// rejecting requests" answerable from /metrics instead of guesswork.
	HeapInuseBytes   uint64 `json:"heap_inuse_bytes"`
	HeapAllocBytes   uint64 `json:"heap_alloc_bytes"`
	SysBytes         uint64 `json:"sys_bytes"`
	Goroutines       int    `json:"goroutines"`
	TotalMemoryBytes uint64 `json:"total_memory_bytes"`
	MemoryPercent    int    `json:"memory_percent"`
}

func (m *Metrics) Snapshot() Snapshot {
	total := m.requestsTotal.Load()
	var avg int64
	if total > 0 {
		avg = m.totalLatencyMs.Load() / total
	}

	models := make(map[string]int64)
	m.modelCounters.Range(func(k, v interface{}) bool {
		models[k.(string)] = v.(*modelCounter).requests.Load()
		return true
	})

	var memStats runtime.MemStats
	runtime.ReadMemStats(&memStats)
	totalMemory := sysmem.Total()

	return Snapshot{
		UptimeSeconds:    int64(time.Since(m.startTime).Seconds()),
		RequestsTotal:    total,
		RequestsSuccess:  m.requestsSuccess.Load(),
		RequestsFailed:   m.requestsFailed.Load(),
		ActiveRequests:   m.activeRequests.Load(),
		QueuedRequests:   m.queuedRequests.Load(),
		AvgLatencyMs:     avg,
		TotalTokens:      m.totalTokens.Load(),
		Models:           models,
		HeapInuseBytes:   memStats.HeapInuse,
		HeapAllocBytes:   memStats.HeapAlloc,
		SysBytes:         memStats.Sys,
		Goroutines:       runtime.NumGoroutine(),
		TotalMemoryBytes: totalMemory,
		MemoryPercent:    sysmem.PercentOf(memStats.HeapInuse, totalMemory),
	}
}
