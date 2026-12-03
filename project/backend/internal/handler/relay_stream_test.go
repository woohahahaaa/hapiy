package handler

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/hapiy/hapiy/internal/relay"
)

// hookRecorder wraps httptest.ResponseRecorder and runs onWrite after every
// write, so a test can act the moment the client receives specific bytes
// (e.g. cancel the request context right after [DONE], which is what
// OpenAI-style SDKs do as they finish the stream).
type hookRecorder struct {
	*httptest.ResponseRecorder
	onWrite func([]byte)
}

func (h *hookRecorder) Write(b []byte) (int, error) {
	n, err := h.ResponseRecorder.Write(b)
	if h.onWrite != nil {
		h.onWrite(b)
	}
	return n, err
}

// newStreamTestContext builds a gin context whose request context is the one
// the upstream request derives from in production (engine.RelayRequest runs on
// a child of the client request context). Canceling it is exactly what a
// client closing the connection does to the handler.
func newStreamTestContext(ctx context.Context, onWrite func([]byte)) *gin.Context {
	rec := &hookRecorder{ResponseRecorder: httptest.NewRecorder(), onWrite: onWrite}
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", nil).WithContext(ctx)
	return c
}

// openStreamResponse stands up a streaming upstream and returns the relay
// response the handler would forward.
func openStreamResponse(t *testing.T, ctx context.Context, upstream http.HandlerFunc) *relay.RelayResponse {
	t.Helper()
	server := httptest.NewServer(upstream)
	t.Cleanup(server.Close)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL, nil)
	if err != nil {
		t.Fatalf("build upstream request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open upstream request: %v", err)
	}
	t.Cleanup(func() { resp.Body.Close() })

	return &relay.RelayResponse{
		StatusCode:  resp.StatusCode,
		Headers:     map[string]string{"content-type": resp.Header.Get("Content-Type")},
		Body:        resp.Body,
		FirstByteAt: time.Now(),
	}
}

// An SDK that closes the connection right after receiving the final chunk is
// doing its normal teardown, not aborting the request: the row must stay
// completed.
func TestHandleStreamingResponse_clientCloseAfterFinalChunkIsCompleted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resp := openStreamResponse(t, ctx, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		io.WriteString(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		fl.Flush()
		time.Sleep(30 * time.Millisecond)
		io.WriteString(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	})

	c := newStreamTestContext(ctx, func(b []byte) {
		if strings.Contains(string(b), "[DONE]") {
			cancel() // the client hangs up as soon as the stream is done
		}
	})

	_, disconnected := handleStreamingResponse(c, resp, "req-close-after-final", nil)
	if disconnected {
		t.Fatal("client closed after the final chunk: want completed, got client_disconnected")
	}
	if resp.Usage == nil || resp.Usage.CompletionTokens != 2 {
		t.Fatalf("usage = %+v, want completion_tokens=2", resp.Usage)
	}
}

// A client that leaves mid-stream really is a disconnect: the read fails with
// the cancellation and the handler must report it promptly.
func TestHandleStreamingResponse_midStreamCloseIsDisconnected(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resp := openStreamResponse(t, ctx, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		io.WriteString(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		fl.Flush()
		// Keep the stream open; the client's cancel cascades into this
		// request's context.
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})

	c := newStreamTestContext(ctx, func(b []byte) {
		if strings.Contains(string(b), "hi") {
			cancel()
		}
	})

	start := time.Now()
	_, disconnected := handleStreamingResponse(c, resp, "req-mid-stream-close", nil)
	if !disconnected {
		t.Fatal("client closed mid-stream: want client_disconnected, got completed")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("mid-stream disconnect took %v; want a prompt return", elapsed)
	}
}

// The production shape: the client closes right after the terminator while the
// upstream response is still open (no EOF yet). The delivered [DONE] proves
// nothing was missed, so the row must stay completed.
func TestHandleStreamingResponse_closeAfterTerminatorWithOpenStreamIsCompleted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resp := openStreamResponse(t, ctx, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		io.WriteString(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"hi\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2}}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
		// Keep the stream open: at the client's close the upstream body has
		// not reported EOF yet.
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})

	c := newStreamTestContext(ctx, func(b []byte) {
		if strings.Contains(string(b), "[DONE]") {
			cancel()
		}
	})

	_, disconnected := handleStreamingResponse(c, resp, "req-close-after-terminator", nil)
	if disconnected {
		t.Fatal("client closed after [DONE] while the upstream was still open: want completed, got client_disconnected")
	}
	if resp.Usage == nil || resp.Usage.CompletionTokens != 2 {
		t.Fatalf("usage = %+v, want completion_tokens=2", resp.Usage)
	}
}

// A stream that ends without any client-side close stays completed.
func TestHandleStreamingResponse_normalCompletion(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	resp := openStreamResponse(t, ctx, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		io.WriteString(w, "data: {\"object\":\"chat.completion.chunk\",\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n")
		io.WriteString(w, "data: [DONE]\n\n")
		fl.Flush()
	})

	c := newStreamTestContext(ctx, nil)
	_, disconnected := handleStreamingResponse(c, resp, "req-normal", nil)
	if disconnected {
		t.Fatal("stream ended without a client close: want completed, got client_disconnected")
	}
}
