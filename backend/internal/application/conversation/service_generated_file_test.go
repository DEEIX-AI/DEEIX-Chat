package conversation

import (
	"context"
	"encoding/base64"
	"io"
	"testing"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/channel"
	appupload "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/upload"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/config"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/objectstorage"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
)

type testClaudeFiles struct{ generatedMediaDownloaderStub }

func (testClaudeFiles) DownloadAnthropicFile(_ context.Context, _, _, _, _ string, _ int64) (string, []byte, error) {
	return "data.csv", []byte("a,b"), nil
}

func TestGeneratedFilePersistence(t *testing.T) {
	const svg = `<svg xmlns="http://www.w3.org/2000/svg"><text>Sample</text></svg>`
	for _, tc := range []struct {
		protocol string
		tool     map[string]any
		file     llm.GeneratedFile
	}{
		{llm.AdapterAnthropicMessages, map[string]any{"type": "code_execution_20250825", "name": "code_execution"}, llm.GeneratedFile{FileID: "file_test"}},
		{llm.AdapterGoogleGenerateContent, map[string]any{"code_execution": map[string]any{}}, llm.GeneratedFile{MIMEType: "text/csv", InlineBase64: base64.StdEncoding.EncodeToString([]byte("a,b"))}},
		{llm.AdapterGeminiInteractions, map[string]any{"type": "code_execution"}, llm.GeneratedFile{MIMEType: "text/csv", InlineBase64: "YSxi"}},
		{llm.AdapterGoogleGenerateContent, map[string]any{"code_execution": map[string]any{}}, llm.GeneratedFile{MIMEType: "image/svg+xml", InlineBase64: base64.StdEncoding.EncodeToString([]byte(svg))}},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			route := &channel.ResolvedRoute{Protocol: tc.protocol}
			in := llm.GenerateInput{Options: map[string]any{"tools": []any{tc.tool}}}
			out := &llm.GenerateOutput{GeneratedFiles: []llm.GeneratedFile{tc.file}, ServerToolCalls: []llm.ToolCall{{ToolName: "code_execution", Status: "completed", OutputJSON: "ok"}}}
			var files generatedFileBatch
			files.collect(route, in, out)
			if len(files.files) != 1 {
				t.Fatal("missing tool output")
			}
			in.DisableTools = true
			if acceptsGeneratedFiles(route, in, out) {
				t.Fatal("accepted disabled tools")
			}
			cfg := config.NewRuntime(config.Config{})
			upload := appupload.NewServiceWithRuntime(cfg, &wordUploadRepo{}, nil, appupload.Hooks{}, appupload.ErrorSet{}, "test")
			upload.SetObjectStoreProvider(&conversationTestStoreProvider{store: objectstorage.NewLocal(t.TempDir())})
			repo := &mediaImageResultRepository{}
			svc := &Service{uploadSvc: upload, repo: repo, mediaDownloader: testClaudeFiles{}, cfg: cfg}
			msg := &model.Message{ID: 3}
			arg := persistMessageGenerationInput{SendInput: SendMessageInput{UserID: 1, ConversationID: 11}, AssistantMessage: msg, UserMessage: &model.Message{ID: 2}, AssistantText: "a,b", Route: route, GeneratedFiles: files}
			ok, err := svc.persistAssistantArtifactsIfPresent(t.Context(), arg)
			if !ok || err != nil || len(repo.attachments) != 1 || msg.Content != "a,b" {
				t.Fatalf("persistence: %v %s", err, msg.Content)
			}
			f, err := upload.OpenFileContent(t.Context(), 1, repo.attachments[0].FileID)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Reader.Close()
			want := "a,b"
			if tc.file.MIMEType == "image/svg+xml" {
				want = svg
				a := repo.attachments[0]
				if a.Kind != "file" || a.FileName != "result-1.svg" || a.MimeType != "text/plain" || f.ContentType != "text/plain" {
					t.Fatal("expected downloadable SVG source, not an inline image")
				}
			}
			if b, err := io.ReadAll(f.Reader); err != nil || string(b) != want {
				t.Fatal("file content mismatch")
			}
			arg.Route = nil
			arg.GeneratedFiles = generatedFileBatch{files: []llm.GeneratedFile{{FileID: "invalid"}}}
			if ok, err := svc.persistAssistantArtifactsIfPresent(t.Context(), arg); !ok || err != nil || len(repo.attachments) != 0 || msg.Content != "a,b" || msg.ErrorCode != generatedFileSaveFailed || msg.Status != "success" {
				t.Fatal("lost answer on download failure")
			}
		})
	}
}

func TestGeneratedFileLimit(t *testing.T) {
	route := &channel.ResolvedRoute{Protocol: llm.AdapterAnthropicMessages}
	in := llm.GenerateInput{Options: map[string]any{"tools": []any{map[string]any{"type": "code_execution_20250825"}}}}
	var batch generatedFileBatch
	batch.collect(route, in, &llm.GenerateOutput{GeneratedFiles: []llm.GeneratedFile{{FileID: "a"}, {FileID: "b"}}})
	batch.collect(route, in, &llm.GenerateOutput{GeneratedFiles: []llm.GeneratedFile{{FileID: "b"}, {FileID: "c"}, {FileID: "d"}}})
	if len(batch.files) != 4 || batch.truncated {
		t.Fatal("duplicate counted against the file limit")
	}
	batch.collect(route, in, &llm.GenerateOutput{GeneratedFiles: []llm.GeneratedFile{{FileID: "e"}}})
	if len(batch.files) != 4 || !batch.truncated {
		t.Fatal("missing warning on overflow")
	}
	var oversized generatedFileBatch
	oversized.collect(route, in, &llm.GenerateOutput{GeneratedFilesTruncated: true})
	if !oversized.present() {
		t.Fatal("lost truncation with no retained files")
	}
	msg := &model.Message{ID: 3}
	svc := &Service{repo: &mediaImageResultRepository{}}
	ok, err := svc.persistAssistantArtifactsIfPresent(t.Context(), persistMessageGenerationInput{UserMessage: &model.Message{ID: 1}, AssistantMessage: msg, GeneratedFiles: oversized})
	if err != nil || !ok || msg.Content != "" || msg.ErrorCode != generatedFileSaveFailed {
		t.Fatalf("missing file warning: %v", err)
	}
}

type reusedDocumentRepo struct{ wordUploadRepo }

func (r *reusedDocumentRepo) GetLatestActiveFileObjectBySHA(_ context.Context, uid uint, sha string, size int64) (*model.FileObject, error) {
	if r.source.UserID == uid && r.source.SHA256 == sha && r.source.SizeBytes == size {
		return &r.source, nil
	}
	return nil, nil
}

func TestGeneratedFilePreservesSnapshotNames(t *testing.T) {
	cfg := config.NewRuntime(config.Config{})
	files := &reusedDocumentRepo{}
	upload := appupload.NewServiceWithRuntime(cfg, files, nil, appupload.Hooks{}, appupload.ErrorSet{}, "test")
	upload.SetObjectStoreProvider(&conversationTestStoreProvider{store: objectstorage.NewLocal(t.TempDir())})
	svc := &Service{uploadSvc: upload, cfg: cfg}
	arg := persistMessageGenerationInput{SendInput: SendMessageInput{UserID: 1, ConversationID: 1}, AssistantMessage: &model.Message{ID: 1}}
	var first, second assistantImageContentNormalization
	if !svc.saveGeneratedFile(t.Context(), arg, &first, "first.md", []byte("a,b")) {
		t.Fatal("first export")
	}
	if !svc.saveGeneratedFile(t.Context(), arg, &first, "same-turn.csv", []byte("a,b")) || len(first.AttachmentRows) != 2 || first.AttachmentRows[1].FileName != "same-turn.csv" || len(first.AttachmentSnapshots) != 2 {
		t.Fatal("lost same-turn alias")
	}
	if !svc.saveGeneratedFile(t.Context(), arg, &first, "same-turn.csv", []byte("a,b")) || len(first.AttachmentRows) != 2 {
		t.Fatal("duplicated identical attachment")
	}
	arg.AssistantMessage = &model.Message{ID: 2}
	if !svc.saveGeneratedFile(t.Context(), arg, &second, "second.csv", []byte("a,b")) {
		t.Fatal("second export")
	}
	a, b := first.AttachmentRows[0], second.AttachmentRows[0]
	if a.FileID != b.FileID || a.FileName != "first.md" || files.source.FileName != "first.md" || b.FileName != "second.csv" || b.MimeType != "text/csv" || second.AttachmentSnapshots[0].FileName != b.FileName {
		t.Fatal("reused file leaked its original name or MIME")
	}
}
