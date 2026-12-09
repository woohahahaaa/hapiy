package handler

import "testing"

func TestNormalizeEndpoint(t *testing.T) {
	cases := map[string]string{
		"":                       "",
		"chat/completions":       "/chat/completions",
		"/chat/completions":      "/chat/completions",
		" /v1/chat/completions ": "/v1/chat/completions",
		"v1/messages":            "/v1/messages",
	}
	for in, want := range cases {
		if got := normalizeEndpoint(in); got != want {
			t.Fatalf("normalizeEndpoint(%q) = %q, want %q", in, got, want)
		}
	}
}
