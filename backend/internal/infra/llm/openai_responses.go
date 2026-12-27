package llm

import (
	"context"
	"encoding/base64"
	"strings"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/textutil"

	portllm "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

// openAIResponsesAdapter 实现 OpenAI Responses API（POST /v1/responses）。
type openAIResponsesAdapter struct {
	client *Client
}

func (a *openAIResponsesAdapter) Name() string { return portllm.AdapterOpenAIResponses }

func (a *openAIResponsesAdapter) Generate(ctx context.Context, route portllm.RouteConfig, input portllm.GenerateInput) (*portllm.GenerateOutput, error) {
	route.Endpoint = portllm.EndpointResponses
	return a.client.generateOpenAICompatible(ctx, route, input)
}

func (a *openAIResponsesAdapter) GenerateStream(ctx context.Context, route portllm.RouteConfig, input portllm.GenerateInput, onEvent func(portllm.GenerateStreamEvent) error) (*portllm.GenerateOutput, error) {
	route.Endpoint = portllm.EndpointResponses
	return a.client.generateStreamOpenAICompatible(ctx, route, input, onEvent)
}

func (a *openAIResponsesAdapter) ListModels(ctx context.Context, route portllm.RouteConfig) ([]portllm.ModelItem, error) {
	return a.client.listModelsOpenAICompatible(ctx, route)
}

type responsesRequestInput struct {
	Adapter               string
	Model                 string
	Generate              portllm.GenerateInput
	Messages              []portllm.Message
	ProviderTools         []map[string]any
	ToolDefinitions       []portllm.ToolDefinition
	ToolsEnabled          bool
	ProviderStreamOptions map[string]any
	Stream                bool
}

func buildResponsesRequestBody(request responsesRequestInput) map[string]any {
	if request.Adapter == portllm.AdapterOpenRouterResponses {
		return buildOpenRouterResponsesRequestBody(request.Model, request.Generate, request.Messages, request.ProviderTools, request.ToolDefinitions, request.ProviderStreamOptions, request.Stream)
	}
	adapter := request.Adapter
	model := request.Model
	input := request.Generate
	promptCache := resolveOpenAIPromptCacheConfig(adapter, input)
	items := buildResponsesAPIInput(request.Messages, &promptCache)
	payload := map[string]any{
		"model":  strings.TrimSpace(model),
		"input":  items,
		"stream": request.Stream,
	}
	if adapter == portllm.AdapterOpenAIResponses && input.Ephemeral {
		payload["store"] = false
	} else if adapter == portllm.AdapterOpenAIResponses && input.ResponsesBackground {
		payload["background"] = true
		payload["store"] = true
	}
	if instructions := strings.TrimSpace(input.Instructions); adapter == portllm.AdapterOpenAIResponses && instructions != "" {
		payload["instructions"] = instructions
	}
	if maxTokens := modelParamInt(input.Options, "max_output_tokens"); maxTokens > 0 {
		payload["max_output_tokens"] = maxTokens
	}
	applyOpenAICompatibleSamplingParams(payload, input.Options, false)
	applyOpenAIResponsesReasoningParams(payload, input.Options)
	applyOpenAIResponsesTextParams(payload, input.Options, adapter == portllm.AdapterOpenAIResponses)
	webSearchTools := []map[string]any{}
	if request.ToolsEnabled && modelParamBool(input.Options, "web_search") && adapter == portllm.AdapterOpenAIResponses {
		webSearchTools = append(webSearchTools, map[string]any{"type": "web_search"})
	}
	nativeTools := append([]map[string]any{}, request.ProviderTools...)
	nativeTools = append(nativeTools, webSearchTools...)
	applyOpenAIPromptCacheRequestFields(payload, promptCache)
	appendToolDeclarations(payload, request.ProviderTools, webSearchTools, buildOpenAITools(request.ToolDefinitions, false))
	// 有状态会话：提供 previous_response_id 时服务端续接存储的历史，
	// input 仅包含本轮新消息，避免全量重传。
	if prevID := strings.TrimSpace(input.PreviousResponseID); !input.Ephemeral && prevID != "" {
		payload["previous_response_id"] = prevID
	}
	if streamOptions := responsesStreamOptions(request.ProviderStreamOptions); request.Stream && len(streamOptions) > 0 {
		payload["stream_options"] = streamOptions
	}
	applyProviderOptions(payload, input.Options, responsesProtectedProviderOptionKeys(adapter, strings.TrimSpace(input.Instructions) != "")...)
	if supportsResponsesIncludeDefaults(adapter) {
		defaultIncludes := responsesDefaultIncludeValues(adapter, request.Stream, nativeTools)
		appendResponseInclude(payload, responseIncludeValues(input.Options, defaultIncludes...)...)
	} else {
		appendResponseInclude(payload, responseIncludeValues(input.Options)...)
	}
	return payload
}

func responsesProtectedProviderOptionKeys(adapter string, hasManagedInstructions bool) []string {
	keys := []string{
		"contents",
		"include",
		"input",
		"messages",
		"model",
		"prompt_cache_key",
		"prompt_cache_options",
		"prompt_cache_retention",
		"previous_response_id",
		"reasoning",
		"response_format",
		"stream",
		"stream_options",
		"system",
		"systemInstruction",
		"text",
		"tools",
	}
	if adapter == portllm.AdapterOpenAIResponses {
		keys = append(keys, "background", "store")
	}
	if adapter != portllm.AdapterOpenAIResponses {
		keys = append(keys, "instructions", "metadata", "prompt")
	} else if hasManagedInstructions {
		keys = append(keys, "instructions")
	}
	return keys
}

func responsesStreamOptions(options map[string]any) map[string]any {
	if len(options) == 0 {
		return nil
	}
	result := map[string]any{}
	if value, ok := options["include_obfuscation"]; ok {
		result["include_obfuscation"] = value
	}
	return result
}

func applyOpenAIResponsesReasoningParams(payload map[string]any, options map[string]any) {
	reasoning := map[string]any{}
	if existing := modelParamMap(options, "reasoning"); len(existing) > 0 {
		for key, value := range existing {
			reasoning[key] = value
		}
	}
	if effort := modelParamString(options, "reasoning_effort"); effort != "" {
		reasoning["effort"] = effort
	}
	if summary := modelParamString(options, "reasoning_summary"); summary != "" {
		reasoning["summary"] = summary
	}
	mergeObjectParam(payload, "reasoning", reasoning)
}

func applyOpenAIResponsesTextParams(payload map[string]any, options map[string]any, allowVerbosity bool) {
	text := map[string]any{}
	if existing := modelParamMap(options, "text"); len(existing) > 0 {
		for key, value := range existing {
			text[key] = value
		}
	}
	if format, ok := normalizedJSONResponseFormat(options); ok {
		text["format"] = format
	}
	if verbosity := modelParamString(options, "verbosity"); verbosity != "" && allowVerbosity {
		text["verbosity"] = verbosity
	}
	mergeObjectParam(payload, "text", text)
}

type responsesProtocolExtension struct {
	matchesAdapter                  func(adapter string) bool
	includeDefaults                 func(stream bool, tools []map[string]any) []string
	serverToolIdentifierKeys        func() []string
	serverToolCallID                func(item map[string]any, itemType string) (string, bool)
	isServerToolCallItem            func(item map[string]any) bool
	isServerToolCallType            func(itemType string) bool
	normalizeServerSideToolUsageKey func(value string, original string) (string, bool)
}

func supportsResponsesIncludeDefaults(adapter string) bool {
	return adapter == portllm.AdapterOpenAIResponses || len(responsesProtocolExtensionsForAdapter(adapter)) > 0
}

func responsesDefaultIncludeValues(adapter string, stream bool, providerTools []map[string]any) []string {
	values := []string{"reasoning.encrypted_content"}
	if adapter == portllm.AdapterOpenAIResponses {
		values = append(values, openAIResponsesDefaultIncludeValues(providerTools)...)
	}
	for _, extension := range responsesProtocolExtensionsForAdapter(adapter) {
		if extension.includeDefaults != nil {
			values = append(values, extension.includeDefaults(stream, providerTools)...)
		}
	}
	return appendUniqueStrings(nil, values...)
}

func openAIResponsesDefaultIncludeValues(tools []map[string]any) []string {
	if !responsesToolsIncludeType(tools, "web_search") {
		return nil
	}
	return []string{"web_search_call.action.sources"}
}

func responsesToolsIncludeType(tools []map[string]any, toolType string) bool {
	expected := strings.TrimSpace(toolType)
	if expected == "" {
		return false
	}
	for _, tool := range tools {
		if strings.TrimSpace(getString(tool["type"])) == expected {
			return true
		}
	}
	return false
}

func buildResponsesAPIInput(messages []portllm.Message, promptCache *openAIPromptCacheConfig) []map[string]any {
	items := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		if len(msg.ToolCalls) > 0 {
			for _, item := range msg.ToolCalls {
				args := strings.TrimSpace(item.ArgumentsJSON)
				if args == "" {
					args = "{}"
				}
				items = append(items, map[string]any{
					"type":      "function_call",
					"call_id":   strings.TrimSpace(item.ToolCallID),
					"name":      strings.TrimSpace(item.ToolName),
					"arguments": args,
				})
			}
			continue
		}
		if len(msg.ToolResults) > 0 {
			for _, item := range msg.ToolResults {
				items = append(items, map[string]any{
					"type":    "function_call_output",
					"call_id": strings.TrimSpace(item.ToolCallID),
					"output":  buildToolResultContent(item),
				})
			}
			continue
		}
		items = append(items, map[string]any{
			"role":    normalizeRole(msg.Role),
			"content": buildResponsesAPIContent(msg, promptCache),
		})
	}
	return items
}

// buildResponsesAPIContent 将消息内容序列化为 Responses API 格式（content 数组）。
func buildResponsesAPIContent(msg portllm.Message, promptCache *openAIPromptCacheConfig) []map[string]any {
	textType := responsesTextContentType(msg.Role)
	if len(msg.Parts) == 0 {
		block := map[string]any{"type": textType, "text": msg.Content}
		appendOpenAIPromptCacheBreakpoint(block, msg.CacheControl, promptCache)
		return []map[string]any{block}
	}
	parts := make([]map[string]any, 0, len(msg.Parts))
	for _, part := range msg.Parts {
		switch part.Kind {
		case portllm.ContentPartImage:
			if normalizeRole(msg.Role) == "assistant" {
				continue
			}
			if len(part.Data) == 0 {
				continue
			}
			mime := strings.TrimSpace(part.MimeType)
			if mime == "" {
				mime = "image/jpeg"
			}
			b64 := base64.StdEncoding.EncodeToString(part.Data)
			block := map[string]any{
				"type":      "input_image",
				"image_url": "data:" + mime + ";base64," + b64,
			}
			appendOpenAIPromptCacheBreakpoint(block, part.CacheControl, promptCache)
			parts = append(parts, block)
		case portllm.ContentPartDocument:
			if normalizeRole(msg.Role) == "assistant" || len(part.Data) == 0 {
				continue
			}
			block := map[string]any{
				"type":      "input_file",
				"filename":  nativeDocumentFileName(part),
				"file_data": nativeDocumentDataURL(part),
			}
			appendOpenAIPromptCacheBreakpoint(block, part.CacheControl, promptCache)
			parts = append(parts, block)
		default: // text, file
			text := part.Text
			if strings.TrimSpace(text) == "" {
				continue
			}
			block := map[string]any{
				"type": textType,
				"text": text,
			}
			appendOpenAIPromptCacheBreakpoint(block, part.CacheControl, promptCache)
			parts = append(parts, block)
		}
	}
	if len(parts) == 0 {
		block := map[string]any{"type": textType, "text": msg.Content}
		appendOpenAIPromptCacheBreakpoint(block, msg.CacheControl, promptCache)
		return []map[string]any{block}
	}
	if msg.CacheControl != nil {
		for index := len(parts) - 1; index >= 0; index-- {
			if appendOpenAIPromptCacheBreakpoint(parts[index], msg.CacheControl, promptCache) {
				break
			}
		}
	}
	return parts
}

func responsesTextContentType(role string) string {
	if normalizeRole(role) == "assistant" {
		return "output_text"
	}
	return "input_text"
}

func applyResponsesStreamEvent(
	adapter string,
	eventName string,
	parsed map[string]any,
	rawBody string,
	result *portllm.GenerateOutput,
	onEvent func(portllm.GenerateStreamEvent) error,
) error {
	eventType := strings.TrimSpace(getString(parsed["type"]))
	if eventType == "" {
		eventType = strings.TrimSpace(eventName)
	}

	if call, ok := parseResponsesServerToolStatusEvent(eventType, parsed); ok {
		appendUniqueToolCall(&result.ServerToolCalls, call)
		if onEvent != nil {
			return onEvent(portllm.GenerateStreamEvent{
				ServerToolCall: &call,
				ResponseID:     result.ResponseID,
			})
		}
		return nil
	}

	switch eventType {
	case "response.created":
		var eventErr error
		if responseID := strings.TrimSpace(getStringFromPath(parsed, "response", "id")); responseID != "" {
			result.ResponseID = responseID
			if onEvent != nil {
				eventErr = onEvent(portllm.GenerateStreamEvent{ResponseID: responseID})
			}
		}
		if serviceTier := strings.TrimSpace(getStringFromPath(parsed, "response", "service_tier")); serviceTier != "" {
			result.Usage.ServiceTier = serviceTier
		}
		return eventErr
	case "response.output_item.added", "response.output_item.in_progress":
		return mergeResponsesStreamOutputItem(result, asMap(parsed["item"]), onEvent)
	case "response.output_item.done":
		return mergeResponsesStreamOutputItem(result, asMap(parsed["item"]), onEvent)
	case "response.custom_tool_call_input.delta", "response.custom_tool_call_input.done":
		return mergeResponsesCustomToolInputEvent(result, parsed, onEvent)
	case "response.output_text.delta":
		delta := getString(parsed["delta"])
		if delta == "" {
			return nil
		}
		result.Text += delta
		if onEvent != nil {
			return onEvent(portllm.GenerateStreamEvent{
				Delta:      delta,
				ResponseID: result.ResponseID,
			})
		}
	case "response.output_text.done":
		text := textutil.FirstNonEmpty(getString(parsed["text"]), getString(parsed["delta"]))
		if text != "" && !strings.Contains(result.Text, text) {
			result.Text += text
		}
	case "response.refusal.delta":
		delta := getString(parsed["delta"])
		if delta == "" {
			return nil
		}
		result.Text += delta
		if onEvent != nil {
			return onEvent(portllm.GenerateStreamEvent{
				Delta:      delta,
				ResponseID: result.ResponseID,
			})
		}
	case "response.refusal.done":
		text := textutil.FirstNonEmpty(getString(parsed["refusal"]), getString(parsed["text"]), getString(parsed["delta"]))
		if text != "" && !strings.Contains(result.Text, text) {
			result.Text += text
		}
	case "response.image_generation_call.partial_image":
		image, ok := parseResponsesPartialImage(parsed)
		if !ok || onEvent == nil {
			return nil
		}
		return onEvent(portllm.GenerateStreamEvent{
			GeneratedImage:        &image,
			GeneratedImageIndex:   toInt64(parsed["partial_image_index"]),
			GeneratedImagePartial: true,
			ResponseID:            result.ResponseID,
		})
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta", "response.thinking.delta":
		reasoning := parseResponsesReasoningDelta(eventType, parsed)
		if reasoning == nil || reasoning.Text == "" {
			return nil
		}
		mergeReasoningDeltaOutput(&result.Reasoning, reasoning)
		if onEvent != nil {
			return onEvent(portllm.GenerateStreamEvent{
				Reasoning:  reasoning,
				ResponseID: result.ResponseID,
			})
		}
	case "response.reasoning_summary_text.done", "response.reasoning_text.done", "response.thinking.done":
		reasoning := parseResponsesReasoningDone(eventType, parsed)
		if reasoning == nil || reasoning.Text == "" {
			return nil
		}
		if result.Reasoning == nil || !reasoningOutputContains(result.Reasoning, reasoning.Text) {
			mergeReasoningDeltaOutput(&result.Reasoning, reasoning)
		}
	case "response.completed":
		output := buildGenerateOutputFromParsedForAdapter(portllm.EndpointResponses, adapter, asMap(parsed["response"]), false)
		if result.Reasoning == nil && output.Reasoning != nil && onEvent != nil {
			if text := textutil.FirstNonEmpty(output.Reasoning.Text, output.Reasoning.Summary); text != "" {
				if err := onEvent(portllm.GenerateStreamEvent{
					Reasoning: &portllm.ReasoningDelta{
						EventType:        eventType,
						ItemID:           output.Reasoning.ItemID,
						Status:           output.Reasoning.Status,
						Kind:             "content_text",
						Text:             text,
						EncryptedContent: output.Reasoning.EncryptedContent,
					},
					ResponseID: textutil.FirstNonEmpty(result.ResponseID, output.ResponseID),
				}); err != nil {
					return err
				}
			}
		}
		mergeGenerateOutput(result, output)
		if output.Usage != (portllm.Usage{}) && onEvent != nil {
			return onEvent(portllm.GenerateStreamEvent{
				Usage:      output.Usage,
				ResponseID: result.ResponseID,
			})
		}
	case "response.failed", "response.error":
		return parseResponsesStreamErrorEvent(parsed, rawBody)
	}

	return nil
}

func parseResponsesServerToolStatusEvent(eventType string, parsed map[string]any) (portllm.ToolCall, bool) {
	value := strings.TrimSpace(eventType)
	if !strings.HasPrefix(value, "response.") {
		return portllm.ToolCall{}, false
	}
	status := ""
	for _, suffix := range []string{".in_progress", ".searching", ".generating", ".completed", ".failed", ".error"} {
		if strings.HasSuffix(value, suffix) {
			status = strings.TrimPrefix(suffix, ".")
			value = strings.TrimSuffix(strings.TrimPrefix(value, "response."), suffix)
			break
		}
	}
	if status == "" || !isResponsesServerToolCallType(value) {
		return portllm.ToolCall{}, false
	}
	item := cloneMap(asMap(parsed["item"]))
	if len(item) == 0 {
		item = make(map[string]any)
	}
	mergeMapValueIfEmpty(item, "type", value)
	mergeMapValueIfEmpty(item, "status", status)
	for _, key := range responseServerToolIdentifierKeys() {
		mergeMapValueIfEmpty(item, key, parsed[key])
	}
	for _, key := range []string{"action", "arguments", "input", "query", "output", "outputs", "results", "search_results", "sources", "citations", "data", "items", "content", "response", "result", "error"} {
		mergeMapValueIfEmpty(item, key, parsed[key])
	}
	return parseResponseServerToolCall(item), true
}

func responseServerToolIdentifierKeys() []string {
	keys := []string{"item_id", "id", "call_id", "tool_call_id"}
	for _, extension := range allResponsesProtocolExtensions() {
		if extension.serverToolIdentifierKeys != nil {
			keys = append(keys, extension.serverToolIdentifierKeys()...)
		}
	}
	return keys
}

func mergeResponsesStreamOutputItem(
	result *portllm.GenerateOutput,
	item map[string]any,
	onEvent func(portllm.GenerateStreamEvent) error,
) error {
	if result == nil || len(item) == 0 {
		return nil
	}
	if !isResponsesServerToolCallItem(item) {
		mergeResponsesOutputItem(result, item, false)
		return nil
	}
	call := parseResponseServerToolCall(item)
	appendUniqueToolCall(&result.ServerToolCalls, call)
	result.Citations = appendUniqueStrings(result.Citations, parseResponseCitations(item)...)
	if onEvent == nil {
		return nil
	}
	return onEvent(portllm.GenerateStreamEvent{
		ServerToolCall: &call,
		ResponseID:     result.ResponseID,
	})
}

func mergeResponsesCustomToolInputEvent(
	result *portllm.GenerateOutput,
	parsed map[string]any,
	onEvent func(portllm.GenerateStreamEvent) error,
) error {
	if result == nil {
		return nil
	}
	itemID := textutil.FirstNonEmpty(getString(parsed["item_id"]), getString(parsed["call_id"]), getString(parsed["id"]))
	if itemID == "" {
		return nil
	}
	input := textutil.FirstNonEmpty(getString(parsed["delta"]), getString(parsed["input"]))
	done := strings.HasSuffix(strings.TrimSpace(getString(parsed["type"])), ".done")
	if call, ok := updateToolCallInput(&result.ServerToolCalls, itemID, input, done); ok {
		if onEvent != nil {
			return onEvent(portllm.GenerateStreamEvent{
				ServerToolCall: &call,
				ResponseID:     result.ResponseID,
			})
		}
		return nil
	}
	updateToolCallInput(&result.ToolCalls, itemID, input, done)
	return nil
}

func parseResponsesStreamErrorEvent(parsed map[string]any, rawBody string) error {
	errorPayload := asMap(parsed["error"])
	if len(errorPayload) == 0 {
		errorPayload = asMap(asMap(parsed["response"])["error"])
	}
	statusCode := streamErrorStatusCode(parsed, errorPayload)
	message := textutil.FirstNonEmpty(
		getString(errorPayload["message"]),
		getString(errorPayload["msg"]),
		getString(parsed["message"]),
		"responses stream returned an error event",
	)
	return &portllm.UpstreamError{
		StatusCode: statusCode,
		Message:    message,
		Body:       rawBody,
	}
}

func parseResponsesOutput(adapter string, parsed map[string]any, result *portllm.GenerateOutput) {
	result.Text = getString(parsed["output_text"])
	outputItems := asSlice(parsed["output"])
	// 同时覆盖非流式响应和 SSE response.completed，绝不从增量文本推断文件。
	if adapter == portllm.AdapterOpenAIResponses && getString(parsed["status"]) == "completed" {
		collectResponseFiles(result, outputItems)
	}
	textChunks := make([]string, 0, len(outputItems))

	for _, raw := range outputItems {
		item := asMap(raw)
		if chunk := mergeResponsesOutputItem(result, item, true); chunk != "" {
			textChunks = append(textChunks, chunk)
		}
	}

	if result.Text == "" && len(textChunks) > 0 {
		result.Text = strings.Join(textChunks, "")
	}

	mergeResponsesTopLevelToolCalls(result, parsed["tool_calls"])

	result.Usage = parseOpenAICompatibleUsageForAdapter(adapter, parsed)
	result.ServerSideToolUsage = parseServerSideToolUsage(parsed)
	result.Citations = appendUniqueStrings(result.Citations, parseResponseCitations(parsed)...)
}

func mergeResponsesTopLevelToolCalls(result *portllm.GenerateOutput, raw any) {
	if result == nil {
		return
	}
	for _, value := range asSlice(raw) {
		item := asMap(value)
		if len(item) == 0 {
			continue
		}
		if isResponsesServerToolCallItem(item) {
			appendUniqueToolCall(&result.ServerToolCalls, parseResponseServerToolCall(item))
			result.Citations = appendUniqueStrings(result.Citations, parseResponseCitations(item)...)
			continue
		}
		itemType := strings.TrimSpace(getString(item["type"]))
		if isResponsesClientToolCallType(itemType) {
			appendUniqueToolCall(&result.ToolCalls, parseResponseToolCall(item))
		}
	}
}

func mergeReasoningDeltaOutput(dst **portllm.ReasoningOutput, delta *portllm.ReasoningDelta) {
	if delta == nil {
		return
	}
	if *dst == nil {
		*dst = &portllm.ReasoningOutput{}
	}
	if strings.TrimSpace(delta.ItemID) != "" {
		(*dst).ItemID = strings.TrimSpace(delta.ItemID)
	}
	if strings.TrimSpace(delta.Status) != "" {
		(*dst).Status = strings.TrimSpace(delta.Status)
	}
	switch delta.Kind {
	case "summary_text":
		(*dst).Summary += delta.Text
	default:
		(*dst).Text += delta.Text
	}
	if strings.TrimSpace(delta.Signature) != "" {
		(*dst).Signature = strings.TrimSpace(delta.Signature)
	}
	if strings.TrimSpace(delta.EncryptedContent) != "" {
		(*dst).EncryptedContent = strings.TrimSpace(delta.EncryptedContent)
	}
}

func parseResponsesReasoningDelta(eventType string, parsed map[string]any) *portllm.ReasoningDelta {
	text := extractReasoningDeltaText(parsed["delta"])
	if text == "" {
		return nil
	}

	kind := "content_text"
	if strings.Contains(eventType, "summary") {
		kind = "summary_text"
	}

	return &portllm.ReasoningDelta{
		EventType:        eventType,
		ItemID:           textutil.FirstNonEmpty(getString(parsed["item_id"]), getStringFromPath(parsed, "item", "id")),
		Status:           textutil.FirstNonEmpty(getString(parsed["status"]), getStringFromPath(parsed, "item", "status")),
		Kind:             kind,
		Text:             text,
		EncryptedContent: textutil.FirstNonEmpty(getString(parsed["encrypted_content"]), getStringFromPath(parsed, "item", "encrypted_content")),
	}
}

func parseResponsesReasoningDone(eventType string, parsed map[string]any) *portllm.ReasoningDelta {
	text := textutil.FirstNonEmpty(
		extractReasoningDeltaText(parsed["text"]),
		extractReasoningDeltaText(parsed["summary"]),
		extractReasoningDeltaText(parsed["delta"]),
	)
	if text == "" {
		return nil
	}

	kind := "content_text"
	if strings.Contains(eventType, "summary") {
		kind = "summary_text"
	}

	return &portllm.ReasoningDelta{
		EventType:        eventType,
		ItemID:           textutil.FirstNonEmpty(getString(parsed["item_id"]), getStringFromPath(parsed, "item", "id")),
		Status:           textutil.FirstNonEmpty(getString(parsed["status"]), getStringFromPath(parsed, "item", "status")),
		Kind:             kind,
		Text:             text,
		EncryptedContent: textutil.FirstNonEmpty(getString(parsed["encrypted_content"]), getStringFromPath(parsed, "item", "encrypted_content")),
	}
}

func reasoningOutputContains(output *portllm.ReasoningOutput, text string) bool {
	if output == nil || strings.TrimSpace(text) == "" {
		return false
	}
	return strings.Contains(output.Text, text) || strings.Contains(output.Summary, text)
}

func parseReasoningOutputItem(item map[string]any) *portllm.ReasoningOutput {
	if len(item) == 0 {
		return nil
	}

	summaryParts := make([]string, 0)
	for _, raw := range asSlice(item["summary"]) {
		if text := extractReasoningDeltaText(raw); text != "" {
			summaryParts = append(summaryParts, text)
		}
	}

	contentParts := make([]string, 0)
	for _, raw := range asSlice(item["content"]) {
		if text := extractReasoningDeltaText(raw); text != "" {
			contentParts = append(contentParts, text)
		}
	}

	text := strings.Join(contentParts, "")
	if text == "" {
		text = extractReasoningDeltaText(item["text"])
	}

	result := &portllm.ReasoningOutput{
		ItemID:           getString(item["id"]),
		Status:           getString(item["status"]),
		Summary:          strings.Join(summaryParts, ""),
		Text:             text,
		EncryptedContent: getString(item["encrypted_content"]),
	}
	if strings.TrimSpace(result.ItemID) == "" &&
		strings.TrimSpace(result.Status) == "" &&
		strings.TrimSpace(result.Summary) == "" &&
		strings.TrimSpace(result.Text) == "" &&
		strings.TrimSpace(result.EncryptedContent) == "" {
		return nil
	}
	return result
}

func mergeReasoningOutput(dst **portllm.ReasoningOutput, src *portllm.ReasoningOutput) {
	if src == nil {
		return
	}
	if *dst == nil {
		value := *src
		*dst = &value
		return
	}
	if strings.TrimSpace(src.ItemID) != "" {
		(*dst).ItemID = strings.TrimSpace(src.ItemID)
	}
	if strings.TrimSpace(src.Status) != "" {
		(*dst).Status = strings.TrimSpace(src.Status)
	}
	if strings.TrimSpace(src.Summary) != "" {
		(*dst).Summary = strings.TrimSpace(src.Summary)
	}
	if strings.TrimSpace(src.Text) != "" {
		(*dst).Text = strings.TrimSpace(src.Text)
	}
	if strings.TrimSpace(src.Signature) != "" {
		(*dst).Signature = strings.TrimSpace(src.Signature)
	}
	if strings.TrimSpace(src.EncryptedContent) != "" {
		(*dst).EncryptedContent = strings.TrimSpace(src.EncryptedContent)
	}
}

func mergeResponsesOutputItem(result *portllm.GenerateOutput, item map[string]any, collectText bool) string {
	if result == nil || len(item) == 0 {
		return ""
	}
	itemType := strings.TrimSpace(getString(item["type"]))
	switch {
	case itemType == "reasoning":
		mergeReasoningOutput(&result.Reasoning, parseReasoningOutputItem(item))
	case isResponsesServerToolCallItem(item):
		if image, ok := parseResponsesGeneratedImage(item); ok {
			result.GeneratedImages = appendUniqueGeneratedImage(result.GeneratedImages, image)
		}
		appendUniqueToolCall(&result.ServerToolCalls, parseResponseServerToolCall(item))
		result.Citations = appendUniqueStrings(result.Citations, parseResponseCitations(item)...)
	case isResponsesClientToolCallType(itemType):
		appendUniqueToolCall(&result.ToolCalls, parseResponseToolCall(item))
	default:
		result.Citations = appendUniqueStrings(result.Citations, parseResponseCitations(item)...)
		if collectText {
			return extractOutputTextChunk(item)
		}
	}
	return ""
}

func parseResponseToolCall(item map[string]any) portllm.ToolCall {
	arguments := normalizeJSONString(item["arguments"])
	if arguments == "" {
		arguments = normalizeJSONString(item["input"])
	}
	if arguments == "" {
		arguments = "{}"
	}

	toolCallID := strings.TrimSpace(getString(item["call_id"]))
	if toolCallID == "" {
		toolCallID = strings.TrimSpace(getString(item["id"]))
	}

	toolName := strings.TrimSpace(getString(item["name"]))
	if toolName == "" {
		toolName = strings.TrimSpace(getStringFromPath(item, "function", "name"))
	}

	toolType := strings.TrimSpace(getString(item["type"]))
	if toolType == "" {
		toolType = "function"
	}

	status := strings.TrimSpace(getString(item["status"]))
	if status == "" {
		status = "requested"
	}

	return portllm.ToolCall{
		ToolCallID:    toolCallID,
		ToolType:      toolType,
		ToolName:      toolName,
		ArgumentsJSON: arguments,
		Status:        status,
	}
}

func parseResponseServerToolCall(item map[string]any) portllm.ToolCall {
	itemType := strings.TrimSpace(getString(item["type"]))
	if itemType == "" {
		itemType = "server_tool_call"
	}
	toolCallID := responseServerToolCallID(item, itemType)
	toolName := textutil.FirstNonEmpty(getString(item["name"]), responseServerToolNameFromType(itemType))
	status := textutil.FirstNonEmpty(getString(item["status"]), "completed")
	actionInputJSON, actionOutputJSON := splitResponsesServerToolAction(item["action"])
	inputJSON := textutil.FirstNonEmpty(
		actionInputJSON,
		normalizeJSONString(item["arguments"]),
		normalizeJSONString(item["input"]),
		normalizeJSONString(item["query"]),
	)
	outputJSON := textutil.FirstNonEmpty(
		normalizeJSONString(item["output"]),
		normalizeJSONString(item["outputs"]),
		normalizeJSONString(item["results"]),
		normalizeJSONString(item["search_results"]),
		normalizeJSONString(item["sources"]),
		normalizeJSONString(item["citations"]),
		normalizeJSONString(item["data"]),
		normalizeJSONString(item["items"]),
		normalizeJSONString(item["content"]),
		normalizeJSONString(item["response"]),
		normalizeJSONString(item["result"]),
		actionOutputJSON,
	)
	if isResponsesImageGenerationCallType(itemType) {
		outputJSON = responsesImageGenerationToolOutputJSON(item)
	}
	errorJSON := normalizeJSONString(item["error"])
	return portllm.ToolCall{
		ToolCallID:    toolCallID,
		ToolType:      itemType,
		ToolName:      toolName,
		ArgumentsJSON: inputJSON,
		Status:        status,
		OutputJSON:    outputJSON,
		ErrorJSON:     errorJSON,
	}
}

// parseResponsesPartialImage 解析 Responses 图片生成过程中的预览帧。
func parseResponsesPartialImage(parsed map[string]any) (portllm.GeneratedImage, bool) {
	b64 := strings.TrimSpace(getString(parsed["partial_image_b64"]))
	if b64 == "" {
		return portllm.GeneratedImage{}, false
	}
	return portllm.GeneratedImage{
		B64JSON:  b64,
		MIMEType: openAIImageMIMEType(getString(parsed["output_format"])),
	}, true
}

// parseResponsesGeneratedImage 从最终 image_generation_call 中提取可持久化图片。
func parseResponsesGeneratedImage(item map[string]any) (portllm.GeneratedImage, bool) {
	if !isResponsesImageGenerationCallType(getString(item["type"])) {
		return portllm.GeneratedImage{}, false
	}
	outputFormat := getString(item["output_format"])
	revisedPrompt := strings.TrimSpace(getString(item["revised_prompt"]))
	if b64 := strings.TrimSpace(getString(item["result"])); b64 != "" {
		return portllm.GeneratedImage{
			B64JSON:       b64,
			MIMEType:      openAIImageMIMEType(outputFormat),
			RevisedPrompt: revisedPrompt,
		}, true
	}
	image, ok := parseOpenAIImagePayload(asMap(item["result"]), outputFormat)
	if !ok {
		image, ok = parseOpenAIImagePayload(item, outputFormat)
	}
	if !ok {
		return portllm.GeneratedImage{}, false
	}
	if image.RevisedPrompt == "" {
		image.RevisedPrompt = revisedPrompt
	}
	return image, true
}

// appendUniqueGeneratedImage 合并同一响应内重复出现的最终图片结果。
func appendUniqueGeneratedImage(images []portllm.GeneratedImage, image portllm.GeneratedImage) []portllm.GeneratedImage {
	for _, existing := range images {
		if existing.B64JSON != "" && existing.B64JSON == image.B64JSON {
			return images
		}
		if existing.URL != "" && existing.URL == image.URL {
			return images
		}
	}
	return append(images, image)
}

// isResponsesImageGenerationCallType 判断 Responses 输出项是否为图片生成结果。
func isResponsesImageGenerationCallType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "image_generation_call", "image_generation_call_output":
		return true
	default:
		return false
	}
}

// responsesImageGenerationToolOutputJSON 只保留图片工具元数据，避免把 base64 写入 trace。
func responsesImageGenerationToolOutputJSON(item map[string]any) string {
	payload := make(map[string]any)
	for _, key := range []string{"background", "output_format", "quality", "revised_prompt", "size", "status"} {
		if value, ok := item[key]; ok {
			payload[key] = value
		}
	}
	if _, ok := parseResponsesGeneratedImage(item); ok {
		payload["image_generated"] = true
	}
	if result := asMap(item["result"]); len(result) > 0 {
		if imageURL := strings.TrimSpace(getString(result["url"])); imageURL != "" {
			payload["url"] = imageURL
		}
	}
	return normalizeJSONString(payload)
}

func responseServerToolCallID(item map[string]any, itemType string) string {
	for _, extension := range allResponsesProtocolExtensions() {
		if extension.serverToolCallID == nil {
			continue
		}
		if toolCallID, ok := extension.serverToolCallID(item, itemType); ok {
			return toolCallID
		}
	}
	return textutil.FirstNonEmpty(
		getString(item["item_id"]),
		getString(item["call_id"]),
		getString(item["id"]),
		getString(item["tool_call_id"]),
	)
}

func responseServerToolNameFromType(itemType string) string {
	value := strings.TrimSpace(itemType)
	for _, suffix := range []string{"_call_output", "_call"} {
		value = strings.TrimSuffix(value, suffix)
	}
	return value
}

func splitResponsesServerToolAction(raw any) (string, string) {
	action := asMap(raw)
	if len(action) == 0 {
		return normalizeJSONString(raw), ""
	}
	input := cloneMap(action)
	delete(input, "sources")
	output := make(map[string]any)
	if query := strings.TrimSpace(getString(action["query"])); query != "" {
		output["query"] = query
	}
	if actionType := strings.TrimSpace(getString(action["type"])); actionType != "" {
		output["type"] = actionType
	}
	if sources := asSlice(action["sources"]); len(sources) > 0 {
		output["sources"] = sources
	}
	outputJSON := ""
	if len(output) > 0 && len(asSlice(output["sources"])) > 0 {
		outputJSON = normalizeJSONString(output)
	}
	return normalizeJSONString(input), outputJSON
}

func isResponsesServerToolCallItem(item map[string]any) bool {
	itemType := strings.TrimSpace(getString(item["type"]))
	if isResponsesServerToolCallType(itemType) {
		return true
	}
	for _, extension := range allResponsesProtocolExtensions() {
		if extension.isServerToolCallItem != nil && extension.isServerToolCallItem(item) {
			return true
		}
	}
	return false
}

func isResponsesServerToolCallType(itemType string) bool {
	switch strings.TrimSpace(itemType) {
	case "web_search_call",
		"web_search_call_output",
		"file_search_call",
		"file_search_call_output",
		"code_interpreter_call",
		"code_interpreter_call_output",
		"code_execution_call",
		"code_execution_call_output",
		"collections_search_call",
		"collections_search_call_output",
		"attachment_search_call",
		"attachment_search_call_output",
		"computer_call",
		"computer_call_output",
		"mcp_call",
		"mcp_call_output",
		"image_generation_call",
		"image_generation_call_output",
		"shell_call",
		"shell_call_output",
		"local_shell_call",
		"local_shell_call_output":
		return true
	default:
		for _, extension := range allResponsesProtocolExtensions() {
			if extension.isServerToolCallType != nil && extension.isServerToolCallType(itemType) {
				return true
			}
		}
		return false
	}
}

func isResponsesClientToolCallType(itemType string) bool {
	value := strings.TrimSpace(itemType)
	if value == "" {
		return false
	}
	if value == "function_call" || value == "tool_call" || value == "custom_tool_call" {
		return true
	}
	return strings.HasSuffix(value, "_tool_call") && !isResponsesServerToolCallType(value)
}

func parseResponseCitations(parsed map[string]any) []string {
	if len(parsed) == 0 {
		return nil
	}
	result := make([]string, 0)
	for _, key := range []string{"citations", "sources", "urls"} {
		for _, raw := range asSlice(parsed[key]) {
			if text := textutil.FirstNonEmpty(getString(raw), getStringFromPath(asMap(raw), "url"), getStringFromPath(asMap(raw), "uri")); text != "" {
				result = append(result, text)
			}
		}
	}
	collectResponseCitationURLs(parsed, &result)
	return appendUniqueStrings(nil, result...)
}

func collectResponseCitationURLs(raw any, result *[]string) {
	if result == nil {
		return
	}
	switch value := raw.(type) {
	case []any:
		for _, item := range value {
			collectResponseCitationURLs(item, result)
		}
	case map[string]any:
		itemType := strings.TrimSpace(getString(value["type"]))
		switch itemType {
		case "url_citation", "file_citation":
			if text := textutil.FirstNonEmpty(
				getString(value["url"]),
				getString(value["uri"]),
				getStringFromPath(value, "url_citation", "url"),
				getStringFromPath(value, "file_citation", "url"),
			); text != "" {
				*result = append(*result, text)
			}
		}
		if text := textutil.FirstNonEmpty(getString(value["url"]), getString(value["uri"])); text != "" {
			*result = append(*result, text)
		}
		for _, key := range []string{"action", "content", "annotations", "output", "outputs", "results", "search_results", "sources", "citations", "url_citation", "file_citation", "data", "items", "response", "result"} {
			collectResponseCitationURLs(value[key], result)
		}
	}
}

func parseServerSideToolUsage(parsed map[string]any) map[string]int64 {
	usage := asMap(parsed["usage"])
	if len(usage) == 0 {
		return nil
	}
	raw := asMap(usage["server_side_tool_usage"])
	if len(raw) == 0 {
		raw = asMap(usage["tool_usage"])
	}
	if len(raw) == 0 {
		raw = asMap(usage["server_side_tool_usage_details"])
	}
	if len(raw) == 0 {
		return nil
	}
	result := make(map[string]int64, len(raw))
	for key, value := range raw {
		if normalized := normalizeServerSideToolUsageKey(key); normalized != "" {
			result[normalized] = toInt64(value)
		}
	}
	return result
}

func normalizeServerSideToolUsageKey(key string) string {
	value := strings.TrimSpace(key)
	value = strings.TrimSuffix(value, "_calls")
	value = strings.TrimSuffix(value, "_call")
	switch value {
	case "web_search", "code_interpreter", "image_generation", "shell", "file_search", "mcp", "document_search":
		return value
	default:
		for _, extension := range allResponsesProtocolExtensions() {
			if extension.normalizeServerSideToolUsageKey == nil {
				continue
			}
			if normalized, ok := extension.normalizeServerSideToolUsageKey(value, key); ok {
				return normalized
			}
		}
		return key
	}
}

func extractOutputTextChunk(item map[string]any) string {
	if chunk := extractContentText(item["content"]); chunk != "" {
		return chunk
	}
	if chunk := getString(item["text"]); chunk != "" {
		return chunk
	}
	return ""
}
