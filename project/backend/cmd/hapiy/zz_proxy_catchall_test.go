package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestZZProxyCatchAll(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	g := r.Group("/proxy")
	g.POST("/*rest", func(c *gin.Context) {
		c.String(200, "rest=%q", c.Param("rest"))
	})
	for _, p := range []string{
		"/proxy/chat/completions",
		"/proxy/__hapiy/chat/completions",
		"/proxy/chats",
		"/proxy/",
		"/proxy",
	} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, p, nil)
		r.ServeHTTP(w, req)
		t.Logf("%-34s -> %d  %s", p, w.Code, w.Body.String())
	}
}

func TestZZProxyMixed(t *testing.T) {
	defer func() {
		if rec := recover(); rec != nil {
			t.Logf("MIXED PANIC: %v", rec)
		}
	}()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/proxy/:endpoint", func(c *gin.Context) { c.String(200, "bare") })
	r.POST("/proxy/:endpoint/*rest", func(c *gin.Context) { c.String(200, "bare2") })
	r.POST("/proxy/__:source/:endpoint", func(c *gin.Context) { c.String(200, "marked") })
	r.POST("/proxy/__:source/:endpoint/*rest", func(c *gin.Context) { c.String(200, "marked2") })
	t.Log("MIXED registered ok")
}
