package middleware

import (
	"log"
	"net/http"
	"runtime"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/hapiy/hapiy/internal/service"
	"github.com/hapiy/hapiy/internal/sysmem"
)

// Overload protection is the last line of defence in front of the forwarding
// endpoints: when the process is out of headroom it answers 503 instead of
// piling more upstream work onto a struggling runtime.
//
// It is mounted on the relay routes only. The dashboard — login in particular —
// must stay reachable when the guard trips, otherwise the only way out is to
// restart the process by hand. The guard also reports its own state through
// OverloadStatus so the UI can explain why requests are failing and offer a
// restart.

// Setting keys (system settings page).
const (
	OverloadEnabledKey    = "overload_enabled"
	OverloadMemoryPctKey  = "overload_memory_percent"
	defaultMemoryPct     = 90
	defaultMaxActiveReqs = 1000
)

type OverloadConfig struct {
	Enabled       bool
	MemThreshold  int // percentage of physical memory
	MaxActiveReqs int // max concurrent requests
}

var defaultOverloadConfig = OverloadConfig{
	Enabled:       true,
	MemThreshold:  defaultMemoryPct,
	MaxActiveReqs: defaultMaxActiveReqs,
}

// overloadConfig holds the live config; requests read it through
// currentOverloadConfig so a settings change applies without a restart.
var overloadConfig atomic.Value

var (
	activeRequests atomic.Int32
	queuedRequests atomic.Int32
	// lastRejectLog throttles the "guard tripped" log line.
	lastRejectLog atomic.Int64
)

func init() {
	overloadConfig.Store(defaultOverloadConfig)
}

// CurrentOverloadConfig returns the config requests are currently judged by.
func CurrentOverloadConfig() OverloadConfig {
	cfg, _ := overloadConfig.Load().(OverloadConfig)
	return cfg
}

// SetOverloadConfig replaces the live config. A zero/negative field falls back
// to the built-in default so a bad setting cannot disable the request cap.
func SetOverloadConfig(cfg OverloadConfig) {
	if cfg.MemThreshold <= 0 || cfg.MemThreshold > 100 {
		cfg.MemThreshold = defaultMemoryPct
	}
	if cfg.MaxActiveReqs <= 0 {
		cfg.MaxActiveReqs = defaultMaxActiveReqs
	}
	overloadConfig.Store(cfg)
}

// LoadOverloadConfig reads the guard's settings from the database. Called at
// startup and after the settings page writes a value.
func LoadOverloadConfig(db *gorm.DB) {
	cfg := defaultOverloadConfig
	if raw, err := service.GetSetting(db, OverloadEnabledKey); err == nil {
		if raw != "" {
			cfg.Enabled = raw != "false" && raw != "0"
		}
	}
	if raw, err := service.GetSetting(db, OverloadMemoryPctKey); err == nil && raw != "" {
		if pct, convErr := strconv.Atoi(raw); convErr == nil {
			cfg.MemThreshold = pct
		}
	}
	SetOverloadConfig(cfg)
}

// OverloadStatus is the guard's own view, used by the dashboard to explain a
// 503 and to offer a restart.
type OverloadStatus struct {
	Enabled          bool   `json:"enabled"`
	Overloaded       bool   `json:"overloaded"`
	Reason           string `json:"reason"`
	MemoryPercent    int    `json:"memory_percent"`
	MemoryThreshold  int    `json:"memory_threshold"`
	HeapInuseBytes   uint64 `json:"heap_inuse_bytes"`
	TotalMemoryBytes uint64 `json:"total_memory_bytes"`
	ActiveRequests   int    `json:"active_requests"`
	MaxActiveReqs    int    `json:"max_active_requests"`
}

// OverloadStatusSnapshot reports the current state without changing anything.
func OverloadStatusSnapshot() OverloadStatus {
	cfg := CurrentOverloadConfig()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	total := sysmem.Total()
	percent := sysmem.PercentOf(m.HeapInuse, total)
	active := int(activeRequests.Load())

	status := OverloadStatus{
		Enabled:          cfg.Enabled,
		MemoryPercent:    percent,
		MemoryThreshold:  cfg.MemThreshold,
		HeapInuseBytes:   m.HeapInuse,
		TotalMemoryBytes: total,
		ActiveRequests:   active,
		MaxActiveReqs:    cfg.MaxActiveReqs,
	}
	if !cfg.Enabled {
		return status
	}
	switch {
	case active >= cfg.MaxActiveReqs:
		status.Overloaded = true
		status.Reason = "too_many_active_requests"
	case total > 0 && percent > cfg.MemThreshold:
		status.Overloaded = true
		status.Reason = "memory_threshold_exceeded"
	}
	return status
}

// OverloadProtection returns a handler that answers 503 while the guard's
// thresholds are exceeded. A nil cfg means "use the live config" (the one the
// settings page controls).
func OverloadProtection(cfg *OverloadConfig) gin.HandlerFunc {
	resolve := CurrentOverloadConfig
	if cfg != nil {
		fixed := *cfg
		resolve = func() OverloadConfig { return fixed }
	}

	return func(c *gin.Context) {
		cfg := resolve()
		if !cfg.Enabled {
			c.Next()
			return
		}

		active := activeRequests.Load()
		if active >= int32(cfg.MaxActiveReqs) {
			rejectOverload(c, "too many active requests", active)
			return
		}

		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		if percent := sysmem.PercentOf(m.HeapInuse, sysmem.Total()); percent > cfg.MemThreshold {
			rejectOverload(c, "memory threshold exceeded", active)
			return
		}

		activeRequests.Add(1)
		defer activeRequests.Add(-1)

		c.Next()
	}
}

// rejectOverload answers 503 and leaves one log line per minute so a tripped
// guard shows up in hapiy.log instead of only as a bare status code.
func rejectOverload(c *gin.Context, reason string, active int32) {
	logReject(reason, active)
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"error": gin.H{
			"message": "server overloaded: " + reason,
			"type":    "overloaded",
		},
	})
	c.Abort()
}

func logReject(reason string, active int32) {
	now := time.Now().Unix()
	last := lastRejectLog.Load()
	if now-last < 60 || !lastRejectLog.CompareAndSwap(last, now) {
		return
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	cfg := CurrentOverloadConfig()
	log.Printf("overload: rejecting relay requests (%s, heap_inuse=%dMiB threshold=%d%% active=%d)",
		reason, m.HeapInuse/(1024*1024), cfg.MemThreshold, active)
}

// GetActiveRequests returns current active request count
func GetActiveRequests() int {
	return int(activeRequests.Load())
}

// GetQueuedRequests returns current queued request count
func GetQueuedRequests() int {
	return int(queuedRequests.Load())
}
