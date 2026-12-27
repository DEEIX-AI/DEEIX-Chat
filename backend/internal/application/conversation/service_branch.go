package conversation

import (
	"context"
	"errors"
	"strings"

	appcompact "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/compact"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/textutil"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/traceid"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/shared/tokenestimate"
	"go.uber.org/zap"
)

const estimatedConversationImageTokens int64 = 1024

const (
	defaultBranchPreviewDepth = 2000
	defaultBranchPreviewLimit = 32
	contextAncestorPageSize   = 256
	contextAncestorMaxCount   = 10000
	contextAncestorMaxBytes   = 64 << 20
)

var errContextAncestorSafetyLimit = errors.New("context ancestor safety limit exceeded")

type messageBranchState struct {
	ExistingMessages []model.Message
	ParentMessageID  *uint
	ParentPublicID   string
	SourceMessageID  *uint
	SourcePublicID   string
	ReuseUserMessage *model.Message
}

func (s *Service) resolveMessageBranch(
	ctx context.Context,
	conversationID uint,
	userID uint,
	parentPublicID string,
	sourcePublicID string,
	branchReason string,
) (*messageBranchState, error) {
	resolveByPublicID := func(publicID string) (*model.Message, error) {
		normalized := strings.TrimSpace(publicID)
		if normalized == "" {
			return nil, nil
		}
		item, findErr := s.repo.GetMessageByPublicID(ctx, conversationID, userID, normalized)
		if findErr != nil {
			return nil, ErrInvalidMessageBranch
		}
		return item, nil
	}

	parentMessage, err := resolveByPublicID(parentPublicID)
	if err != nil {
		return nil, err
	}
	sourceMessage, err := resolveByPublicID(sourcePublicID)
	if err != nil {
		return nil, err
	}

	if sourceMessage != nil {
		if branchReason != "retry" && branchReason != "edit" {
			return nil, ErrInvalidMessageBranch
		}

		expectedParentID := sourceMessage.ParentMessageID
		switch {
		case expectedParentID == nil && parentMessage != nil:
			return nil, ErrInvalidMessageBranch
		case expectedParentID != nil && parentMessage == nil:
			cachedParent, findErr := s.repo.GetMessageByID(ctx, conversationID, *expectedParentID)
			if findErr != nil {
				return nil, ErrInvalidMessageBranch
			}
			parentMessage = cachedParent
		case expectedParentID != nil && parentMessage != nil && parentMessage.ID != *expectedParentID:
			return nil, ErrInvalidMessageBranch
		}
		switch sourceMessage.Role {
		case "user":
			// 用户重试/编辑会创建新的用户兄弟消息及新的助手子消息。
		case "assistant":
			if branchReason != "retry" || parentMessage == nil || parentMessage.Role != "user" {
				return nil, ErrInvalidMessageBranch
			}
		default:
			return nil, ErrInvalidMessageBranch
		}
	} else if branchReason != "default" {
		return nil, ErrInvalidMessageBranch
	}

	// 当没有指定 parent 和 source 时，从最近成功上下文里选择默认续聊锚点。
	// 不直接使用最新 DB 行，避免 pending/error 消息或分支 sibling 把上下文带偏。
	if parentMessage == nil && sourceMessage == nil {
		recent, latestErr := s.repo.ListLatestBranchPreviewMessages(
			ctx,
			conversationID,
			defaultBranchPreviewDepth,
			defaultBranchPreviewLimit,
		)
		if latestErr == nil {
			parentMessage = selectLatestDefaultParentCandidate(recent)
		} else {
			s.logger.Warn("list_branch_preview_for_default_branch_failed",
				zap.String("trace_id", traceid.FromContext(ctx)),
				zap.Uint("conversation_id", conversationID),
				zap.Error(latestErr),
			)
		}
	}

	state := &messageBranchState{
		ExistingMessages: nil,
	}
	if parentMessage != nil {
		state.ParentMessageID = &parentMessage.ID
		state.ParentPublicID = parentMessage.PublicID
	}
	if sourceMessage != nil {
		state.SourceMessageID = &sourceMessage.ID
		state.SourcePublicID = sourceMessage.PublicID
		if sourceMessage.Role == "assistant" {
			userMessage := *parentMessage
			state.ReuseUserMessage = &userMessage
		}
	}
	return state, nil
}

// loadMessageBranchContext 分页有界地加载一条活动祖先路径。
// 分支选择有意保持轻量；完整消息仅在
// 路由与最新滚动快照确定后才加载。已验证的
// 快照边界会提前终止扫描，而没有快照的会话
// 会读取到根节点，确保首次压缩绝不会对
// 被静默截断的后缀进行摘要。
func (s *Service) loadMessageBranchContext(
	ctx context.Context,
	conversationID uint,
	branch *messageBranchState,
	snapshot *model.ContextSnapshot,
) error {
	if branch == nil || branch.ParentMessageID == nil || *branch.ParentMessageID == 0 {
		return nil
	}

	leafID := *branch.ParentMessageID
	path := make([]model.Message, 0, contextAncestorPageSize)
	loadedCount := 0
	loadedBytes := 0
	boundaryFound := false
	for leafID > 0 {
		page, err := s.repo.ListMessageAncestors(ctx, conversationID, leafID, contextAncestorPageSize)
		if err != nil {
			return err
		}
		if len(page) == 0 {
			break
		}

		pageStart := 0
		if appcompact.SnapshotHasCoverage(snapshot) {
			for index := range page {
				if page[index].ID == snapshot.CoveredUntilMessageID &&
					strings.TrimSpace(page[index].PublicID) == strings.TrimSpace(snapshot.CoveredUntilPublicID) {
					pageStart = index
					boundaryFound = true
					break
				}
			}
		}

		segment := page[pageStart:]
		loadedCount += len(segment)
		loadedBytes += contextMessagesPayloadBytes(segment)
		if loadedCount > contextAncestorMaxCount || loadedBytes > contextAncestorMaxBytes {
			return errContextAncestorSafetyLimit
		}
		path = append(append(make([]model.Message, 0, len(segment)+len(path)), segment...), path...)
		if boundaryFound || len(page) < contextAncestorPageSize || page[0].ParentMessageID == nil {
			break
		}
		leafID = *page[0].ParentMessageID
	}

	if appcompact.SnapshotHasCoverage(snapshot) && !boundaryFound && s.logger != nil {
		s.logger.Warn("context_snapshot_not_on_active_branch",
			zap.String("trace_id", traceid.FromContext(ctx)),
			zap.Uint("conversation_id", conversationID),
			zap.Uint("snapshot_boundary_message_id", snapshot.CoveredUntilMessageID),
		)
	}
	branch.ExistingMessages = path
	return nil
}

func contextMessagesPayloadBytes(messages []model.Message) int {
	total := 0
	for _, message := range messages {
		total += len(message.Content)
		total += len(message.ReasoningContent)
		total += len(message.Attachments)
		total += len(message.ErrorMessage)
	}
	return total
}

// recoverAssistantRetryUserStates 在助手重试产生可用输出后，
// 使复用的用户消息成为有效上下文。持久化历史保持
// 不变，以便仍可诊断原先失败的运行。
func recoverAssistantRetryUserStates(messages []model.Message) []model.Message {
	var recovered []model.Message
	for index := range messages {
		if !isRecoveredAssistantRetryUser(messages, index) {
			continue
		}
		if recovered == nil {
			recovered = append([]model.Message(nil), messages...)
		}
		recovered[index].Status = "success"
		recovered[index].ErrorCode = ""
		recovered[index].ErrorMessage = ""
	}
	if recovered == nil {
		return messages
	}
	return recovered
}

func isRecoveredAssistantRetryUser(messages []model.Message, index int) bool {
	if index < 0 || index+1 >= len(messages) {
		return false
	}
	userMessage := &messages[index]
	retryAssistant := &messages[index+1]
	if userMessage.Role != "user" || !strings.EqualFold(strings.TrimSpace(userMessage.Status), "error") {
		return false
	}
	if retryAssistant.Role != "assistant" ||
		!strings.EqualFold(strings.TrimSpace(retryAssistant.BranchReason), "retry") ||
		retryAssistant.SourceMessageID == nil ||
		!isContextMessage(retryAssistant) {
		return false
	}
	return retryAssistant.ParentMessageID != nil && *retryAssistant.ParentMessageID == userMessage.ID
}

func isContextMessage(item *model.Message) bool {
	if item == nil {
		return false
	}
	status := strings.TrimSpace(item.Status)
	if strings.EqualFold(status, "success") {
		return true
	}
	return item.Role == "assistant" && strings.EqualFold(status, "interrupted")
}

func selectLatestDefaultParentCandidate(messages []model.Message) *model.Message {
	for index := len(messages) - 1; index >= 0; index-- {
		item := messages[index]
		if item.Role == "assistant" && isContextMessage(&item) {
			return &item
		}
	}
	for index := len(messages) - 1; index >= 0; index-- {
		item := messages[index]
		if (item.Role == "user" || item.Role == "system") && isContextMessage(&item) {
			return &item
		}
	}
	return nil
}

// buildBranchMessagePath 使用祖先消息链构建完整活跃分支路径。
func buildBranchMessagePath(branch *messageBranchState, userMessage *model.Message) []model.Message {
	if branch == nil || userMessage == nil {
		return nil
	}
	if branch.ReuseUserMessage != nil {
		return buildMessagePath(branch.ExistingMessages, branch.ReuseUserMessage.ID)
	}
	allMessages := make([]model.Message, 0, len(branch.ExistingMessages)+1)
	allMessages = append(allMessages, branch.ExistingMessages...)
	allMessages = append(allMessages, *userMessage)
	return buildMessagePath(allMessages, userMessage.ID)
}

// buildModelContextMessages 先解析完整的活动分支，再移除
// 不可用的行。将拓扑与提示词可用性分离，可防止
// 已取消或失败的祖先打断父链并静默
// 丢弃其余有效历史。
func buildModelContextMessages(branch *messageBranchState, userMessage *model.Message) []model.Message {
	messages := buildBranchMessagePath(branch, userMessage)
	messages = recoverAssistantRetryUserStates(messages)
	messages = filterBlockedMessages(messages)
	// 重试和编辑也只消费有效祖先。否则历史图片仍在消息快照中，
	// 但失败轮次的文件不会进入 collectConversationFileIDs。
	currentMessageID := uint(0)
	if branch != nil && branch.ReuseUserMessage != nil {
		currentMessageID = branch.ReuseUserMessage.ID
	} else if userMessage != nil {
		currentMessageID = userMessage.ID
	}
	return filterBranchContextMessages(messages, currentMessageID)
}

// filterBranchContextMessages 不把无效历史作为边界；本轮新建或重试复用的用户行
// 可能仍为 pending 或 error，除非审核已将其移除，否则必须保留。
func filterBranchContextMessages(messages []model.Message, currentMessageID uint) []model.Message {
	if len(messages) == 0 {
		return messages
	}
	filtered := make([]model.Message, 0, len(messages))
	for index := range messages {
		item := messages[index]
		if currentMessageID != 0 && item.ID == currentMessageID {
			filtered = append(filtered, item)
			continue
		}
		if isContextMessage(&item) {
			filtered = append(filtered, item)
		}
	}
	return filtered
}

func conversationImageTokenReserveByMessage(messages []model.Message) map[int]int64 {
	reserve := make(map[int]int64)
	remaining := maxConversationImageContextCount
	for messageIndex := len(messages) - 1; messageIndex >= 0 && remaining > 0; messageIndex-- {
		message := messages[messageIndex]
		if !strings.EqualFold(strings.TrimSpace(message.Role), "user") {
			continue
		}
		refs := parseAttachmentSnapshotRefs(message.Attachments)
		for attachmentIndex := len(refs) - 1; attachmentIndex >= 0 && remaining > 0; attachmentIndex-- {
			ref := refs[attachmentIndex]
			mimeType := textutil.FirstNonEmpty(ref.DetectedMIME, ref.MimeType)
			if normalizeAttachmentKind(ref.Kind, mimeType) != "image" {
				continue
			}
			reserve[messageIndex] += estimatedConversationImageTokens
			remaining--
		}
	}
	return reserve
}

func estimateDomainMessageTokens(message model.Message, includeReasoningContent bool) int64 {
	tokens := tokenestimate.Estimate(message.Content)
	if includeReasoningContent && message.Role == "assistant" {
		tokens += tokenestimate.Estimate(message.ReasoningContent)
	}
	return tokens
}

func buildRAGQuery(contextMessages []model.Message, currentContent string, historyTurns int) string {
	current := strings.TrimSpace(currentContent)
	if historyTurns <= 0 || len(contextMessages) == 0 {
		return current
	}

	recentUserSnippets := make([]string, 0, historyTurns)
	for i := len(contextMessages) - 2; i >= 0 && len(recentUserSnippets) < historyTurns; i-- {
		item := contextMessages[i]
		if item.Role != "user" {
			continue
		}
		snippet := textutil.CompactSnippet(item.Content, 240)
		if snippet == "" {
			continue
		}
		recentUserSnippets = append(recentUserSnippets, snippet)
	}
	if len(recentUserSnippets) == 0 {
		return current
	}
	for left, right := 0, len(recentUserSnippets)-1; left < right; left, right = left+1, right-1 {
		recentUserSnippets[left], recentUserSnippets[right] = recentUserSnippets[right], recentUserSnippets[left]
	}

	var builder strings.Builder
	builder.WriteString(current)
	builder.WriteString("\n\nRecent user context:\n")
	for _, snippet := range recentUserSnippets {
		builder.WriteString("- ")
		builder.WriteString(snippet)
		builder.WriteString("\n")
	}
	return strings.TrimSpace(builder.String())
}

func buildMessagePath(messages []model.Message, leafID uint) []model.Message {
	if leafID == 0 || len(messages) == 0 {
		return []model.Message{}
	}

	byID := make(map[uint]model.Message, len(messages))
	for _, item := range messages {
		byID[item.ID] = item
	}

	path := make([]model.Message, 0, len(messages))
	visited := make(map[uint]struct{}, len(messages))
	currentID := leafID
	for currentID != 0 {
		item, ok := byID[currentID]
		if !ok {
			break
		}
		if _, seen := visited[currentID]; seen {
			break
		}
		visited[currentID] = struct{}{}
		path = append(path, item)
		if item.ParentMessageID == nil {
			break
		}
		currentID = *item.ParentMessageID
	}

	for left, right := 0, len(path)-1; left < right; left, right = left+1, right-1 {
		path[left], path[right] = path[right], path[left]
	}
	return path
}
