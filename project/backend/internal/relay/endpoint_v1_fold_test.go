package relay

import "testing"

// TestSelectProvider_foldsV1Path pins that the single /proxy entry serves a
// provider whether it declares "/v1/chat/completions" or "/chat/completions":
// the client's /v1 (added or dropped by its SDK) must not change which
// provider answers.
func TestSelectProvider_foldsV1Path(t *testing.T) {
	engine, db := newTestEngine(t)
	chatOnly, _ := twoLaneProviders()
	if err := db.Create(&chatOnly).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := engine.LoadProviders(); err != nil {
		t.Fatalf("load: %v", err)
	}

	for _, p := range []string{"/v1/chat/completions", "/chat/completions"} {
		got, err := engine.SelectProvider("deepseek-v4", p)
		if err != nil {
			t.Fatalf("SelectProvider(%q): %v", p, err)
		}
		if got.ID != chatOnly.ID {
			t.Fatalf("SelectProvider(%q) picked %s, want %s", p, got.ID, chatOnly.ID)
		}
	}

	// The equivalence must not leak across protocols: a responses path still
	// fails against this chat-only provider.
	if _, err := engine.SelectProvider("deepseek-v4", "/responses"); err == nil {
		t.Fatalf("responses path must not match the chat-only provider")
	}
}
