package llm

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	portllm "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

// Count decoded bytes without allocating a second copy of the inline file.
// The application still validates the decoded data before storing it.
func inlineFileBytes(encoded string) int {
	if len(encoded) == 0 {
		return 0
	}
	n := base64.StdEncoding.DecodedLen(len(encoded))
	if len(encoded)%4 == 0 {
		if strings.HasSuffix(encoded, "==") {
			return n - 2
		}
		if strings.HasSuffix(encoded, "=") {
			return n - 1
		}
	}
	return n
}

// A final response can repeat earlier stream events. Only a distinct file
// beyond the limit should trigger a warning.
func appendGeneratedFile(out *portllm.GenerateOutput, file portllm.GeneratedFile) {
	size := inlineFileBytes(file.InlineBase64)
	for _, old := range out.GeneratedFiles {
		if file == old || (file.FileID != "" && file.FileID == old.FileID && file.ContainerID == old.ContainerID) {
			return
		}
		size += inlineFileBytes(old.InlineBase64)
	}
	if len(out.GeneratedFiles) >= portllm.MaxGeneratedFiles || size > portllm.MaxGeneratedFileBytes {
		out.GeneratedFilesTruncated = true
		return
	}
	out.GeneratedFiles = append(out.GeneratedFiles, file)
}

// The existing Anthropic parser ties server results to server_tool_use by ID in
// both transports. Never walk tool inputs, stdout, citations or container_upload.
func collectAnthropicFiles(out *portllm.GenerateOutput) {
	for _, call := range out.ServerToolCalls {
		if call.ToolType != "server_tool_use" || call.Status != "completed" || call.ToolCallID == "" || call.OutputJSON == "" {
			continue
		}
		if call.ToolName != "bash_code_execution" && call.ToolName != "code_execution" {
			continue
		}
		var block struct {
			Type      string
			ToolUseID string `json:"tool_use_id"`
			Content   struct {
				Type       string
				ReturnCode *int `json:"return_code"`
				Content    []struct {
					Type   string
					FileID string `json:"file_id"`
				}
			}
		}
		if json.Unmarshal([]byte(call.OutputJSON), &block) != nil || block.ToolUseID != call.ToolCallID || block.Content.ReturnCode == nil || *block.Content.ReturnCode != 0 {
			continue
		}
		prefix := strings.TrimSuffix(block.Type, "_tool_result")
		if prefix != call.ToolName || block.Type != prefix+"_tool_result" || block.Content.Type != prefix+"_result" {
			continue
		}
		for _, f := range block.Content.Content {
			if f.Type == prefix+"_output" && f.FileID != "" {
				appendGeneratedFile(out, portllm.GeneratedFile{FileID: f.FileID})
			}
		}
	}
}

// Gemini aggregates tool telemetry across candidates. For file provenance,
// follow only the first candidate and its own code execution result, even
// when the result and the documents arrive in separate SSE chunks.
type geminiFileState struct {
	candidate string
	executed  bool
}

func (s *geminiFileState) collect(out *portllm.GenerateOutput, response map[string]any) {
	candidate := firstMapItem(asSlice(response["candidates"]))
	content := asMap(candidate["content"])
	if len(content) == 0 {
		return
	}
	if role := getString(content["role"]); role != "" && role != "model" {
		return
	}
	index := "0"
	if raw, ok := candidate["index"]; ok {
		index = getString(raw)
		if index == "" {
			return
		}
	}
	if s.candidate == "" {
		s.candidate = index
	}
	if s.candidate != index {
		return
	}
	for _, raw := range asSlice(content["parts"]) {
		part := asMap(raw)
		if isGeminiThoughtPart(part) {
			continue
		}
		if part["executableCode"] != nil || part["executable_code"] != nil {
			s.executed = false
			continue
		}
		if exec := geminiExecutionResult(part); len(exec) != 0 {
			s.executed = strings.TrimSpace(getString(exec["outcome"])) != "" && geminiCodeExecutionStatus(exec) == "completed"
			continue
		}
		if !s.executed {
			continue
		}
		data := asMap(part["inlineData"])
		if len(data) == 0 {
			data = asMap(part["inline_data"])
		}
		collectGeminiBlob(out, data)
	}
}

func geminiExecutionResult(part map[string]any) map[string]any {
	if result := asMap(part["codeExecutionResult"]); len(result) != 0 {
		return result
	}
	return asMap(part["code_execution_result"])
}

func geminiBlobMIME(blob map[string]any) string {
	if t := strings.TrimSpace(getString(blob["mimeType"])); t != "" {
		return t
	}
	return strings.TrimSpace(getString(blob["mime_type"]))
}

// SVG is a source document, not an inline bitmap. Only collect it after
// successful execution; downstream file validation still checks the bytes.
func isGeminiSVG(mimeType string) bool {
	t, _, _ := strings.Cut(mimeType, ";")
	return strings.EqualFold(strings.TrimSpace(t), "image/svg+xml")
}

func collectGeminiBlob(out *portllm.GenerateOutput, blob map[string]any) {
	encoded, ok := blob["data"].(string)
	if !ok || encoded == "" {
		return
	}
	mimeType := strings.ToLower(geminiBlobMIME(blob))
	if mimeType == "" || strings.HasPrefix(mimeType, "image/") && !isGeminiSVG(mimeType) {
		return
	}
	name := getString(blob["displayName"])
	if name == "" {
		name = getString(blob["display_name"])
	}
	if name == "" {
		name = getString(blob["filename"])
	}
	appendGeneratedFile(out, portllm.GeneratedFile{MIMEType: mimeType, Filename: name, InlineBase64: encoded})
}

// Interactions may include earlier user/model steps. A document is only
// eligible in a model output following a successful execution in this turn.
type interactionFileState struct {
	executed    bool
	outputSteps map[int64]bool
}

func (s *interactionFileState) start(out *portllm.GenerateOutput, step map[string]any) bool {
	switch step["type"] {
	case "user_input":
		out.GeneratedFiles = nil
		out.GeneratedFilesTruncated = false
		clear(s.outputSteps)
		s.executed = false
	case "code_execution_call":
		s.executed = false
	case "code_execution_result":
		call, _ := parseGeminiInteractionServerToolCall(step, true)
		s.acceptResult(call)
	case "model_output":
		if s.executed {
			for _, raw := range asSlice(step["content"]) {
				collectInteractionFile(out, asMap(raw))
			}
			return true
		}
	}
	return false
}

func (s *interactionFileState) acceptResult(call portllm.ToolCall) {
	s.executed = call.ToolCallID != "" && call.Status == "completed" && call.OutputJSON != ""
}

func (s *interactionFileState) collect(parsed map[string]any, eventType string, out *portllm.GenerateOutput) {
	index, ok := geminiInteractionStreamStepIndex(parsed)
	if !ok || s.outputSteps == nil {
		return
	}
	switch eventType {
	case "step.start":
		if s.start(out, asMap(parsed["step"])) {
			s.outputSteps[index] = true
		} else {
			delete(s.outputSteps, index)
		}
	case "step.delta":
		delta := asMap(parsed["delta"])
		if s.outputSteps[index] {
			collectInteractionFile(out, delta)
		}
	case "step.stop":
		delete(s.outputSteps, index)
	}
}

func collectInteractionFile(out *portllm.GenerateOutput, item map[string]any) {
	if !isGeminiThoughtPart(item) && (item["type"] == "document" || item["type"] == "image" && isGeminiSVG(geminiBlobMIME(item))) {
		collectGeminiBlob(out, item)
	}
}
