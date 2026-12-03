package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// The status endpoint is what the banner and the settings card read; it must
// answer without a database and carry the guard's config.
func TestSystemStatusHandlerReportsGuard(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/system/status", SystemStatusHandler())

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/system/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", w.Code, w.Body.String())
	}

	var body struct {
		Data struct {
			Overload struct {
				Enabled          bool   `json:"enabled"`
				Overloaded       bool   `json:"overloaded"`
				MemoryThreshold  int    `json:"memory_threshold"`
				MaxActiveReqs    int    `json:"max_active_requests"`
				HeapInuseBytes   uint64 `json:"heap_inuse_bytes"`
				TotalMemoryBytes uint64 `json:"total_memory_bytes"`
			} `json:"overload"`
			MemoryLimitBytes uint64 `json:"memory_limit_bytes"`
			Version          string `json:"version"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if body.Data.Overload.MemoryThreshold <= 0 {
		t.Fatalf("guard threshold missing: %+v", body.Data.Overload)
	}
	if body.Data.Overload.MaxActiveReqs <= 0 {
		t.Fatalf("active request cap missing: %+v", body.Data.Overload)
	}
	if body.Data.Overload.TotalMemoryBytes == 0 {
		t.Log("physical memory unknown on this platform")
	}
	if body.Data.Version == "" {
		t.Fatalf("version missing")
	}
}
