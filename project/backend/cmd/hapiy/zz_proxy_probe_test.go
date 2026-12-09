package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// Temporary probe: does "/proxy/<path>" (no __source) match the production
// proxyRelay group pattern "/proxy/__:source/..."? Delete after use.
func TestZZProxyRouteProbe(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/proxy/__:source")
	g.POST("/:endpoint", func(c *gin.Context) {
		c.String(200, "endpoint hit source=%q endpoint=%q", c.Param("source"), c.Param("endpoint"))
	})
	g.POST("/:endpoint/*rest", func(c *gin.Context) {
		c.String(200, "rest hit source=%q endpoint=%q rest=%q", c.Param("source"), c.Param("endpoint"), c.Param("rest"))
	})

	for _, p := range []string{
		"/proxy/__hapiy/chat/completions",
		"/proxy/hapiy/chat/completions",
		"/proxy/chat/completions",
		"/proxy/__hapiy/chat",
		"/proxy/chats",
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, p, nil)
		r.ServeHTTP(w, req)
		t.Logf("%-36s -> %d  %s", p, w.Code, w.Body.String())
	}
}
