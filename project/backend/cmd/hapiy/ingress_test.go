package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/model"
	"github.com/hapiy/hapiy/internal/service"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestSplitProxyRest(t *testing.T) {
	cases := []struct {
		in   string
		mark string
		path string
	}{
		{"/chat/completions", "", "/chat/completions"},
		{"/__opencode/chat/completions", "__opencode", "/chat/completions"},
		{"/__opencode", "__opencode", "/"},
		{"/__/chat", "", "/chat"},
		{"/v1/chat/completions", "", "/v1/chat/completions"},
		{"/__a/b/c", "__a", "/b/c"},
		{"", "", "/"},
		// 托管标记段（生成 URL 里位于 __来源 之后）：转发前必须剥掉。
		{"/__macOpenchamber/_host_98c751ad_/chat/completions", "__macOpenchamber", "/chat/completions"},
		{"/__macOpenchamber/_host_98c751ad_", "__macOpenchamber", "/"},
		{"/_host_98c751ad_/v1/chat/completions", "", "/v1/chat/completions"},
		{"/_host_98c751ad_", "", "/"},
		// 只是长得像标记的段：原样保留，别把用户路径吃掉。
		{"/_host_/chat", "", "/_host_/chat"},
		{"/_host_UPPER_/chat", "", "/_host_UPPER_/chat"},
		{"/_host_98c751ad/x", "", "/_host_98c751ad/x"},
	}
	for _, tc := range cases {
		mark, path := splitProxyRest(tc.in)
		if mark != tc.mark || path != tc.path {
			t.Fatalf("splitProxyRest(%q) = (%q, %q), want (%q, %q)", tc.in, mark, path, tc.mark, tc.path)
		}
	}
}

// TestProxyIngressRoutes pins the /proxy ingress: both the bare form and the
// source-marked form route to the relay, with the mark captured in the gin
// context and the agent's own path preserved for the handler.
func TestProxyIngressRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		uri      string
		wantPath string
		wantMark string
	}{
		{"/proxy/chat/completions", "/chat/completions", ""},
		{"/proxy/__opencode/chat/completions", "/chat/completions", "__opencode"},
		{"/proxy/v1/chat/completions", "/v1/chat/completions", ""},
		{"/proxy/__macOpenchamber/_host_98c751ad_/chat/completions", "/chat/completions", "__macOpenchamber"},
	}
	for _, tc := range cases {
		r := gin.New()
		var gotPath, gotMark string
		var gotProxy bool
		g := r.Group("/proxy")
		g.Use(proxyIngressMiddleware())
		g.POST("/*rest", func(c *gin.Context) {
			gotPath = c.Request.URL.Path
			gotMark = service.SourceMark(c)
			gotProxy = service.ProxyIngress(c)
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, tc.uri, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d", tc.uri, w.Code)
		}
		if gotPath != tc.wantPath || gotMark != tc.wantMark || !gotProxy {
			t.Fatalf("%s: got path=%q mark=%q proxy=%v, want path=%q mark=%q proxy=true",
				tc.uri, gotPath, gotMark, gotProxy, tc.wantPath, tc.wantMark)
		}
	}
}

// TestNoRouteLogsUnhandledRequest pins that a request no route could serve is
// recorded as one failed usage row, while a normal SPA page load is not.
func TestNoRouteLogsUnhandledRequest(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := model.AutoMigrate(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	service.InitLogWriter(db)
	defer service.Logs().Stop()

	webDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(webDir, "index.html"), []byte("<html></html>"), 0o644); err != nil {
		t.Fatalf("write index.html: %v", err)
	}

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("request_id", "req-unhandled")
		c.Next()
	})
	r.NoRoute(noRouteHandler(db, nil, webDir))

	// An API call the retired /v1 ingress no longer serves: 404 and one row.
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d (%s)", w.Code, w.Body.String())
	}
	service.Logs().Flush()

	var rows []model.Log
	if err := db.Find(&rows).Error; err != nil {
		t.Fatalf("read logs: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("want 1 usage row, got %d", len(rows))
	}
	row := rows[0]
	if row.Status != "failed" || row.ErrorOrigin != model.LogErrorOriginLocal {
		t.Fatalf("unexpected row status/origin: %+v", row)
	}
	if row.DownstreamURL == "" || row.IP == "" || row.ErrorMessage == "" {
		t.Fatalf("expected url/ip/error on the row, got %+v", row)
	}

	// A client-side route is served the SPA and must NOT be recorded.
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, httptest.NewRequest(http.MethodGet, "/providers", nil))
	if w2.Code != http.StatusOK {
		t.Fatalf("SPA route: want 200, got %d", w2.Code)
	}
	service.Logs().Flush()
	var count int64
	db.Model(&model.Log{}).Count(&count)
	if count != 1 {
		t.Fatalf("GET SPA route should not add a row; want 1 total, got %d", count)
	}
}
