package conversation

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/channel"
	appupload "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/upload"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/config"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/objectstorage"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

func TestAttachmentOfferFollowsSelectedRoute(t *testing.T) {
	svc := &Service{}
	gen := testRouteGenerationContext(&model.Conversation{PublicID: "conv_1"})
	gen.filePreference = fileToolOn
	gen.cfg.FileAllowedMIMETypes = "text/csv, image/png"
	gen.tools = []llm.ToolDefinition{{Name: "calendar"}}
	for _, protocol := range []string{llm.AdapterOpenAIResponses, llm.AdapterOpenAIChatCompletions, llm.AdapterGoogleGenerateContent, llm.AdapterAnthropicMessages} {
		route := &channel.ResolvedRoute{Protocol: protocol, UpstreamModel: "independent-alias"}
		prep := routeGenerationPreparationInput{Generation: gen, Route: route, PromptPlan: testRoutePromptPlan(), Mode: routeGenerationFailover}
		plan := svc.prepareRouteGeneration(t.Context(), prep)
		in := plan.generateInput
		if len(in.Tools) != 2 || in.Tools[0].Name != "calendar" || in.Tools[1].Name != attachmentToolName || !json.Valid(in.Tools[1].InputSchema) || !slices.Equal(plan.attachmentTool.formats, []string{"csv"}) {
			t.Fatalf("wrong offer for %s: %v", protocol, in.Tools)
		}
		if _, forced := in.Options["tool_choice"]; forced || plan.attachmentTool.used() {
			t.Fatal("ordinary chat must not force a file")
		}
		route.ModelCapabilitiesJSON = `{"functionCalling":false}`
		fallback := svc.prepareRouteGeneration(t.Context(), prep)
		if fallback.attachmentTool != nil || len(fallback.generateInput.Tools) != 1 || len(gen.tools) != 1 {
			t.Fatal("leaked tool across routes")
		}
	}
}

func TestAttachmentOfferGates(t *testing.T) {
	repo := &mutableUserSettingsRepository{values: map[uint]map[string]string{
		2: {"chat.auto_create_files": "false"}, 3: {"chat.auto_create_files": "true"}, 4: {"chat.auto_create_files": "default"},
	}}
	svc := &Service{repo: repo, uploadSvc: &appupload.Service{}}
	for _, tc := range []struct {
		user uint
		caps string
		want bool
	}{
		{1, "", false}, {1, `{"autoCreateFiles":true}`, true}, {4, `{"autoCreateFiles":true}`, true},
		{4, "", false}, {1, `{"autoCreateFiles":false}`, false}, {2, "", false},
		{2, `{"autoCreateFiles":true}`, false}, {3, "", true}, {3, `{"autoCreateFiles":false}`, false},
		{3, `{"functionCalling":false,"autoCreateFiles":true}`, false}, {3, `{"autoCreateFiles":"false"}`, false},
	} {
		gen := testRouteGenerationContext(&model.Conversation{PublicID: "example"})
		gen.input.UserID = tc.user
		gen.input.Content = "What is the difference between Excel and PDF?"
		gen.filePreference = svc.fileToolPreference(t.Context(), gen.input, 1)
		prompt := testRoutePromptPlan()
		last := len(prompt.Messages) - 1
		prompt.Messages[last].Content = gen.input.Content
		prep := routeGenerationPreparationInput{Generation: gen, Route: &channel.ResolvedRoute{Protocol: llm.AdapterOpenAIChatCompletions, ModelCapabilitiesJSON: tc.caps}, PromptPlan: prompt}
		plan := svc.prepareRouteGeneration(t.Context(), prep)
		if (plan.attachmentTool != nil) != tc.want || len(plan.generateInput.Tools) > 1 || plan.generateInput.Messages[last].Content != gen.input.Content || plan.generateInput.Options["tools"] != nil {
			t.Fatalf("user %d model %s: wrong tool policy or prompt changed", tc.user, tc.caps)
		}
		prep.Generation.cfg.AutoCreateFilesDefault = true
		wantWithDefault := tc.want || ((tc.user == 1 || tc.user == 4) && tc.caps == "")
		if (svc.prepareRouteGeneration(t.Context(), prep).attachmentTool != nil) != wantWithDefault {
			t.Fatalf("user %d model %s: wrong policy with site default enabled", tc.user, tc.caps)
		}
		prep.Generation.cfg.ModelOptionPolicyMode = modelOptionPolicyDisabled
		if svc.prepareRouteGeneration(t.Context(), prep).attachmentTool != nil {
			t.Fatal("disabled policy")
		}
	}
	if svc.fileToolPreference(t.Context(), SendMessageInput{UserID: 3}, 1) != fileToolOff || svc.fileToolPreference(t.Context(), SendMessageInput{UserID: 3, ConversationID: 9}, 0) != fileToolOff {
		t.Fatal("missing conversation or exhausted budget")
	}
	route := &channel.ResolvedRoute{Protocol: llm.AdapterOpenAIResponses}
	for _, in := range []llm.GenerateInput{
		{DisableTools: true}, {Ephemeral: true}, {Options: map[string]any{"tool_choice": "none"}}, {Tools: []llm.ToolDefinition{{Name: attachmentToolName}}},
	} {
		if offerAttachmentTool(&in, route, "", fileToolOn) != nil {
			t.Fatal("unexpected file offer")
		}
	}
	if offerAttachmentTool(&llm.GenerateInput{}, route, "image/png", fileToolOn) != nil {
		t.Fatal("no eligible format")
	}
	route.ModelCapabilitiesJSON = `{"autoCreateFiles":false}`
	if offerAttachmentTool(&llm.GenerateInput{}, route, "", fileToolOn) != nil {
		t.Fatal("ignored model opt-out")
	}
	if offerAttachmentTool(&llm.GenerateInput{}, &channel.ResolvedRoute{Protocol: llm.AdapterOpenAIImageGenerations}, "", fileToolOn) != nil {
		t.Fatal("unsupported route")
	}
}

func TestTerminalAttachmentPersistsWithoutText(t *testing.T) {
	cfg := config.NewRuntime(config.Config{})
	upload := appupload.NewServiceWithRuntime(cfg, &wordUploadRepo{}, nil, appupload.Hooks{}, appupload.ErrorSet{}, "test")
	upload.SetObjectStoreProvider(&conversationTestStoreProvider{store: objectstorage.NewLocal(t.TempDir())})
	repo := &mediaImageResultRepository{}
	svc := &Service{uploadSvc: upload, repo: repo, cfg: cfg}
	a := &attachmentTool{formats: []string{"csv"}}
	call := llm.ToolCall{ToolName: attachmentToolName, ArgumentsJSON: `{"format":"csv","title":"结果.csv","content":"a,b\nprivate,=1+1"}`}
	output := &llm.GenerateOutput{ToolCalls: []llm.ToolCall{call, call}}
	rows := a.terminal(output, "run", 2, 0)
	if len(rows) != 2 || rows[0].Status != "requested" || rows[1].Status != "requested" || len(output.ToolCalls) != 0 || len(a.files) != 1 || a.failed {
		t.Fatal("file-only turn must terminate without another completion")
	}
	if strings.Contains(rows[0].InputJSON+rows[0].OutputJSON, "private") || !strings.Contains(a.moderationText(), "private") {
		t.Fatal("trace or moderation boundary")
	}
	msg := &model.Message{ID: 3}
	arg := persistMessageGenerationInput{SendInput: SendMessageInput{UserID: 1, ConversationID: 11}, AssistantMessage: msg, UserMessage: &model.Message{ID: 2}, AttachmentTool: a, ToolCallRows: rows}
	ok, err := svc.persistAssistantArtifactsIfPresent(t.Context(), arg)
	if !ok || err != nil || len(repo.attachments) != 1 || repo.attachments[0].FileName != "结果.csv" || msg.Content != "" || msg.ErrorCode != "" || rows[0].Status != "success" || rows[1].Status != "reused" {
		t.Fatalf("save failed: %v %s", err, msg.Content)
	}
	file, err := upload.OpenFileContent(t.Context(), 1, repo.attachments[0].FileID)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Reader.Close()
	if b, err := io.ReadAll(file.Reader); err != nil || string(b) != "a,b\nprivate,'=1+1" {
		t.Fatal("download or spreadsheet safety")
	}
}

func TestSourceAttachmentRoundTrip(t *testing.T) {
	for format, content := range map[string]string{
		"txt": "<!doctype html>\n<html><body>sample</body></html>\n",
		"svg": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 30"><text x="10" y="20">图表</text></svg>`,
	} {
		t.Run(format, func(t *testing.T) {
			cfg := config.NewRuntime(config.Config{FileAllowedMIMETypes: "text/plain"})
			upload := appupload.NewServiceWithRuntime(cfg, &wordUploadRepo{}, nil, appupload.Hooks{}, appupload.ErrorSet{}, "test")
			upload.SetObjectStoreProvider(&conversationTestStoreProvider{store: objectstorage.NewLocal(t.TempDir())})
			repo := &mediaImageResultRepository{}
			svc := &Service{uploadSvc: upload, repo: repo, cfg: cfg}
			var in llm.GenerateInput
			route := &channel.ResolvedRoute{Protocol: llm.AdapterOpenAIResponses}
			tool := offerAttachmentTool(&in, route, "text/plain", fileToolOn)
			if tool == nil || !slices.Contains(tool.formats, format) {
				t.Fatalf("%s not offered", format)
			}
			args, err := json.Marshal(map[string]string{"format": format, "title": "diagram." + format, "content": content})
			if err != nil {
				t.Fatal(err)
			}
			output := &llm.GenerateOutput{ToolCalls: []llm.ToolCall{{ToolName: attachmentToolName, ArgumentsJSON: string(args)}}}
			rows := tool.terminal(output, "run", 1, 0)
			if len(rows) != 1 || rows[0].Status != "requested" {
				t.Fatalf("stage: %+v", rows)
			}
			msg := &model.Message{ID: 3}
			ok, err := svc.persistAssistantArtifactsIfPresent(t.Context(), persistMessageGenerationInput{
				SendInput: SendMessageInput{UserID: 1, ConversationID: 11}, AssistantMessage: msg, UserMessage: &model.Message{ID: 2},
				AttachmentTool: tool, ToolCallRows: rows,
			})
			if !ok || err != nil || len(repo.attachments) != 1 || msg.ErrorCode != "" || rows[0].Status != "success" {
				t.Fatalf("persist: %v %s %+v", err, msg.ErrorCode, rows)
			}
			a := repo.attachments[0]
			if a.Kind != "file" || a.MimeType != "text/plain" || a.FileName != "diagram."+format {
				t.Fatal("source was not stored as a text attachment")
			}
			file, err := upload.OpenFileContent(t.Context(), 1, a.FileID)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Reader.Close()
			if data, err := io.ReadAll(file.Reader); err != nil || string(data) != content || file.ContentType != "text/plain" {
				t.Fatal("download changed source or type")
			}
			if _, err := upload.OpenFileContent(t.Context(), 2, a.FileID); err == nil {
				t.Fatal("cross-user read")
			}
		})
	}
}

func TestAttachmentRejectionDoesNotEchoSource(t *testing.T) {
	for _, tc := range []struct{ format, content, reason string }{
		{"html", "private", "attachment format not allowed"},
		{"svg", `<svg xmlns="http://www.w3.org/2000/svg"><script>private</script></svg>`, "attachment content does not match format"},
		{"txt", strings.Repeat("x", 1<<20+1), "attachment content too large"},
	} {
		a := &attachmentTool{formats: []string{"txt", "svg"}}
		args, err := json.Marshal(map[string]string{"format": tc.format, "title": "private", "content": tc.content})
		if err != nil {
			t.Fatal(err)
		}
		row := a.stage(llm.ToolCall{ToolName: attachmentToolName, ArgumentsJSON: string(args)}, "run", 0)
		if !a.failed || len(a.files) != 0 || row.Status != "error" || row.ErrorJSON != tc.reason || row.InputJSON != "" || row.OutputJSON != "" {
			t.Fatalf("unexpected rejection for %s", tc.format)
		}
	}
}

func TestAttachmentValidationAndBudget(t *testing.T) {
	good := llm.ToolCall{ToolName: attachmentToolName, ArgumentsJSON: `{"format":"txt","title":"test","content":"ok"}`}
	for _, raw := range []string{
		`{"format":"txt","title":"../test","content":"ok"}`, `{"format":"txt","title":"test","content":""}`,
		`{"format":"txt","title":"test","content":"ok","url":"https://invalid"}`, `{"format":"json","title":"test","content":"xyz"}`,
		`{"format":"pdf","title":"test","content":"ok"}`, `{}`, good.ArgumentsJSON + "{}", strings.Repeat("a", 2<<20+1),
	} {
		a := &attachmentTool{formats: []string{"txt", "json"}}
		call := good
		call.ArgumentsJSON = raw
		if a.stage(call, "run", 0).Status != "error" || len(a.files) != 0 || !a.failed {
			t.Fatal("invalid input accepted")
		}
	}
	a := &attachmentTool{formats: []string{"txt"}}
	out := &llm.GenerateOutput{ToolCalls: []llm.ToolCall{good, {ToolName: "calendar"}}}
	if a.terminal(out, "run", 2, 0) != nil || a.used() {
		t.Fatal("mixed calls must preserve the tool loop")
	}
	result := (&Service{}).executeAssistantToolCalls(t.Context(), executeAssistantToolCallsInput{AttachmentTool: a, ToolCalls: out.ToolCalls, RunID: "run"})
	if len(result.Rows) != 2 || result.Rows[0].Status != "requested" || result.Rows[1].Status != "error" || result.FatalErr == nil || len(result.MCPToolUsage) != 0 {
		t.Fatal("wrong mixed batch routing or billing")
	}
	b := &attachmentTool{formats: []string{"txt"}}
	if b.stage(good, "run", llm.MaxGeneratedFiles).Status != "error" || len(b.files) != 0 {
		t.Fatal("shared file limit bypassed")
	}
}

func TestMixedAttachmentBudget(t *testing.T) {
	file := llm.ToolCall{ToolName: attachmentToolName, ToolType: "function"}
	lookup := llm.ToolCall{ToolName: "lookup", ToolType: "function"}
	for _, tc := range []struct {
		name  string
		calls []llm.ToolCall
		limit int
		warn  bool
	}{
		{"file skipped", []llm.ToolCall{lookup, file}, 1, true},
		{"file retained", []llm.ToolCall{file, lookup}, 1, false},
		{"fits", []llm.ToolCall{lookup, file}, 2, false},
		{"only remote tools", []llm.ToolCall{lookup, lookup}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := &attachmentTool{}
			got := tool.limitCalls(tc.calls, tc.limit)
			if len(got) != tc.limit || got[0].ToolName != tc.calls[0].ToolName || tool.failed != tc.warn {
				t.Fatalf("calls=%v warning=%v", got, tool.failed)
			}
		})
	}
	var disabled *attachmentTool
	if len(disabled.limitCalls([]llm.ToolCall{lookup, file}, 1)) != 1 {
		t.Fatal("disabled attachment tool changed the MCP limit")
	}
}

func TestAttachmentStorageFailureIsNotSuccess(t *testing.T) {
	cfg := config.NewRuntime(config.Config{MaxUploadFileBytes: 3})
	upload := appupload.NewServiceWithRuntime(cfg, &wordUploadRepo{}, nil, appupload.Hooks{}, appupload.ErrorSet{}, "test")
	upload.SetObjectStoreProvider(&conversationTestStoreProvider{store: objectstorage.NewLocal(t.TempDir())})
	repo := &mediaImageResultRepository{}
	svc := &Service{uploadSvc: upload, repo: repo, cfg: cfg}
	a := &attachmentTool{formats: []string{"txt"}}
	out := &llm.GenerateOutput{ToolCalls: []llm.ToolCall{
		{ToolName: attachmentToolName, ArgumentsJSON: `{"format":"txt","title":"short","content":"ok"}`},
		{ToolName: attachmentToolName, ArgumentsJSON: `{"format":"txt","title":"long","content":"not saved"}`},
	}}
	rows := a.terminal(out, "run", 4, 0)
	msg := &model.Message{ID: 3}
	arg := persistMessageGenerationInput{SendInput: SendMessageInput{UserID: 1, ConversationID: 11}, AssistantMessage: msg, UserMessage: &model.Message{ID: 2}, AttachmentTool: a, ToolCallRows: rows, AssistantText: "summary"}
	ok, err := svc.persistAssistantArtifactsIfPresent(t.Context(), arg)
	if !ok || err != nil || len(repo.attachments) != 1 || msg.Content != "summary" || msg.ErrorCode != generatedFileSaveFailed || msg.Status != "success" {
		t.Fatalf("unexpected message after partial save: %v %s %s", err, msg.Status, msg.ErrorCode)
	}
	if rows[0].Status != "success" || rows[1].Status != "error" || rows[1].OutputJSON != "" || rows[1].ErrorJSON != generatedFileSaveFailed {
		t.Fatalf("incorrect tool status: %+v", rows)
	}
}
