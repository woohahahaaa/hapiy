package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/hapiy/hapiy/internal/chatproto"
	"github.com/hapiy/hapiy/internal/service"
)

// The console assistant is an internal gateway client. Every turn is POSTed
// back to the relay over the loopback URL, so it shares dispatch, topology,
// request/response rewrites, failover, concurrency rules and the usage log
// with any external app. It deliberately has no downstream token row: the
// call authenticates with the per-process secret from
// service.ApplyInternalRelayAuth, so users cannot read, reuse, rotate,
// disable or delete its key.
const (
	// chatIngressPath is the relay path the console speaks. It stays
	// /chat/completions (no /v1) because provider base URLs already end in
	// /v1, and it is the same path OpenChamber and the other agents post.
	chatIngressPath = "/chat/completions"
	// chatGatewayPath is the ingress the built-in assistant uses: the same
	// /proxy/__<source> prefix as the other agents, so 使用记录 labels the
	// traffic with the assistant source.
	chatGatewayPath  = "/proxy/" + service.LogSourceAgent + chatIngressPath
	chatMaxBodyBytes = 8 << 20
)

// chatGateway POSTs one completion to the relay and normalizes the answer.
type chatGateway struct {
	url    string
	client *http.Client
}

func newChatGateway(baseURL string) *chatGateway {
	return &chatGateway{
		url: strings.TrimRight(baseURL, "/") + chatGatewayPath,
		client: &http.Client{
			// A loopback call must never be sent through an HTTP proxy.
			Transport: &http.Transport{Proxy: nil},
		},
	}
}

// chatGatewayMessage is one OpenAI chat-completions message.
type chatGatewayMessage struct {
	Role string `json:"role"`
	// Content is null for an assistant turn that only made tool calls, which
	// is what the OpenAI shape expects there.
	Content    *string           `json:"content"`
	ToolCallID string            `json:"tool_call_id,omitempty"`
	ToolCalls  []chatGatewayTool `json:"tool_calls,omitempty"`
}

// chatGatewayTool is both a tool definition (description/parameters) and an
// assistant tool call (id/arguments); omitempty keeps each shape clean.
type chatGatewayTool struct {
	ID       string                  `json:"id,omitempty"`
	Type     string                  `json:"type"`
	Function chatGatewayToolFunction `json:"function"`
}

type chatGatewayToolFunction struct {
	Name        string          `json:"name"`
	Arguments   string          `json:"arguments,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
	Description string          `json:"description,omitempty"`
}

type chatGatewayRequest struct {
	Model           string               `json:"model"`
	Messages        []chatGatewayMessage `json:"messages"`
	Stream          bool                 `json:"stream"`
	Tools           []chatGatewayTool    `json:"tools,omitempty"`
	ReasoningEffort string               `json:"reasoning_effort,omitempty"`
}

// chatGatewayReasoningDetail is one block of a provider's reasoning_details:
// OpenRouter and friends send a list of text/summary blocks.
type chatGatewayReasoningDetail struct {
	Type    string  `json:"type"`
	Text    *string `json:"text,omitempty"`
	Summary *string `json:"summary,omitempty"`
}

// gatewayReasoning picks the model's thinking out of an OpenAI-shaped answer,
// however the provider spelled it: DeepSeek and xAI use reasoning_content,
// OpenRouter uses reasoning, and some send reasoning_details blocks.
func gatewayReasoning(reasoning, reasoningContent *string, details []chatGatewayReasoningDetail) string {
	for _, candidate := range []*string{reasoning, reasoningContent} {
		if candidate != nil && strings.TrimSpace(*candidate) != "" {
			return *candidate
		}
	}
	var builder strings.Builder
	for _, detail := range details {
		for _, text := range []*string{detail.Text, detail.Summary} {
			if text != nil && strings.TrimSpace(*text) != "" {
				builder.WriteString(*text)
				builder.WriteString("\n")
				break
			}
		}
	}
	return strings.TrimSpace(builder.String())
}

// complete sends one step of the turn through the gateway. user is the
// dashboard account the turn belongs to; sessionID is the console thread,
// carried in the same X-Session-Id header external clients use so channel
// affinity keeps a conversation on one channel.
func (g *chatGateway) complete(ctx context.Context, user, sessionID, modelName string, messages []chatproto.Message, tools []chatproto.Tool, effort string) (chatproto.Result, error) {
	body := chatGatewayRequest{
		Model:           modelName,
		Messages:        make([]chatGatewayMessage, 0, len(messages)),
		Stream:          false,
		ReasoningEffort: effort,
	}
	for _, message := range messages {
		entry := chatGatewayMessage{
			Role:       message.Role,
			ToolCallID: message.ToolCallID,
		}
		if message.Content != "" || len(message.ToolCalls) == 0 {
			content := message.Content
			entry.Content = &content
		}
		for _, call := range message.ToolCalls {
			entry.ToolCalls = append(entry.ToolCalls, chatGatewayTool{
				ID:   call.ID,
				Type: "function",
				Function: chatGatewayToolFunction{
					Name:      call.Name,
					Arguments: call.Arguments,
				},
			})
		}
		body.Messages = append(body.Messages, entry)
	}
	for _, tool := range tools {
		schema := tool.Schema
		if len(schema) == 0 {
			schema = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		body.Tools = append(body.Tools, chatGatewayTool{
			Type: "function",
			Function: chatGatewayToolFunction{
				Name:        tool.Name,
				Description: tool.Description,
				Parameters:  schema,
			},
		})
	}

	payload, err := json.Marshal(body)
	if err != nil {
		return chatproto.Result{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.url, bytes.NewReader(payload))
	if err != nil {
		return chatproto.Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	service.ApplyInternalRelayAuth(req, user)
	if sessionID != "" {
		req.Header.Set("X-Session-Id", sessionID)
	}

	resp, err := g.client.Do(req)
	if err != nil {
		return chatproto.Result{}, fmt.Errorf("网关请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, chatMaxBodyBytes))
	if err != nil {
		return chatproto.Result{}, fmt.Errorf("读取网关响应失败: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return chatproto.Result{}, gatewayResponseError(resp.StatusCode, raw)
	}

	var parsed struct {
		Choices []struct {
			Message struct {
				Content          json.RawMessage              `json:"content"`
				Reasoning        *string                      `json:"reasoning"`
				ReasoningContent *string                      `json:"reasoning_content"`
				ReasoningDetails []chatGatewayReasoningDetail `json:"reasoning_details"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Type     string `json:"type"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int `json:"prompt_tokens"`
			CompletionTokens int `json:"completion_tokens"`
			TotalTokens      int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return chatproto.Result{}, fmt.Errorf("解析网关响应失败: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return chatproto.Result{}, errors.New("网关没有返回任何结果")
	}

	result := chatproto.Result{}
	message := parsed.Choices[0].Message
	if text, textErr := messageText(message.Content); textErr == nil {
		result.Text = text
	}
	result.Reasoning = gatewayReasoning(message.Reasoning, message.ReasoningContent, message.ReasoningDetails)
	for _, call := range message.ToolCalls {
		result.ToolCalls = append(result.ToolCalls, chatproto.ToolCall{
			ID:        call.ID,
			Name:      call.Function.Name,
			Arguments: call.Function.Arguments,
		})
	}
	if parsed.Usage != nil {
		result.PromptTokens = parsed.Usage.PromptTokens
		result.CompletionTokens = parsed.Usage.CompletionTokens
		result.TotalTokens = parsed.Usage.TotalTokens
	}
	return result, nil
}

// gatewayResponseError turns the relay's error envelope into the message the
// console shows. The relay returns {"error":{"message":...}} for dispatch and
// upstream failures, and a plain string for a few older paths.
func gatewayResponseError(status int, body []byte) error {
	var envelope struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &envelope) == nil && len(envelope.Error) > 0 {
		var shaped struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(envelope.Error, &shaped) == nil && strings.TrimSpace(shaped.Message) != "" {
			return errors.New(shaped.Message)
		}
		var text string
		if json.Unmarshal(envelope.Error, &text) == nil && strings.TrimSpace(text) != "" {
			return errors.New(text)
		}
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		trimmed = http.StatusText(status)
	}
	if len(trimmed) > 300 {
		trimmed = trimmed[:300] + "…"
	}
	return fmt.Errorf("网关返回 %d：%s", status, trimmed)
}
