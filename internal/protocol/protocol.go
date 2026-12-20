// Package protocol translates request, response and event payloads for model APIs.
package protocol

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

type Protocol string

const (
	OpenAIChat        Protocol = "openai_chat"
	OpenAIResponses   Protocol = "openai_responses"
	AnthropicMessages Protocol = "anthropic_messages"
	Gemini            Protocol = "gemini"
	Chat                       = OpenAIChat
	Responses                  = OpenAIResponses
	Anthropic                  = AnthropicMessages
	GeminiDeveloper            = Gemini
)

const (
	CapabilityStream           = "stream"
	CapabilityTools            = "tools"
	CapabilityVision           = "vision"
	CapabilityStructuredOutput = "structured_output"
	CapabilityReasoning        = "reasoning"
	CapabilityMultimodal       = "multimodal"
	CapabilityNativeTools      = "native_tools"
)

type RequestInfo struct {
	Model                string
	Stream               bool
	RequiredCapabilities []string
	Reasoning            string
	ReasoningBudget      ReasoningBudgetDiagnostic
	maxOutputTokens      int64
}

// QuotaEstimate is an admission estimate, not a provider token count.
func (i RequestInfo) QuotaEstimate(bodyBytes int) int64 {
	const maxTokens = int64(^uint64(0) >> 1)
	input := (int64(bodyBytes) + 2) / 3
	output := i.maxOutputTokens
	if output == 0 {
		output = 1024
	}
	if output > maxTokens-input {
		return maxTokens
	}
	return input + output
}

type RequestOptions struct {
	Model             string
	Stream            *bool
	GeminiSignature   func(callID string) string
	ReasoningMappings ReasoningMappings
	// ReasoningBudget defaults to the built-in policy when nil.
	ReasoningBudget   *ReasoningBudgetPolicy
	OnReasoningMapped func(ReasoningBudgetDiagnostic)
}

// ResponseOptions configures observation of the original provider payload and
// storage of Gemini tool signatures against the visible call IDs.
type ResponseOptions struct {
	Signatures *SignatureCache
	Scope      string
	// ObserveReasoning receives only explicit, recognized upstream response levels.
	ObserveReasoning func(string)
	// ReturnStreamErrors lets the gateway render its own error envelope for native streams.
	ReturnStreamErrors bool
	// RestoreText hydrates request-authorized placeholders in visible response text.
	RestoreText func(string) string
	// ObserveStreamFailure receives only the frame responsible for an upstream error.
	ObserveStreamFailure func(frame []byte, incomplete bool)
}

func (o ResponseOptions) observeReasoning(p Protocol, root object) {
	if o.ObserveReasoning != nil {
		if level := reportedReasoningLevel(p, root); level != "" {
			o.ObserveReasoning(level)
		}
	}
}

type Usage struct {
	InputTokens       int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	TotalTokens       int64 `json:"total_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens,omitempty"`
	ReasoningTokens   int64 `json:"reasoning_tokens,omitempty"`
	// CachedInputKnown distinguishes an explicit zero from an omitted cache count.
	CachedInputKnown bool `json:"-"`
}

// ReportedCachedInput returns the cache-read count for telemetry when reported.
func (u Usage) ReportedCachedInput() *int64 {
	if !u.CachedInputKnown {
		return nil
	}
	return &u.CachedInputTokens
}

type APIError struct {
	Status  int
	Type    string
	Code    string
	Message string
}

func (e *APIError) Error() string { return e.Message }

type object = map[string]any

func decode(body []byte) (object, error) {
	var value object
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if value == nil {
		return nil, fmt.Errorf("expected a JSON object")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after JSON object")
	}
	return value, nil
}

func obj(v any) object  { result, _ := v.(object); return result }
func array(v any) []any { result, _ := v.([]any); return result }
func text(v any) string { result, _ := v.(string); return result }
func flag(v any) bool   { result, _ := v.(bool); return result }
func number(v any) int64 {
	value, ok := v.(json.Number)
	if !ok {
		return 0
	}
	result, _ := value.Int64()
	return result
}
func tokenCount(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	value, err := n.Int64()
	if err != nil || value < 0 {
		return 0, false
	}
	return value, true
}

func put(dst object, key string, value any) {
	if value != nil {
		dst[key] = value
	}
}
func first(values ...any) any {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}
func nonempty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func valid(p Protocol) bool {
	switch p {
	case OpenAIChat, OpenAIResponses, AnthropicMessages, Gemini:
		return true
	}
	return false
}

func invalid(message string) *APIError {
	return &APIError{Status: 400, Type: "invalid_request_error", Code: "invalid_request", Message: message}
}
func unsupported(feature string) *APIError {
	return &APIError{Status: 400, Type: "invalid_request_error", Code: "unsupported_feature", Message: "cannot translate " + feature + " between these protocols"}
}

// CheckCapabilities verifies that the upstream advertises the required features.
func CheckCapabilities(info RequestInfo, available []string) error {
	for _, required := range info.RequiredCapabilities {
		found := false
		for _, capability := range available {
			if capability == required || capability == "*" {
				found = true
				break
			}
		}
		if !found {
			return &APIError{Status: 400, Type: "invalid_request_error", Code: "unsupported_capability", Message: "upstream does not advertise capability " + required}
		}
	}
	return nil
}

func ExtractUsage(p Protocol, body []byte) Usage {
	root, err := decode(body)
	if err != nil {
		return Usage{}
	}
	return usageOf(p, root)
}

func usageOf(p Protocol, root object) Usage {
	var usage Usage
	var cached any
	switch p {
	case OpenAIChat:
		u := obj(root["usage"])
		cached = obj(u["prompt_tokens_details"])["cached_tokens"]
		usage = Usage{InputTokens: number(u["prompt_tokens"]), OutputTokens: number(u["completion_tokens"]), TotalTokens: number(u["total_tokens"]), ReasoningTokens: number(obj(u["completion_tokens_details"])["reasoning_tokens"])}
	case OpenAIResponses:
		if nested := obj(root["response"]); nested != nil {
			root = nested
		}
		u := obj(root["usage"])
		cached = obj(u["input_tokens_details"])["cached_tokens"]
		usage = Usage{InputTokens: number(u["input_tokens"]), OutputTokens: number(u["output_tokens"]), TotalTokens: number(u["total_tokens"]), ReasoningTokens: number(obj(u["output_tokens_details"])["reasoning_tokens"])}
	case AnthropicMessages:
		var input anthropicInputUsage
		return input.merge(root, Usage{})
	case Gemini:
		u := obj(root["usageMetadata"])
		thoughts := number(u["thoughtsTokenCount"])
		cached = u["cachedContentTokenCount"]
		usage = Usage{InputTokens: number(u["promptTokenCount"]), OutputTokens: number(u["candidatesTokenCount"]) + thoughts, TotalTokens: number(u["totalTokenCount"]), ReasoningTokens: thoughts}
	}
	usage.CachedInputTokens, usage.CachedInputKnown = tokenCount(cached)
	if usage.TotalTokens == 0 {
		usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	}
	return usage
}

// Anthropic reports uncached input, cache writes and cache reads separately.
// SSE usage snapshots can omit any component, so merge each count independently.
type anthropicInputUsage struct {
	uncached, cacheCreation int64
}

func (input *anthropicInputUsage) merge(root object, usage Usage) Usage {
	if nested := obj(root["message"]); nested != nil {
		root = nested
	}
	u := obj(root["usage"])
	if n, ok := tokenCount(u["input_tokens"]); ok {
		input.uncached = n
	}
	if n, ok := tokenCount(u["cache_creation_input_tokens"]); ok {
		input.cacheCreation = n
	}
	if n, ok := tokenCount(u["cache_read_input_tokens"]); ok {
		usage.CachedInputTokens = n
		usage.CachedInputKnown = true
	}
	if n, ok := tokenCount(u["output_tokens"]); ok {
		usage.OutputTokens = n
	}
	usage.InputTokens = input.uncached + input.cacheCreation + usage.CachedInputTokens
	usage.TotalTokens = usage.InputTokens + usage.OutputTokens
	return usage
}

func usageFields(p Protocol, u Usage) object {
	switch p {
	case OpenAIChat:
		return object{"prompt_tokens": u.InputTokens, "completion_tokens": u.OutputTokens, "total_tokens": u.TotalTokens, "prompt_tokens_details": object{"cached_tokens": u.CachedInputTokens}, "completion_tokens_details": object{"reasoning_tokens": u.ReasoningTokens}}
	case OpenAIResponses:
		return object{"input_tokens": u.InputTokens, "output_tokens": u.OutputTokens, "total_tokens": u.TotalTokens, "input_tokens_details": object{"cached_tokens": u.CachedInputTokens}, "output_tokens_details": object{"reasoning_tokens": u.ReasoningTokens}}
	case AnthropicMessages:
		return object{"input_tokens": u.InputTokens - u.CachedInputTokens, "output_tokens": u.OutputTokens, "cache_read_input_tokens": u.CachedInputTokens}
	default:
		return object{"promptTokenCount": u.InputTokens, "candidatesTokenCount": u.OutputTokens - u.ReasoningTokens, "totalTokenCount": u.TotalTokens, "cachedContentTokenCount": u.CachedInputTokens, "thoughtsTokenCount": u.ReasoningTokens}
	}
}

func NormalizeError(p Protocol, status int, body []byte) *APIError {
	root, _ := decode(body)
	native := obj(root["error"])
	if native == nil {
		native = root
	}
	kind := nonempty(text(native["type"]), text(native["status"]))
	code := text(native["code"])
	if status < 400 {
		status = statusForKind(nonempty(kind, code))
		if n := number(native["code"]); n >= 400 && n <= 599 {
			status = int(n)
		}
	}
	if status == 0 {
		status = 502
	}
	message := nonempty(text(native["message"]), text(root["message"]), http.StatusText(status), "upstream error")
	return &APIError{Status: status, Type: kindForStatus(status), Code: nonempty(code, kind), Message: message}
}

func statusForKind(kind string) int {
	switch strings.ToLower(kind) {
	case "invalid_request_error", "invalid_argument", "invalid_request":
		return 400
	case "authentication_error", "unauthenticated", "invalid_api_key":
		return 401
	case "permission_error", "permission_denied":
		return 403
	case "not_found_error", "not_found":
		return 404
	case "rate_limit_error", "resource_exhausted", "rate_limit_exceeded":
		return 429
	case "overloaded_error", "unavailable":
		return 503
	default:
		return 502
	}
}

func kindForStatus(status int) string {
	switch status {
	case 401:
		return "authentication_error"
	case 403:
		return "permission_error"
	case 404:
		return "not_found_error"
	case 413:
		return "request_too_large"
	case 429:
		return "rate_limit_error"
	case 503, 529:
		return "overloaded_error"
	}
	if status < 500 {
		return "invalid_request_error"
	}
	return "api_error"
}

// FormatStreamError reports a gateway failure after HTTP headers have been sent.
func FormatStreamError(p Protocol, err *APIError) []byte {
	body := FormatError(p, err)
	if p == OpenAIResponses {
		body, _ = json.Marshal(object{"type": "error", "code": err.Code, "message": err.Message, "param": nil})
	}
	prefix := "data: "
	if p == AnthropicMessages || p == OpenAIResponses {
		prefix = "event: error\ndata: "
	}
	return []byte(prefix + string(body) + "\n\n")
}

func FormatError(p Protocol, err *APIError) []byte {
	kind := nonempty(err.Type, kindForStatus(err.Status))
	data := object{"message": err.Message, "type": kind, "code": err.Code}
	root := object{"error": data}
	switch p {
	case AnthropicMessages:
		root["type"] = "error"
		delete(data, "code")
	case Gemini:
		statuses := map[int]string{400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 403: "PERMISSION_DENIED", 404: "NOT_FOUND", 408: "DEADLINE_EXCEEDED", 413: "RESOURCE_EXHAUSTED", 429: "RESOURCE_EXHAUSTED", 500: "INTERNAL", 502: "UNAVAILABLE", 503: "UNAVAILABLE", 504: "DEADLINE_EXCEEDED"}
		root["error"] = object{"code": err.Status, "message": err.Message, "status": nonempty(statuses[err.Status], "UNKNOWN")}
	default:
		data["param"] = nil
	}
	body, _ := json.Marshal(root)
	return body
}
