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
	}
	for _, tc := range cases {
		mark, path := splitProxyRest(tc.in)
		if mark != tc.mark || path != tc.path {
			t.Fatalf("splitProxyRest(%q) = (%q, %q), want (%q, %q)", tc.in, mark, path, tc.mark, tc.path)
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
