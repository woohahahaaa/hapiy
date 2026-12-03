package relay

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// A stream longer than the cap must stop growing the capture instead of
// holding the whole response in memory, and must say so.
func TestStreamCaptureTruncatesAtLimit(t *testing.T) {
	chunk := bytes.Repeat([]byte("x"), 64*1024)
	source := io.NopCloser(strings.NewReader(string(bytes.Repeat(chunk, StreamCaptureLimit/(64*1024)+2))))

	buf := &bytes.Buffer{}
	capture := newStreamCaptureReader(source, buf)
	if _, err := io.Copy(io.Discard, capture); err != nil {
		t.Fatalf("copy: %v", err)
	}

	if got := buf.Len(); got != StreamCaptureLimit {
		t.Fatalf("captured %d bytes, want %d", got, StreamCaptureLimit)
	}
	if !capture.Truncated() {
		t.Fatalf("truncation not reported")
	}
}

// A short stream is captured whole and reports no truncation.
func TestStreamCaptureKeepsShortBody(t *testing.T) {
	source := io.NopCloser(strings.NewReader("data: hello\n\n"))

	buf := &bytes.Buffer{}
	capture := newStreamCaptureReader(source, buf)
	if _, err := io.Copy(io.Discard, capture); err != nil {
		t.Fatalf("copy: %v", err)
	}

	if got := buf.String(); got != "data: hello\n\n" {
		t.Fatalf("captured %q", got)
	}
	if capture.Truncated() {
		t.Fatalf("short body reported truncated")
	}
}
