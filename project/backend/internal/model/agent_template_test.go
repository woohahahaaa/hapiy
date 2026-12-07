package model

import (
	"strings"
	"testing"
)

func TestLoadAgentTemplate(t *testing.T) {
	for _, name := range []string{"opencode-v1", "opencode-v2", "WorkBuddy", "ChatGPT", "openclaw", "DeepSeek Harness (Desktop)", "DeepSeek Harness (Web)"} {
		tmpl, ok := LoadAgentTemplate(name)
		if !ok {
			t.Fatalf("template %s not found", name)
		}
		if tmpl.Name != name {
			t.Fatalf("template name mismatch: %s", tmpl.Name)
		}
	}
	if _, ok := LoadAgentTemplate("no-such-agent"); ok {
		t.Fatal("unexpected template for unknown agent")
	}
}

// TestWorkBuddyTemplateIsFlatModelStructure 守护 WorkBuddy 的规则戴着
// 「平铺模型结构」的语义：provider 路径必须留空（文件里没有供应商层），
// model 路径必须指向模型容器，容器形状是数组。文件模板与 Go 内建模板
// 必须一致，否则启动时的种子合并会把两者来回覆盖。
func TestWorkBuddyTemplateIsFlatModelStructure(t *testing.T) {
	assertFlat := func(t *testing.T, name string, jp AgentJsonPaths) {
		t.Helper()
		if strings.TrimSpace(jp.Provider) != "" {
			t.Fatalf("%s: flat model structure must keep the provider path empty, got %q", name, jp.Provider)
		}
		if strings.TrimSpace(jp.Model) == "" {
			t.Fatalf("%s: model path must point at the flat model container", name)
		}
		if jp.ModelsContainer != "array" {
			t.Fatalf("%s: models_container must be array, got %q", name, jp.ModelsContainer)
		}
	}
	tmpl, ok := LoadAgentTemplate("WorkBuddy")
	if !ok {
		t.Fatal("WorkBuddy template not found")
	}
	assertFlat(t, "template file", tmpl.JsonPaths)

	found := false
	for _, b := range ListBuiltinTemplates() {
		if b.Name != "WorkBuddy" {
			continue
		}
		found = true
		assertFlat(t, "builtin", b.JsonPaths)
	}
	if !found {
		t.Fatal("WorkBuddy builtin template not found")
	}
}

// TestEveryAgentProtocolsMatchSdkDriver 守护「每个 agent 默认规则的多 SDK 问题」：
// 凡是 provider 级推荐声明了协议/SDK 驱动字段（api/npm/wire_api 等），该 agent
// 必须有按 endpoint 关键词归类的 protocols —— 否则不同 endpoint 会拿到完全相同的
// 驱动字段值（如全默认 openai-completions）。单协议的 agent（WorkBuddy 仅
// OpenAI 兼容、Codex 仅 responses）不需要 protocols。复现 openclaw 曾缺失
// protocols 的回归。
func TestEveryAgentProtocolsMatchSdkDriver(t *testing.T) {
	driverKeys := map[string]bool{"api": true, "npm": true, "package": true, "wire_api": true, "wireapi": true, "sdk": true, "adapter": true}
	agents := ListBuiltinTemplates()
	if len(agents) == 0 {
		t.Fatal("no builtin agent templates")
	}

	gotDriver := map[string]bool{}
	hasProtocols := map[string]bool{}
	for _, a := range agents {
		for _, r := range a.Recommendations {
			if r.Scope == "provider" && driverKeys[strings.ToLower(strings.TrimSpace(r.Key))] {
				gotDriver[a.Name] = true
			}
		}
		if len(a.Protocols) > 0 {
			hasProtocols[a.Name] = true
		}
	}

	// 单协议 agent 例外：Codex 只支持 responses（wire_api 恒为 responses），
	// 不存在同一驱动字段多值的问题，无需 protocols 归类。
	singleProtocol := map[string]bool{"ChatGPT": true}

	// 有驱动字段 → 必须配 protocols（按 endpoint 归类，不能全站同一个值）。
	for name := range gotDriver {
		if !hasProtocols[name] && !singleProtocol[name] {
			t.Fatalf("agent %s declares an SDK-driver field but has no per-endpoint protocols; "+
				"different endpoints would silently share one driver value", name)
		}
	}

	// 每个 protocols 的 endpoint 关键词都必须在托管生成里能被 endpoint 命中，
	// 并且 anthropic-messages 类协议（opencode/openclaw）必须把输出 token 标为必填。
	for _, a := range agents {
		for _, p := range a.Protocols {
			hasTag := false
			for _, tag := range p.EndpointTags {
				if strings.TrimSpace(tag) != "" {
					hasTag = true
				}
			}
			if !hasTag {
				t.Fatalf("agent %s protocol %q has no endpoint_tags; endpoint matching is impossible", a.Name, p.Name)
			}
			isAnthropic := false
			for _, tag := range p.EndpointTags {
				bare := strings.Trim(tag, "*")
				if strings.Contains("anthropic-messages", bare) || strings.Contains("chat/message", bare) {
					isAnthropic = true
				}
			}
			if isAnthropic {
				requiredOutput := false
				for _, r := range p.Recommendations {
					if r.Scope == "model" && (r.Key == "maxTokens" || r.Key == "limit.output" || r.Key == "maxOutputTokens") && r.Required {
						requiredOutput = true
					}
				}
				if !requiredOutput {
					t.Fatalf("agent %s anthropic protocol %q must mark the model output-token field required, "+
						"got none", a.Name, p.Name)
				}
			}
		}
	}
}
