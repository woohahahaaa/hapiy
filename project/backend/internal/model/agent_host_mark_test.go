package model

import (
	"sort"
	"testing"
)

func TestManagedHostMarkRoundTrip(t *testing.T) {
	const id = "623eaf13-efe4-442d-9fa0-b018f14719b2"
	if got := ManagedHostMarkID(id); got != "623eaf13" {
		t.Fatalf("ManagedHostMarkID = %q, want 623eaf13", got)
	}
	if got := ManagedHostMark(id); got != "/_host_623eaf13_" {
		t.Fatalf("ManagedHostMark = %q", got)
	}
	if got := ParseManagedHostMarkSegment("_host_623eaf13_"); got != "623eaf13" {
		t.Fatalf("ParseManagedHostMarkSegment = %q", got)
	}
	for _, bad := range []string{
		"", "_host_", "_host__", "_host_ABC_", "_host_62-3_", "host_623eaf13_",
		"_host_623eaf13", "x_host_62_", "_host_62_suffix",
	} {
		if got := ParseManagedHostMarkSegment(bad); got != "" {
			t.Fatalf("ParseManagedHostMarkSegment(%q) = %q, want empty", bad, got)
		}
	}
	if got := ManagedHostMarkID("short"); got != "" {
		t.Fatalf("id 太短时不该生成标记: %q", got)
	}
}

func TestManagedHostMarkIDsIn(t *testing.T) {
	block := map[string]any{
		"options": map[string]any{
			"baseURL": "https://gw.example.com/__src/_host_98c751ad_/v1/chat/completions",
		},
		"note": "_host_deadbeef_",
	}
	got := ManagedHostMarkIDsIn(block)
	sort.Strings(got)
	if len(got) != 2 || got[0] != "98c751ad" || got[1] != "deadbeef" {
		t.Fatalf("ManagedHostMarkIDsIn = %v", got)
	}
	// 重复出现只记一次。
	dup := ManagedHostMarkIDsIn("_host_98c751ad_ ... _host_98c751ad_")
	if len(dup) != 1 || dup[0] != "98c751ad" {
		t.Fatalf("重复标记必须去重: %v", dup)
	}
	if got := ManagedHostMarkIDsIn(map[string]any{"url": "https://x.example.com/v1"}); got != nil {
		t.Fatalf("没有标记时必须为空: %v", got)
	}
}
