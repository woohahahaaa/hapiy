package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/hapiy/hapiy/internal/sysmem"
)

// A process holding ~900 MiB of heap on a machine with several GiB of RAM is
// not overloaded; the old guard compared the runtime's reserved bytes against
// a hardcoded 1 GiB baseline and reported 87%.
func TestMemoryPercentUsesRealTotal(t *testing.T) {
	const (
		mib = 1024 * 1024
		gib = 1024 * mib
	)
	if got := sysmem.PercentOf(900*mib, 8*gib); got != 10 {
		t.Fatalf("900 MiB of 8 GiB: got %d%%, want 10%%", got)
	}
	if got := sysmem.PercentOf(7*gib, 8*gib); got != 87 {
		t.Fatalf("7 GiB of 8 GiB: got %d%%, want 87%%", got)
	}
	if got := sysmem.PercentOf(900*mib, 0); got != 0 {
		t.Fatalf("unknown total: got %d%%, want 0%%", got)
	}
}

func TestOverloadProtectionAllowsRequestUnderThreshold(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(OverloadProtection(nil))
	r.GET("/ok", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ok", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", w.Code, w.Body.String())
	}
}

// A disabled guard passes everything through, which is what the settings
// switch promises.
func TestOverloadProtectionDisabled(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cfg := OverloadConfig{Enabled: false, MemThreshold: 1, MaxActiveReqs: 1}
	r := gin.New()
	r.Use(OverloadProtection(&cfg))
	r.GET("/ok", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ok", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("got %d, want 200: %s", w.Code, w.Body.String())
	}
}

// The active-request cap is the branch that does not depend on the machine's
// memory and must keep rejecting once it is reached.
func TestOverloadProtectionRejectsAtActiveCap(t *testing.T) {
	gin.SetMode(gin.TestMode)
	activeRequests.Store(int32(2))
	defer activeRequests.Store(0)

	cfg := OverloadConfig{Enabled: true, MemThreshold: 90, MaxActiveReqs: 2}
	r := gin.New()
	r.Use(OverloadProtection(&cfg))
	r.GET("/ok", func(c *gin.Context) { c.Status(http.StatusOK) })

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ok", nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("got %d, want 503", w.Code)
	}
}

func TestOverloadStatusReportsConfig(t *testing.T) {
	SetOverloadConfig(OverloadConfig{Enabled: true, MemThreshold: 77, MaxActiveReqs: 33})
	defer SetOverloadConfig(defaultOverloadConfig)

	status := OverloadStatusSnapshot()
	if status.MemoryThreshold != 77 || status.MaxActiveReqs != 33 {
		t.Fatalf("status did not reflect config: %+v", status)
	}
	if status.Overloaded {
		t.Fatalf("idle process reported overloaded: %+v", status)
	}
}

// The guard is mounted on the relay routes only (see cmd/hapiy/main.go). This
// builds that same shape — a relay group behind the guard, a dashboard group
// without it — and checks that a tripped guard still answers the dashboard:
// login is the way out of an overloaded backend, so it must never be blocked.
func TestTrippedGuardLeavesDashboardReachable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	activeRequests.Store(int32(5))
	defer activeRequests.Store(0)

	cfg := OverloadConfig{Enabled: true, MemThreshold: 90, MaxActiveReqs: 5}
	r := gin.New()

	// Same registration order as cmd/hapiy/main.go: dashboard routes first,
	// then the relay pair on the same /v1 group.
	v1 := r.Group("/v1")
	dashboard := v1.Group("/dashboard")
	dashboard.POST("/users/login", func(c *gin.Context) { c.Status(http.StatusOK) })

	relay := v1.Group("")
	relay.Use(OverloadProtection(&cfg))
	relay.POST("/:endpoint", func(c *gin.Context) { c.Status(http.StatusOK) })
	relay.POST("/:endpoint/*rest", func(c *gin.Context) { c.Status(http.StatusOK) })

	relayRec := httptest.NewRecorder()
	r.ServeHTTP(relayRec, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if relayRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("relay: got %d, want 503", relayRec.Code)
	}
	if !strings.Contains(relayRec.Body.String(), "overloaded") {
		t.Fatalf("relay: unexpected body %s", relayRec.Body.String())
	}

	loginRec := httptest.NewRecorder()
	r.ServeHTTP(loginRec, httptest.NewRequest(http.MethodPost, "/v1/dashboard/users/login", nil))
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login: got %d, want 200", loginRec.Code)
	}
}
