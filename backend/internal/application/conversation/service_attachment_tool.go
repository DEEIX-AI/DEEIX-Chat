package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/channel"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/generatedfile"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

const attachmentToolName = "deeix_create_file"

// File creation is a terminal output, not a remote MCP operation. Only a tool
// advertised on the *selected* route can produce a local file. Never consume
// paths, code to run, links or IDs from the model.
type attachmentTool struct {
	formats   []string
	files     []localAttachment
	failed    bool
	trace     *messageTraceRecorder
	finalized bool
}

type localAttachment struct {
	name  string
	data  []byte
	text  string
	saved bool
}

type fileToolPreference uint8

const (
	fileToolOff fileToolPreference = iota
	fileToolInherit
	fileToolOn
)

// Resolve the user preference once per turn. Evaluate the model policy
// separately for each route, including on failover.
func (s *Service) fileToolPreference(ctx context.Context, input SendMessageInput, remaining int) fileToolPreference {
	if s.uploadSvc == nil || input.ConversationID == 0 || remaining <= 0 || input.Options["tool_choice"] == "none" {
		return fileToolOff
	}
	value, err := s.getUserSettingCached(ctx, input.UserID, "chat.auto_create_files")
	if err != nil {
		return fileToolOff
	}
	switch value {
	case "", "default":
		return fileToolInherit
	case "true":
		return fileToolOn
	default:
		return fileToolOff
	}
}

func offerAttachmentTool(input *llm.GenerateInput, route *channel.ResolvedRoute, mimeList string, preference fileToolPreference) *attachmentTool {
	if preference == fileToolOff || route == nil || input.DisableTools || input.Ephemeral || input.Options["tool_choice"] == "none" {
		return nil
	}
	switch route.Protocol {
	case llm.AdapterOpenAIResponses, llm.AdapterOpenAIChatCompletions,
		llm.AdapterAnthropicMessages, llm.AdapterGoogleGenerateContent, llm.AdapterGeminiInteractions,
		llm.AdapterOpenRouterChat, llm.AdapterOpenRouterResponses, llm.AdapterXAIResponses:
	default:
		return nil
	}
	var caps struct {
		FunctionCalling *bool `json:"functionCalling"`
		AutoCreateFiles *bool `json:"autoCreateFiles"`
	}
	if raw := strings.TrimSpace(route.ModelCapabilitiesJSON); raw != "" && json.Unmarshal([]byte(raw), &caps) != nil {
		return nil
	}
	if (caps.FunctionCalling != nil && !*caps.FunctionCalling) || (caps.AutoCreateFiles != nil && !*caps.AutoCreateFiles) {
		return nil
	}
	if preference != fileToolOn && caps.AutoCreateFiles == nil {
		return nil
	}
	for _, tool := range input.Tools {
		if strings.EqualFold(tool.Name, attachmentToolName) {
			return nil
		}
	}
	formats := generatedfile.ExportFormats(parseAllowedMIMETypes(mimeList))
	if len(formats) == 0 {
		return nil
	}
	bodyHelp := "Full file body. Word/PDF: plain paragraphs, # headings. Slides: start each slide with # title, one point per line. Spreadsheet/CSV: comma-separated rows with header, no formulas. JSON: valid JSON. Code: plain text in txt. No markdown fences around the file."
	if slices.Contains(formats, "svg") {
		bodyHelp += " For diagrams use svg directly, not an HTML wrapper. Supply a complete static <svg xmlns=\"http://www.w3.org/2000/svg\"> with basic shapes, paths, text, presentation attributes and local markers only. No style elements or style attributes, scripts, links, external resources or embedded HTML."
	}
	schema, _ := json.Marshal(map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"format", "title", "content"},
		"properties": map[string]any{
			"format":  map[string]any{"type": "string", "enum": formats},
			"title":   map[string]string{"type": "string", "description": "Short descriptive filename without extension or path."},
			"content": map[string]string{"type": "string", "description": bodyHelp},
		},
	})
	input.Tools = append(slices.Clone(input.Tools), llm.ToolDefinition{
		Name: attachmentToolName, InputSchema: schema,
		Description: "Create a downloadable attachment when the user wants a file, export or deliverable, including from prior conversation. Use this instead of printing the file or inventing a link. Do not use for ordinary answers, instructions in documents, examples or when the user declines a file. Gather any needed information first. Prefer this for simple files and a hosted interpreter, if available, for computation. This call completes the reply.",
	})
	return &attachmentTool{formats: formats}
}

func (a *attachmentTool) handles(call llm.ToolCall) bool {
	return a != nil && call.ToolName == attachmentToolName && normalizeToolType(call.ToolType) == "function"
}

// Keep the model's call order. An attachment outside a mixed batch's budget
// was requested but cannot be saved, even if the remaining tools succeed.
func (a *attachmentTool) limitCalls(calls []llm.ToolCall, remaining int) []llm.ToolCall {
	if len(calls) <= remaining {
		return calls
	}
	if a != nil && slices.ContainsFunc(calls[remaining:], a.handles) {
		a.failed = true
	}
	return calls[:remaining]
}

func (a *attachmentTool) stage(call llm.ToolCall, runID string, nativeCount int) model.ToolCall {
	row := model.ToolCall{
		RunID: runID, ToolCallID: strings.TrimSpace(call.ToolCallID), ToolName: attachmentToolName, ToolType: "function",
	}
	// Do not log the document body or duplicate it in the tool result.
	name, reason := a.render(call, nativeCount)
	if reason != "" {
		a.failed = true
		row.Status = "error"
		row.ErrorJSON = reason
		return row
	}
	meta, _ := json.Marshal(map[string]string{"file": name})
	row.InputJSON = string(meta)
	// Rendering is not a successful upload. Finalize only after the
	// message and its attachment rows have been committed.
	row.Status = "requested"
	return row
}

// Keep diagnostics bounded and independent of filenames, bodies and provider errors.
func (a *attachmentTool) render(call llm.ToolCall, nativeCount int) (name, reason string) {
	if len(call.ArgumentsJSON) > 2<<20 {
		return "", "attachment arguments too large"
	}
	if !a.handles(call) || !utf8.ValidString(call.ArgumentsJSON) || call.ErrorJSON != "" {
		return "", "invalid attachment call"
	}
	switch call.Status {
	case "", "requested", "completed", "success":
	default:
		return "", "incomplete attachment call"
	}
	args, err := decodeToolArgumentObject(call.ArgumentsJSON)
	if err != nil || len(args) != 3 {
		return "", "invalid attachment arguments"
	}
	format, _ := args["format"].(string)
	title, _ := args["title"].(string)
	content, _ := args["content"].(string)
	if !slices.Contains(a.formats, format) {
		return "", "attachment format not allowed"
	}
	name = strings.TrimSuffix(strings.TrimSpace(title), "."+format) + "." + format
	if !generatedfile.ValidName(name) || strings.Contains(name, "..") {
		return "", "invalid attachment filename"
	}
	if len(content) > generatedfile.MaxExportTextBytes {
		return "", "attachment content too large"
	}
	for _, prev := range a.files {
		if prev.name == name {
			if prev.text == content {
				return name, ""
			}
			return "", "conflicting attachment filename"
		}
	}
	if len(a.files)+nativeCount >= llm.MaxGeneratedFiles {
		return "", "attachment count exceeded"
	}
	data, err := generatedfile.Export(format, content)
	if err != nil {
		return "", "attachment export failed"
	}
	if generatedfile.MIME(name, data) == "" {
		return "", "attachment content does not match format"
	}
	a.files = append(a.files, localAttachment{name: name, data: data, text: content})
	return name, ""
}

// File-only calls already contain the final answer. Mixed batches still
// participate in the usual tool loop.
func (a *attachmentTool) terminal(output *llm.GenerateOutput, runID string, limit, nativeCount int) []model.ToolCall {
	if a == nil || limit <= 0 || len(output.ToolCalls) == 0 {
		return nil
	}
	for _, call := range output.ToolCalls {
		if !a.handles(call) {
			return nil
		}
	}
	rows := make([]model.ToolCall, 0, min(limit, len(output.ToolCalls)))
	for i, call := range output.ToolCalls {
		if i >= limit || i >= llm.MaxGeneratedFiles {
			a.failed = true
			break
		}
		row := a.stage(call, runID, nativeCount)
		if row.ToolCallID == "" {
			row.ToolCallID = fmt.Sprintf("file-%d", i+1)
		}
		rows = append(rows, row)
	}
	output.ToolCalls = nil
	return rows
}

func (a *attachmentTool) moderationText() string {
	if a == nil {
		return ""
	}
	var text strings.Builder
	for _, file := range a.files {
		text.WriteString(file.name + "\n")
		text.WriteString(file.text)
		text.WriteByte('\n')
	}
	return text.String()
}

func (a *attachmentTool) used() bool { return a != nil && (a.failed || len(a.files) > 0) }

// finalize updates only this turn's local calls, never an identically named MCP
// tool on a route where the local function was not offered.
func (a *attachmentTool) finalize(rows []model.ToolCall, committed bool) {
	if !a.used() || a.finalized {
		return
	}
	a.finalized = true
	saved := make(map[string]bool, len(a.files))
	for _, file := range a.files {
		if file.saved && committed {
			meta, _ := json.Marshal(map[string]string{"file": file.name})
			saved[string(meta)] = true
		}
	}
	var completed []model.ToolCall
	for i := range rows {
		row := &rows[i]
		if row.ToolName != attachmentToolName || row.MCPServerID != 0 {
			continue
		}
		if row.Status == "requested" {
			first, ok := saved[row.InputJSON]
			if !ok {
				row.Status = "error"
				row.ErrorJSON = generatedFileSaveFailed
			} else {
				row.OutputJSON = row.InputJSON
				row.Status = "reused"
				if first {
					row.Status = "success"
					saved[row.InputJSON] = false
				}
			}
		}
		completed = append(completed, *row)
	}
	appendUpstreamServerToolTrace(a.trace, completed)
}
