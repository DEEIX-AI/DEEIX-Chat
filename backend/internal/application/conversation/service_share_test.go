package conversation

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	appupload "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/upload"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/config"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/infra/objectstorage"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/repository"
)

func TestSharedMessagesIncludeFileUsesSnapshotAttachments(t *testing.T) {
	messages := []model.Message{
		{ID: 1, PublicID: "u1", Role: "user", Attachments: `[{"file_id":"file_a"}]`},
		{ID: 2, PublicID: "a1", ParentPublicID: "u1", Role: "assistant", Attachments: `[{"file_id":"file_b"}]`},
	}

	ids, names := sharedAttachmentFiles(messages)
	if !reflect.DeepEqual(ids, []string{"file_a", "file_b"}) ||
		!reflect.DeepEqual(names, map[string]string{"file_a": "attachment", "file_b": "attachment"}) {
		t.Fatalf("unexpected legacy attachment scope: %v %v", ids, names)
	}
}

func TestResolvePublicDefaultMessageIDsUsesStoredPath(t *testing.T) {
	messages := []model.Message{
		{ID: 1, PublicID: "u1", Role: "user"},
		{ID: 2, PublicID: "a1", ParentPublicID: "u1", Role: "assistant"},
		{ID: 3, PublicID: "u2-old", ParentPublicID: "a1", Role: "user"},
		{ID: 4, PublicID: "a2-old", ParentPublicID: "u2-old", Role: "assistant"},
		{ID: 5, PublicID: "u2-new", ParentPublicID: "a1", Role: "user"},
		{ID: 6, PublicID: "a2-new", ParentPublicID: "u2-new", Role: "assistant"},
	}

	got := resolvePublicDefaultMessageIDs(`["u1","a1","u2-old","a2-old"]`, messages)
	want := []string{"u1", "a1", "u2-old", "a2-old"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("default branch mismatch: got %v, want %v", got, want)
	}
}

func TestResolvePublicDefaultMessageIDsFallsBackToLatestBranch(t *testing.T) {
	messages := []model.Message{
		{ID: 1, PublicID: "u1", Role: "user"},
		{ID: 2, PublicID: "a1", ParentPublicID: "u1", Role: "assistant"},
		{ID: 3, PublicID: "u2-old", ParentPublicID: "a1", Role: "user"},
		{ID: 4, PublicID: "a2-old", ParentPublicID: "u2-old", Role: "assistant"},
		{ID: 5, PublicID: "u2-new", ParentPublicID: "a1", Role: "user"},
		{ID: 6, PublicID: "a2-new", ParentPublicID: "u2-new", Role: "assistant"},
	}

	got := resolvePublicDefaultMessageIDs("", messages)
	want := []string{"u1", "a1", "u2-new", "a2-new"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("fallback branch mismatch: got %v, want %v", got, want)
	}
}

func TestOrderSharedMessagesForCloneMakesDefaultBranchLatest(t *testing.T) {
	messages := []model.Message{
		{ID: 1, PublicID: "u1", Role: "user"},
		{ID: 2, PublicID: "a1", ParentPublicID: "u1", Role: "assistant"},
		{ID: 3, PublicID: "u2-old", ParentPublicID: "a1", Role: "user"},
		{ID: 4, PublicID: "a2-old", ParentPublicID: "u2-old", Role: "assistant"},
		{ID: 5, PublicID: "u2-new", ParentPublicID: "a1", Role: "user"},
		{ID: 6, PublicID: "a2-new", ParentPublicID: "u2-new", Role: "assistant"},
	}

	ordered := orderSharedMessagesForClone(messages, []string{"u1", "a1", "u2-old", "a2-old"})
	got := make([]string, 0, len(ordered))
	for _, message := range ordered {
		got = append(got, message.PublicID)
	}
	want := []string{"u1", "a1", "u2-new", "a2-new", "u2-old", "a2-old"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("clone order mismatch: got %v, want %v", got, want)
	}
}

func TestSanitizeSharedTracePayloadJSONRemovesInternalFields(t *testing.T) {
	got := sanitizeSharedTracePayloadJSON(`{
		"tool_calls": [{"tool_call_id":"call_1","call_id":"provider_call_1","detail_run_id":"run_1","output":"ok"}],
		"toolCalls": [{"toolCallID":"call_2","detailRunID":"run_2","output":"also ok"}],
		"upstream_debug": {"authorization":"Bearer token"},
		"upstream": {"name":"hidden","model":"visible"},
		"api_key": "secret"
	}`)
	want := `{"toolCalls":[{"output":"also ok"}],"tool_calls":[{"output":"ok"}],"upstream":{"model":"visible"}}`
	if got != want {
		t.Fatalf("sanitized payload mismatch: got %s, want %s", got, want)
	}
}

func TestNormalizeMessagePublicIDsDeduplicatesAndKeepsOrder(t *testing.T) {
	got := normalizeMessagePublicIDs([]string{"", " msg_a ", "msg_b", "msg_a", "\n"})
	want := []string{"msg_a", "msg_b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("normalized ids mismatch: got %v, want %v", got, want)
	}
}

type conversationShareSchemaRepositoryStub struct {
	repository.ConversationRepository
}

func (s *conversationShareSchemaRepositoryStub) GetConversationByPublicID(_ context.Context, _ string, _ uint) (*model.Conversation, error) {
	return &model.Conversation{ID: 1, Title: "shared", Model: "model"}, nil
}

func (s *conversationShareSchemaRepositoryStub) ListMessagesForShare(_ context.Context, _ uint, _ []string) ([]model.Message, error) {
	return []model.Message{{PublicID: "message_1"}}, nil
}

func (s *conversationShareSchemaRepositoryStub) ReplaceActiveConversationShare(_ context.Context, _ *model.ConversationShare) error {
	return repository.ErrConversationShareSchemaOutdated
}

func TestCreateConversationShareMapsRepositorySchemaError(t *testing.T) {
	service := &Service{repo: &conversationShareSchemaRepositoryStub{}}

	_, err := service.CreateConversationShare(context.Background(), 1, "conversation_1", nil)
	if !errors.Is(err, ErrConversationShareSchemaOutdated) {
		t.Fatalf("CreateConversationShare() error = %v, want ErrConversationShareSchemaOutdated", err)
	}
}

// 克隆共享会话时逐字段手写赋值，漏字段的后果与祖先链 CTE 漏列相同：
// 克隆出的会话可继续对话，历史 assistant 消息却没有推理内容，回传形同虚设。
type cloneSharedMessageRepositoryStub struct {
	repository.ConversationRepository
	created []model.Message
}

func (s *cloneSharedMessageRepositoryStub) CreateMessage(_ context.Context, message *model.Message) error {
	message.ID = uint(len(s.created) + 1)
	s.created = append(s.created, *message)
	return nil
}

func TestCloneSharedMessagePreservesReasoningContent(t *testing.T) {
	repo := &cloneSharedMessageRepositoryStub{}
	service := &Service{repo: repo}

	source := model.Message{
		PublicID:         "a1",
		Role:             "assistant",
		ContentType:      "text",
		Content:          "答复",
		ReasoningContent: "历史推理内容",
		ReasoningTokens:  125,
		Status:           "success",
	}

	cloned, err := service.cloneSharedMessage(context.Background(), 1, 2, source, "run_clone", map[string]uint{})
	if err != nil {
		t.Fatalf("cloneSharedMessage() error = %v", err)
	}
	if cloned.ReasoningContent != "历史推理内容" {
		t.Fatalf("cloned reasoning content = %q, want preserved", cloned.ReasoningContent)
	}
	// reasoning_tokens 一直被复制，若 reasoning_content 丢失会造成行内自相矛盾。
	if cloned.ReasoningTokens != 125 {
		t.Fatalf("cloned reasoning tokens = %d, want 125", cloned.ReasoningTokens)
	}
	if len(repo.created) != 1 || repo.created[0].ReasoningContent != "历史推理内容" {
		t.Fatalf("persisted row lost reasoning content: %#v", repo.created)
	}
}

type sharedFileSnapshotRepo struct {
	repository.ConversationRepository
	messages []model.Message
	source   model.FileObject
	cloned   model.FileObject
}

func (r *sharedFileSnapshotRepo) GetActiveConversationShareByShareID(context.Context, string) (*model.ConversationShare, *model.Conversation, error) {
	return &model.ConversationShare{UserID: r.source.UserID, MessageIDsJSON: `["m"]`}, &model.Conversation{ID: 1}, nil
}

func (r *sharedFileSnapshotRepo) ListMessagesForShare(context.Context, uint, []string) ([]model.Message, error) {
	return r.messages, nil
}

func (r *sharedFileSnapshotRepo) GetActiveFileObjectByID(_ context.Context, uid uint, id string) (*model.FileObject, error) {
	if uid != r.source.UserID || id != r.source.FileID {
		return nil, repository.ErrFileNotFound
	}
	return &r.source, nil
}

func (r *sharedFileSnapshotRepo) CreateFileObjectAndConsumeQuota(_ context.Context, file *model.FileObject, _ int64) (*model.StorageQuota, error) {
	r.cloned = *file
	return &model.StorageQuota{}, nil
}

func (*sharedFileSnapshotRepo) CloneFileObjectProcessingState(context.Context, uint, uint, uint) error {
	return nil
}

func TestSharedDownloadAndCloneUseSnapshotName(t *testing.T) {
	ctx := t.Context()
	store := objectstorage.NewLocal(t.TempDir())
	if _, err := store.Put(ctx, "example.txt", strings.NewReader("a,b"), objectstorage.PutOptions{ContentType: "text/plain"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.NewRuntime(config.Config{})
	repo := &sharedFileSnapshotRepo{source: model.FileObject{FileID: "same", UserID: 1, FileName: "original.txt", MimeType: "text/plain", StoragePath: "example.txt"}}
	upload := appupload.NewServiceWithRuntime(cfg, mediaImageResultUploadRepository{source: repo.source}, nil, appupload.Hooks{}, appupload.ErrorSet{}, "test")
	upload.SetObjectStoreProvider(&conversationTestStoreProvider{store: store})
	svc := &Service{cfg: cfg, repo: repo, uploadSvc: upload}
	for _, tc := range []struct{ raw, want string }{
		{`[{"file_id":"same","file_name":"report.csv","mime_type":"text/html"}]`, "report.csv"},
		{`[{"file_id":"same","file_name":"a.txt"},{"file_id":"same","file_name":"b.txt"}]`, "attachment"},
		{`[{"file_id":"same","file_name":"../a.txt"}]`, "attachment"},
		{`[{"file_id":"same"}]`, "attachment"},
	} {
		repo.messages = []model.Message{{PublicID: "m", Role: "assistant", Attachments: tc.raw}}
		content, err := svc.OpenSharedConversationFileContent(ctx, "share", "same")
		if err != nil {
			t.Fatal(err)
		}
		_ = content.Reader.Close()
		if content.File.FileName != tc.want || content.ContentType != "text/plain" {
			t.Fatalf("download: %q %q", content.File.FileName, content.ContentType)
		}
		if _, err := svc.OpenSharedConversationFileContent(ctx, "share", "not-shared"); !errors.Is(err, ErrFileNotFound) {
			t.Fatalf("missing file: %v", err)
		}
		if _, err := svc.cloneSharedFiles(ctx, 1, 2, repo.messages); err != nil {
			t.Fatal(err)
		}
		if repo.cloned.FileName != tc.want || repo.cloned.MimeType != "text/plain" || repo.cloned.UserID != 2 || repo.source.FileName != "original.txt" {
			t.Fatalf("clone: %#v", repo.cloned)
		}
	}
}
