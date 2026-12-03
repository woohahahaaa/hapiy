package relay

// stream_capture.go — Captures streaming response bytes as they flow from
// upstream to the client. The wrapper is installed in relay.Relay() so the
// engine can return RelayResponse with both Body (for forwarding) and a
// StreamCapture buffer (for log capture backfill).
//
// The buffer is populated lazily as the handler reads from Body. After the
// stream completes the relay handler calls service.LogCapture().UpdateStreamBody
// to swap the placeholder body written by runTopologyLogOutputs with the
// real captured bytes. This mirrors the existing UpdateStreamTimings pattern.
//
// The capture is capped: a long-lived stream (a 35-minute agent run, for
// example) must not be able to hold an unbounded copy of its own response in
// memory. Past the cap the capture stops and reports itself truncated.

import (
	"bytes"
	"io"
	"sync"
)

// StreamCaptureLimit is how much of one streaming response may be kept for the
// log capture. Bodies are stored per request, so this is also the per-request
// memory ceiling the capture can add.
const StreamCaptureLimit = 4 << 20 // 4 MiB

type streamCaptureReader struct {
	inner     io.ReadCloser
	buf       *bytes.Buffer
	mu        sync.Mutex
	done      bool
	truncated bool
}

func newStreamCaptureReader(inner io.ReadCloser, buf *bytes.Buffer) *streamCaptureReader {
	return &streamCaptureReader{inner: inner, buf: buf}
}

func (r *streamCaptureReader) Read(p []byte) (int, error) {
	n, err := r.inner.Read(p)
	if n > 0 {
		r.mu.Lock()
		if room := StreamCaptureLimit - r.buf.Len(); room > 0 {
			chunk := p[:n]
			if len(chunk) > room {
				chunk = chunk[:room]
				r.truncated = true
			}
			r.buf.Write(chunk)
		} else {
			r.truncated = true
		}
		r.mu.Unlock()
	}
	if err == io.EOF {
		r.mu.Lock()
		r.done = true
		r.mu.Unlock()
	}
	return n, err
}

func (r *streamCaptureReader) Close() error {
	return r.inner.Close()
}

// Truncated reports whether the response was longer than the capture cap, i.e.
// the log capture holds only its beginning.
func (r *streamCaptureReader) Truncated() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.truncated
}

// Captured returns the bytes accumulated so far. Safe to call concurrently
// with Read; the returned slice aliases internal state and must not be
// mutated by the caller.
func (r *streamCaptureReader) Captured() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return r.buf.Bytes()
	}
	// Snapshot before EOF so backfill mid-stream sees partial data.
	out := make([]byte, r.buf.Len())
	copy(out, r.buf.Bytes())
	return out
}
