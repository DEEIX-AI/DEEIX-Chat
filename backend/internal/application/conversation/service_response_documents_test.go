package conversation

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/channel"
	appupload "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/upload"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/config"
	infrallm "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/llm"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/mediaartifact"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/objectstorage"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/generatedfile"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/shared/security"
)

type wordUploadRepo struct {
	mediaImageResultUploadRepository
}

func (r *wordUploadRepo) CreateFileObjectAndConsumeQuota(ctx context.Context, f *model.FileObject, limit int64) (*model.StorageQuota, error) {
	r.source = *f
	return r.generatedImageUploadRepository.CreateFileObjectAndConsumeQuota(ctx, f, limit)
}
func (r *wordUploadRepo) GetActiveFileObjectByID(_ context.Context, uid uint, id string) (*model.FileObject, error) {
	if r.source.UserID != uid || r.source.FileID != id {
		return nil, errors.New("not found")
	}
	return &r.source, nil
}

func sampleWord(t *testing.T, extra string) []byte {
	t.Helper()
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	files := map[string]string{
		"[Content_Types].xml": "<Types><Override PartName=\"/word/document.xml\" ContentType=\"application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml\"/></Types>",
		"_rels/.rels":         "<Relationships/>",
		"word/document.xml":   "<document><body>demo</body></document>",
	}
	if extra != "" {
		files[extra] = "extra"
	}
	for k, v := range files {
		f, err := z.Create(k)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(f, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestResponseWord(t *testing.T) {
	ref := map[string]any{"type": "container_file_citation", "container_id": "cntr_demo", "file_id": "cfile_test", "filename": "check.docx"}
	block := map[string]any{"type": "output_text", "text": "[Download](sandbox:/mnt/data/check.docx)", "annotations": []any{ref, ref}}
	msg := map[string]any{"type": "message", "role": "assistant", "status": "completed", "content": []any{block}}
	call := map[string]any{"type": "code_interpreter_call", "status": "completed", "container_id": "cntr_demo", "id": "ci_test"}
	response := map[string]any{"id": "resp_demo", "object": "response", "status": "completed", "output": []any{call, msg}}
	data, err := json.Marshal(map[string]any{"type": "response.completed", "response": response})
	if err != nil {
		t.Fatal(err)
	}
	checkResponseWord(t, []byte("event: response.completed\ndata: "+string(data)+"\n\ndata: [DONE]\n\n"), sampleWord(t, ""))
}

func checkResponseWord(t *testing.T, events, word []byte) {
	t.Helper()
	var completed json.RawMessage
	for _, line := range bytes.Split(events, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		var e struct {
			Type     string
			Response json.RawMessage
		}
		if json.Unmarshal(line[5:], &e) == nil && e.Type == "response.completed" {
			completed = e.Response
		}
	}
	if len(completed) == 0 {
		t.Fatal("no completed response")
	}
	for _, mode := range []string{"stream", "json"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer test-only" {
					http.Error(w, "auth", http.StatusUnauthorized)
					return
				}
				if r.Method == "POST" && r.URL.Path == "/v1/responses" {
					var req struct {
						Tools []struct {
							Type      string
							Container struct{ Type string }
						}
					}
					if json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Tools) != 1 || req.Tools[0].Type != "code_interpreter" || req.Tools[0].Container.Type != "auto" {
						t.Error("tool missing from request")
					}
					if mode == "stream" {
						w.Header().Set("Content-Type", "text/event-stream")
						w.Write(events)
					} else {
						w.Header().Set("Content-Type", "application/json")
						w.Write(completed)
					}
					return
				}
				if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/v1/containers/cntr_") && strings.Contains(r.URL.Path, "/files/cfile_") && strings.HasSuffix(r.URL.Path, "/content") {
					w.Header().Set("Content-Type", "application/octet-stream")
					w.Write(word)
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()
			policy := security.NewStrictOutboundPolicy(true)
			client := infrallm.NewClient(policy)
			cfg := llm.RouteConfig{Protocol: llm.AdapterOpenAIResponses, BaseURL: server.URL + "/v1", Endpoint: llm.EndpointResponses, UpstreamModel: "gpt-test", APIKey: "test-only"}
			input := llm.GenerateInput{Options: map[string]any{"tools": []map[string]any{{"type": "code_interpreter", "container": map[string]any{"type": "auto"}}}}, Messages: []llm.Message{{Role: "user", Content: "demo"}}}
			policyCfg := modelOptionPolicyConfig{ModelCapabilitiesJSON: `{"nativeTools":[{"key":"openai.code_interpreter","protocols":["openai_responses"],"label":"Code Interpreter","enabled":true,"defaultEnabled":false,"payload":{"type":"code_interpreter","container":{"type":"auto"}},"provider":"openai","type":"code_interpreter","description":"OpenAI hosted code interpreter with an automatic container.","riskLevel":"high"}]}`}
			if defaults, _ := resolveChatModelOptions(nil, cfg.Protocol, policyCfg); defaults["tools"] != nil {
				t.Fatal("tool was enabled by default")
			}
			if denied, _ := resolveChatModelOptions(input.Options, cfg.Protocol, modelOptionPolicyConfig{}); denied["tools"] != nil {
				t.Fatal("missing model capability")
			}
			input.Options, _ = resolveChatModelOptions(input.Options, cfg.Protocol, policyCfg)
			var out *llm.GenerateOutput
			var err error
			if mode == "stream" {
				out, err = client.GenerateStream(ctx, cfg, input, func(llm.GenerateStreamEvent) error { return nil })
			} else {
				out, err = client.Generate(ctx, cfg, input)
			}
			if err != nil {
				t.Fatal(err)
			}
			route := &channel.ResolvedRoute{BaseURL: cfg.BaseURL, Protocol: cfg.Protocol, APIKey: cfg.APIKey}
			var docs generatedFileBatch
			docs.collect(route, input, out)
			if len(docs.files) != 1 || docs.files[0].Filename != "check.docx" {
				t.Fatalf("unexpected documents: %d", len(docs.files))
			}
			input.Ephemeral = true
			if acceptsGeneratedFiles(route, input, out) || acceptsGeneratedFiles(route, llm.GenerateInput{}, out) {
				t.Fatal("saved without opt-in")
			}
			runtimeCfg := config.NewRuntime(config.Config{})
			files := &wordUploadRepo{}
			upload := appupload.NewServiceWithRuntime(runtimeCfg, files, nil, appupload.Hooks{}, appupload.ErrorSet{}, "test")
			upload.SetObjectStoreProvider(&conversationTestStoreProvider{store: objectstorage.NewLocal(t.TempDir())})
			repo := &mediaImageResultRepository{}
			svc := &Service{uploadSvc: upload, repo: repo, mediaDownloader: mediaartifact.New(policy), cfg: runtimeCfg}
			msg := &model.Message{ID: 3}
			ok, err := svc.persistAssistantArtifactsIfPresent(ctx, persistMessageGenerationInput{SendInput: SendMessageInput{UserID: 1, ConversationID: 11}, AssistantMessage: msg, UserMessage: &model.Message{ID: 2}, AssistantText: out.Text, Route: route, GeneratedFiles: docs})
			if !ok || err != nil || len(repo.attachments) != 1 {
				t.Fatalf("persist=%v err=%v attachments=%d", ok, err, len(repo.attachments))
			}
			a := repo.attachments[0]
			if !strings.Contains(msg.Attachments, a.FileID) || a.MimeType != generatedfile.WordMIME || msg.ContentType != "mixed" {
				t.Fatal("message snapshot or MIME missing")
			}
			if a.UserID != 1 || a.Kind != "file" || a.MessageID != 3 || a.ConversationID != 11 || a.FileName != "check.docx" || strings.Contains(msg.Content, "sandbox:") {
				t.Fatal("wrong attachment or message")
			}
			server.Close()
			f, err := upload.OpenFileContent(ctx, 1, a.FileID)
			if err != nil {
				t.Fatal(err)
			}
			defer f.Reader.Close()
			actual, err := io.ReadAll(f.Reader)
			if err != nil || !bytes.Equal(actual, word) {
				t.Fatal("stored file mismatch")
			}
			if _, err := upload.OpenFileContent(ctx, 2, a.FileID); err == nil {
				t.Fatal("read across users")
			}
		})
	}
}

func TestResponseWordGuardrails(t *testing.T) {
	if generatedfile.MIME("a.docx", []byte("not a zip")) != "" || generatedfile.MIME("a.docx", sampleWord(t, "word/vbaProject.bin")) != "" || generatedfile.MIME("a.docx", sampleWord(t, "../outside")) != "" {
		t.Fatal("bad ZIP")
	}
	for _, name := range []string{"../foo.docx", "a\\foo.docx", "a.docm", "a.exe\u202e.docx", "a\n.docx"} {
		if generatedfile.ValidName(name) {
			t.Fatal("bad name accepted")
		}
	}
	if documentReplyText("正文 [下载](sandbox:/mnt/data/demo.docx)") != "正文" {
		t.Fatal("bad reply")
	}
}
