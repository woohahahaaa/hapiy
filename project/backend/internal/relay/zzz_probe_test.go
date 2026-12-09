package relay

import "testing"

// Probe: does a provider that declares only "/v1/chat/completions" serve a
// bare "/chat/completions" request (what the /proxy ingress now delivers)?
func TestProbeBareChatAgainstV1Declared(t *testing.T) {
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
		t.Logf("path=%q err=%v", p, err)
		if err == nil {
			t.Logf("  -> provider %s", got.ID)
		}
	}
}
