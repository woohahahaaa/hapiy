package handler

// system.go — the dashboard's view of the overload guard plus a restart the
// user can trigger from the browser. The guard only ever blocks relay traffic,
// so this page (and login) stays reachable while it is tripped.

import (
	"net/http"
	"runtime/metrics"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/hapiy/hapiy/internal/common"
	"github.com/hapiy/hapiy/internal/daemon"
	"github.com/hapiy/hapiy/internal/middleware"
	"github.com/hapiy/hapiy/internal/version"
)

// SystemStatusHandler serves GET /v1/dashboard/system/status: the guard's live
// state plus the runtime soft memory limit, so the UI can explain a 503.
func SystemStatusHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		snapshot := common.Global().Snapshot()
		c.JSON(http.StatusOK, gin.H{"data": gin.H{
			"overload":           middleware.OverloadStatusSnapshot(),
			"memory_limit_bytes": goMemLimit(),
			"version":            version.Version,
			"uptime_seconds":     snapshot.UptimeSeconds,
		}})
	}
}

// SystemRestartHandler serves POST /v1/dashboard/system/restart. The response
// goes out first; the process then exits into the supervisor (or re-execs
// itself when nothing is watching), which is what clears a high-water mark.
func SystemRestartHandler() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.JSON(http.StatusOK, gin.H{"data": gin.H{
			"ok":      true,
			"message": "后端服务重启中，约 2 秒后恢复",
		}})
		go func() {
			time.Sleep(300 * time.Millisecond)
			daemon.RestartForUpgrade(resolveExePath())
		}()
	}
}

// goMemLimit reads /gc/gomemlimit:bytes — the runtime's soft memory limit.
func goMemLimit() uint64 {
	samples := []metrics.Sample{{Name: "/gc/gomemlimit:bytes"}}
	metrics.Read(samples)
	return samples[0].Value.Uint64()
}
