package conversation

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/repository"
	"go.uber.org/zap"
)

type branchContextRepositoryStub struct {
	repository.ConversationRepository
	messages []model.Message
	calls    int
}

func (s *branchContextRepositoryStub) ListMessageAncestors(_ context.Context, _ uint, leafMessageID uint, maxDepth int) ([]model.Message, error) {
	s.calls++
	leafIndex := -1
	for index := range s.messages {
		if s.messages[index].ID == leafMessageID {
			leafIndex = index
			break
		}
	}
	if leafIndex < 0 {
		return nil, nil
	}
	start := leafIndex - maxDepth + 1
	if start < 0 {
		start = 0
	}
	return append([]model.Message(nil), s.messages[start:leafIndex+1]...), nil
}

func buildBranchContextMessages(count int) []model.Message {
	messages := make([]model.Message, 0, count)
	for index := 1; index <= count; index++ {
		message := model.Message{
			ID:       uint(index),
			PublicID: fmt.Sprintf("message_%d", index),
			Role:     "user",
			Status:   "success",
			Content:  "content",
		}
		if index%2 == 0 {
			message.Role = "assistant"
		}
		if index > 1 {
			parentID := uint(index - 1)
			message.ParentMessageID = &parentID
		}
		messages = append(messages, message)
	}
	return messages
}

func TestLoadMessageBranchContextStopsAtVerifiedSnapshotBoundary(t *testing.T) {
	messages := buildBranchContextMessages(600)
	repo := &branchContextRepositoryStub{messages: messages}
	service := &Service{repo: repo, logger: zap.NewNop()}
	parentID := uint(600)
	branch := &messageBranchState{ParentMessageID: &parentID}
	snapshot := &model.ContextSnapshot{
		SummaryText:           "summary",
		CoveredUntilMessageID: 300,
		CoveredUntilPublicID:  "message_300",
		CoveragePathHash:      "verified",
		CoveredMessageCount:   300,
	}

	if err := service.loadMessageBranchContext(t.Context(), 9, branch, snapshot); err != nil {
		t.Fatalf("loadMessageBranchContext() error = %v", err)
	}
	if repo.calls != 2 {
		t.Fatalf("expected two bounded ancestor pages, got %d", repo.calls)
	}
	if len(branch.ExistingMessages) != 301 {
		t.Fatalf("expected boundary through leaf, got %d messages", len(branch.ExistingMessages))
	}
	if branch.ExistingMessages[0].ID != 300 || branch.ExistingMessages[len(branch.ExistingMessages)-1].ID != 600 {
		t.Fatalf("expected active path 300..600, got %d..%d", branch.ExistingMessages[0].ID, branch.ExistingMessages[len(branch.ExistingMessages)-1].ID)
	}
}

func TestLoadMessageBranchContextReadsRootWithoutSnapshot(t *testing.T) {
	messages := buildBranchContextMessages(600)
	repo := &branchContextRepositoryStub{messages: messages}
	service := &Service{repo: repo, logger: zap.NewNop()}
	parentID := uint(600)
	branch := &messageBranchState{ParentMessageID: &parentID}

	if err := service.loadMessageBranchContext(t.Context(), 9, branch, nil); err != nil {
		t.Fatalf("loadMessageBranchContext() error = %v", err)
	}
	if repo.calls != 3 {
		t.Fatalf("expected three bounded ancestor pages, got %d", repo.calls)
	}
	if len(branch.ExistingMessages) != 600 || branch.ExistingMessages[0].ID != 1 || branch.ExistingMessages[599].ID != 600 {
		t.Fatalf("expected complete root-to-leaf path, got %#v", branch.ExistingMessages)
	}
}

func TestFilterBranchContextKeepsHistoryAfterSuccessfulAssistantRetry(t *testing.T) {
	rootUserID := uint(1)
	rootAssistantID := uint(2)
	failedUserID := uint(3)
	retryAssistantID := uint(4)
	failedAssistantID := uint(5)
	historicalAttachments, err := json.Marshal([]attachmentSnapshotRef{{FileID: "file_from_history"}})
	if err != nil {
		t.Fatalf("marshal attachments: %v", err)
	}
	retriedAttachments, err := json.Marshal([]attachmentSnapshotRef{{FileID: "file_from_retried_user"}})
	if err != nil {
		t.Fatalf("marshal retried user attachments: %v", err)
	}
	ancestors := []model.Message{
		{ID: rootUserID, PublicID: "msg_root_user", Role: "user", Status: "success", Attachments: string(historicalAttachments)},
		{ID: rootAssistantID, PublicID: "msg_root_assistant", ParentMessageID: &rootUserID, Role: "assistant", Status: "success"},
		{ID: failedUserID, PublicID: "msg_failed_user", ParentMessageID: &rootAssistantID, Role: "user", Status: "error", Attachments: string(retriedAttachments)},
		{ID: retryAssistantID, PublicID: "msg_retry_assistant", ParentMessageID: &failedUserID, SourceMessageID: &failedAssistantID, Role: "assistant", BranchReason: "retry", Status: "success"},
	}

	normalized := filterBranchContextMessages(recoverAssistantRetryUserStates(ancestors), 0)

	if len(normalized) != len(ancestors) {
		t.Fatalf("expected complete history after successful retry, got %#v", normalized)
	}
	for index, expected := range ancestors {
		if normalized[index].ID != expected.ID {
			t.Fatalf("expected message %d at index %d, got %#v", expected.ID, index, normalized)
		}
	}
	if normalized[2].Status != "success" {
		t.Fatalf("expected recovered user to be usable as context, got status %q", normalized[2].Status)
	}
	if ancestors[2].Status != "error" {
		t.Fatalf("expected normalization to leave persisted message state unchanged, got status %q", ancestors[2].Status)
	}
	fileIDs := collectConversationFileIDs(normalized, nil)
	if len(fileIDs) != 2 || fileIDs[0] != "file_from_history" || fileIDs[1] != "file_from_retried_user" {
		t.Fatalf("expected historical attachment to remain in context, got %#v", fileIDs)
	}
}

func TestRecoverAssistantRetryUserStatesRestoresExpandedContext(t *testing.T) {
	rootUserID := uint(1)
	rootAssistantID := uint(2)
	failedUserID := uint(3)
	sourceAssistantID := uint(4)
	retryAssistantID := uint(5)
	retriedAttachments, err := json.Marshal([]attachmentSnapshotRef{{FileID: "file_from_retried_user"}})
	if err != nil {
		t.Fatalf("marshal retried user attachments: %v", err)
	}
	messages := []model.Message{
		{ID: rootUserID, Role: "user", Status: "success"},
		{ID: rootAssistantID, ParentMessageID: &rootUserID, Role: "assistant", Status: "success"},
		{ID: failedUserID, ParentMessageID: &rootAssistantID, Role: "user", Status: "error", Attachments: string(retriedAttachments)},
		{ID: retryAssistantID, ParentMessageID: &failedUserID, SourceMessageID: &sourceAssistantID, Role: "assistant", BranchReason: "retry", Status: "success"},
		{ID: 6, ParentMessageID: &retryAssistantID, Role: "user", Status: "pending"},
	}

	recovered := recoverAssistantRetryUserStates(messages)

	if len(recovered) != len(messages) {
		t.Fatalf("expected expanded context length %d, got %#v", len(messages), recovered)
	}
	if recovered[2].Status != "success" {
		t.Fatalf("expected retried user to be recovered, got status %q", recovered[2].Status)
	}
	if recovered[4].Status != "pending" {
		t.Fatalf("expected unrelated message state to remain pending, got %q", recovered[4].Status)
	}
	if messages[2].Status != "error" {
		t.Fatalf("expected persisted state copy to remain unchanged, got %q", messages[2].Status)
	}
	fileIDs := collectConversationFileIDs(recovered, nil)
	if len(fileIDs) != 1 || fileIDs[0] != "file_from_retried_user" {
		t.Fatalf("expected recovered attachment in expanded context, got %#v", fileIDs)
	}
}

func TestFilterBranchContextDoesNotRecoverFailedRetry(t *testing.T) {
	rootUserID := uint(1)
	rootAssistantID := uint(2)
	failedUserID := uint(3)
	failedAssistantID := uint(5)
	ancestors := []model.Message{
		{ID: rootUserID, PublicID: "msg_root_user", Role: "user", Status: "success"},
		{ID: rootAssistantID, PublicID: "msg_root_assistant", ParentMessageID: &rootUserID, Role: "assistant", Status: "success"},
		{ID: failedUserID, PublicID: "msg_failed_user", ParentMessageID: &rootAssistantID, Role: "user", Status: "error"},
		{ID: 4, PublicID: "msg_failed_retry", ParentMessageID: &failedUserID, SourceMessageID: &failedAssistantID, Role: "assistant", BranchReason: "retry", Status: "error"},
	}

	normalized := filterBranchContextMessages(recoverAssistantRetryUserStates(ancestors), 0)

	if len(normalized) != 2 || normalized[0].ID != rootUserID || normalized[1].ID != rootAssistantID {
		t.Fatalf("expected failed retry tail removed from context, got %#v", normalized)
	}
}

func TestIsRecoveredAssistantRetryUserRequiresGenuineUsableRetry(t *testing.T) {
	failedUserID := uint(10)
	sourceAssistantID := uint(11)
	otherUserID := uint(12)
	tests := []struct {
		name      string
		user      model.Message
		assistant model.Message
		expected  bool
	}{
		{
			name:      "successful retry",
			user:      model.Message{ID: failedUserID, Role: "user", Status: "error"},
			assistant: model.Message{Role: "assistant", ParentMessageID: &failedUserID, SourceMessageID: &sourceAssistantID, BranchReason: "retry", Status: "success"},
			expected:  true,
		},
		{
			name:      "interrupted retry",
			user:      model.Message{ID: failedUserID, Role: "user", Status: "error"},
			assistant: model.Message{Role: "assistant", ParentMessageID: &failedUserID, SourceMessageID: &sourceAssistantID, BranchReason: "retry", Status: "interrupted"},
			expected:  true,
		},
		{
			name:      "failed retry",
			user:      model.Message{ID: failedUserID, Role: "user", Status: "error"},
			assistant: model.Message{Role: "assistant", ParentMessageID: &failedUserID, SourceMessageID: &sourceAssistantID, BranchReason: "retry", Status: "error"},
		},
		{
			name:      "non-retry assistant",
			user:      model.Message{ID: failedUserID, Role: "user", Status: "error"},
			assistant: model.Message{Role: "assistant", ParentMessageID: &failedUserID, SourceMessageID: &sourceAssistantID, BranchReason: "default", Status: "success"},
		},
		{
			name:      "retry without source",
			user:      model.Message{ID: failedUserID, Role: "user", Status: "error"},
			assistant: model.Message{Role: "assistant", ParentMessageID: &failedUserID, BranchReason: "retry", Status: "success"},
		},
		{
			name:      "retry with different parent",
			user:      model.Message{ID: failedUserID, Role: "user", Status: "error"},
			assistant: model.Message{Role: "assistant", ParentMessageID: &otherUserID, SourceMessageID: &sourceAssistantID, BranchReason: "retry", Status: "success"},
		},
		{
			name:      "already successful user",
			user:      model.Message{ID: failedUserID, Role: "user", Status: "success"},
			assistant: model.Message{Role: "assistant", ParentMessageID: &failedUserID, SourceMessageID: &sourceAssistantID, BranchReason: "retry", Status: "success"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			messages := []model.Message{test.user, test.assistant}
			if actual := isRecoveredAssistantRetryUser(messages, 0); actual != test.expected {
				t.Fatalf("expected recovered=%v, got %v", test.expected, actual)
			}
		})
	}
}

func TestFilterBranchContextSkipsFailedTail(t *testing.T) {
	rootID := uint(1)
	assistantID := uint(2)
	ancestors := []model.Message{
		{ID: rootID, PublicID: "msg_success_user", Role: "user", Status: "success"},
		{ID: assistantID, PublicID: "msg_success_assistant", ParentMessageID: &rootID, Role: "assistant", Status: "success"},
		{ID: 3, PublicID: "msg_failed_assistant", ParentMessageID: &assistantID, Role: "assistant", Status: "error"},
	}

	normalized := filterBranchContextMessages(ancestors, 0)

	if len(normalized) != 2 || normalized[0].ID != rootID || normalized[1].ID != assistantID {
		t.Fatalf("expected failed tail removed from context, got %#v", normalized)
	}
}

func TestFilterBranchContextPreservesHistoryAcrossFailedMiddle(t *testing.T) {
	firstUserID := uint(1)
	failedAssistantID := uint(2)
	recoveredUserID := uint(3)
	recoveredAssistantID := uint(4)
	ancestors := []model.Message{
		{ID: firstUserID, PublicID: "msg_first_user", Role: "user", Status: "success"},
		{ID: failedAssistantID, PublicID: "msg_failed_assistant", ParentMessageID: &firstUserID, Role: "assistant", Status: "error"},
		{ID: recoveredUserID, PublicID: "msg_recovered_user", ParentMessageID: &failedAssistantID, Role: "user", Status: "success"},
		{ID: recoveredAssistantID, PublicID: "msg_recovered_assistant", ParentMessageID: &recoveredUserID, Role: "assistant", Status: "success"},
	}

	normalized := filterBranchContextMessages(ancestors, 0)

	if len(normalized) != 3 || normalized[0].ID != firstUserID || normalized[1].ID != recoveredUserID || normalized[2].ID != recoveredAssistantID {
		t.Fatalf("expected valid history on both sides of failed middle, got %#v", normalized)
	}
}

func TestFilterBranchContextReturnsEmptyForOnlyFailedMessages(t *testing.T) {
	ancestors := []model.Message{
		{ID: 1, PublicID: "msg_failed_user", Role: "user", Status: "error"},
		{ID: 2, PublicID: "msg_failed_assistant", Role: "assistant", Status: "error"},
	}

	normalized := filterBranchContextMessages(ancestors, 0)

	if len(normalized) != 0 {
		t.Fatalf("expected empty context, got %#v", normalized)
	}
}

func TestSelectLatestDefaultParentCandidatePrefersSuccessfulAssistant(t *testing.T) {
	userOneID := uint(1)
	assistantOneID := uint(2)
	userTwoID := uint(3)
	messages := []model.Message{
		{ID: userOneID, PublicID: "msg_user_1", Role: "user", Status: "success"},
		{ID: assistantOneID, PublicID: "msg_assistant_1", ParentMessageID: &userOneID, Role: "assistant", Status: "success"},
		{ID: userTwoID, PublicID: "msg_user_2", ParentMessageID: &assistantOneID, Role: "user", Status: "success"},
		{ID: 4, PublicID: "msg_assistant_2", ParentMessageID: &userTwoID, Role: "assistant", Status: "pending"},
	}

	parent := selectLatestDefaultParentCandidate(messages)

	if parent == nil || parent.ID != assistantOneID {
		t.Fatalf("expected latest successful assistant as parent, got %#v", parent)
	}
}

func TestSelectLatestDefaultParentCandidateUsesLatestCompletedTurn(t *testing.T) {
	userOneID := uint(1)
	assistantOneID := uint(2)
	userTwoID := uint(3)
	assistantTwoID := uint(4)
	messages := []model.Message{
		{ID: userOneID, PublicID: "msg_user_1", Role: "user", Status: "success"},
		{ID: assistantOneID, PublicID: "msg_assistant_1", ParentMessageID: &userOneID, Role: "assistant", Status: "success"},
		{ID: userTwoID, PublicID: "msg_user_2", ParentMessageID: &assistantOneID, Role: "user", Status: "success"},
		{ID: assistantTwoID, PublicID: "msg_assistant_2", ParentMessageID: &userTwoID, Role: "assistant", Status: "success"},
	}

	parent := selectLatestDefaultParentCandidate(messages)

	if parent == nil || parent.ID != assistantTwoID {
		t.Fatalf("expected newest successful assistant as parent, got %#v", parent)
	}
}

func TestSelectLatestDefaultParentCandidateFallsBackToSuccessfulUser(t *testing.T) {
	messages := []model.Message{
		{ID: 1, PublicID: "msg_user_1", Role: "user", Status: "success"},
	}

	parent := selectLatestDefaultParentCandidate(messages)

	if parent == nil || parent.ID != 1 {
		t.Fatalf("expected successful user fallback as parent, got %#v", parent)
	}
}

func TestBuildBranchMessagePathReusesExistingUserForAssistantRetry(t *testing.T) {
	rootID := uint(1)
	userID := uint(2)
	assistantID := uint(3)
	branch := &messageBranchState{
		ExistingMessages: []model.Message{
			{ID: rootID, PublicID: "msg_root", Role: "assistant", Status: "success"},
			{ID: userID, PublicID: "msg_user", ParentMessageID: &rootID, Role: "user", Status: "success"},
		},
		ReuseUserMessage: &model.Message{ID: userID, PublicID: "msg_user", ParentMessageID: &rootID, Role: "user", Status: "success"},
	}
	assistantMessage := &model.Message{ID: assistantID, PublicID: "msg_assistant_retry", ParentMessageID: &userID, Role: "assistant", Status: "pending"}

	path := buildBranchMessagePath(branch, assistantMessage)

	if len(path) != 2 {
		t.Fatalf("expected reused user path without pending assistant, got %#v", path)
	}
	if path[0].ID != rootID || path[1].ID != userID {
		t.Fatalf("expected root -> reused user path, got %#v", path)
	}
}

func TestBranchContextExcludesFailedImagesButKeepsCurrentTurn(t *testing.T) {
	const old = `[{"file_id":"old","kind":"image"}]`
	const current = `[{"file_id":"current","kind":"image"}]`
	first, failed, reply := uint(1), uint(2), uint(3)
	for _, tc := range []struct {
		reason string
		reuse  bool
	}{
		{"default", false}, {"edit", false}, {"retry", false}, {"retry", true},
	} {
		branch := &messageBranchState{ExistingMessages: []model.Message{
			{ID: first, Role: "user", Status: "success", Attachments: old},
			{ID: failed, ParentMessageID: &first, Role: "user", Status: "error", Attachments: `[{"file_id":"old","kind":"image"},{"file_id":"failed","kind":"image"}]`},
			{ID: reply, ParentMessageID: &failed, Role: "assistant", Status: "error"},
		}}
		user := &model.Message{ID: 4, ParentMessageID: &reply, Role: "user", Status: "pending", BranchReason: tc.reason, Attachments: current}
		if tc.reuse {
			user.Status = "error"
			branch.ExistingMessages = append(branch.ExistingMessages, *user)
			branch.ReuseUserMessage = user
		}
		path := buildModelContextMessages(branch, user)
		if len(path) != 2 || path[0].ID != first || path[1].ID != user.ID {
			t.Fatalf("%+v: expected successful ancestor and current user only, got %+v", tc, path)
		}
		ids := collectConversationFileIDs(path, parseAttachmentSnapshotFileIDs(user.Attachments))
		refs := conversationImageRefs(path, []AttachmentInput{{FileID: "current", Current: true}}, 10)
		if len(ids) != 2 || ids[0] != "old" || ids[1] != "current" || len(refs) != 1 || refs[0].fileID != "old" || refs[0].messageIndex != 0 {
			t.Fatalf("%+v: inconsistent attachments: ids=%v refs=%v", tc, ids, refs)
		}
	}
}

func TestCanceledAssistantDoesNotTruncatePriorDefaultContext(t *testing.T) {
	rootUserID := uint(1)
	rootAssistantID := uint(2)
	canceledUserID := uint(3)
	canceledAssistantID := uint(4)
	currentUserID := uint(5)
	messages := []model.Message{
		{ID: rootUserID, PublicID: "msg_root_user", Role: "user", Status: "success", Content: "root question"},
		{ID: rootAssistantID, PublicID: "msg_root_assistant", ParentMessageID: &rootUserID, Role: "assistant", Status: "success", Content: "root answer"},
		{ID: canceledUserID, PublicID: "msg_canceled_user", ParentMessageID: &rootAssistantID, Role: "user", Status: "success", Content: "long request"},
		{ID: canceledAssistantID, PublicID: "msg_canceled_assistant", ParentMessageID: &canceledUserID, Role: "assistant", Status: "canceled", Content: "partial answer"},
	}
	repo := &branchContextRepositoryStub{messages: messages}
	service := &Service{repo: repo, logger: zap.NewNop()}
	branch := &messageBranchState{ParentMessageID: &canceledAssistantID}

	if err := service.loadMessageBranchContext(t.Context(), 9, branch, nil); err != nil {
		t.Fatalf("loadMessageBranchContext() error = %v", err)
	}
	currentUser := &model.Message{
		ID:              currentUserID,
		PublicID:        "msg_current_user",
		ParentMessageID: &canceledAssistantID,
		Role:            "user",
		Status:          "pending",
		Content:         "continue with the original context",
	}
	path := buildModelContextMessages(branch, currentUser)

	if len(path) != 4 {
		t.Fatalf("expected prior successful history and current user after filtering canceled assistant, got %#v", path)
	}
	wantIDs := []uint{rootUserID, rootAssistantID, canceledUserID, currentUserID}
	for index, wantID := range wantIDs {
		if path[index].ID != wantID {
			t.Fatalf("path[%d].ID = %d, want %d; path=%#v", index, path[index].ID, wantID, path)
		}
	}
	history := historyMessagesFromDomain(path, historyMessageOptions{})
	history = mergeConsecutiveSameRoleMessages(history)
	if len(history) != 3 {
		t.Fatalf("expected three outbound transcript messages after merging adjacent users, got %#v", history)
	}
	if history[0].Role != "user" || history[1].Role != "assistant" || history[2].Role != "user" {
		t.Fatalf("unexpected outbound roles after canceled response filtering: %#v", history)
	}
	if history[2].Content != "long request\n\ncontinue with the original context" {
		t.Fatalf("expected canceled turn user and continuation to remain, got %q", history[2].Content)
	}
	for _, message := range history {
		if message.Content == "partial answer" {
			t.Fatalf("canceled assistant content leaked into outbound context: %#v", history)
		}
	}
}
