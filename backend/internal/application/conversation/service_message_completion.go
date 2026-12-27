package conversation

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/application/channel"
	model "github.com/DEEIX-AI/DEEIX-Chat/backend/internal/domain/conversation"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/textutil"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/pkg/traceid"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/ports/llm"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/repository"
	"github.com/DEEIX-AI/DEEIX-Chat/backend/internal/shared/background"
	"go.uber.org/zap"
)

type persistMessageGenerationInput struct {
	SendInput                 SendMessageInput
	Conversation              *model.Conversation
	UserMessage               *model.Message
	AssistantMessage          *model.Message
	AssistantText             string
	AssistantReasoningContent string
	GeneratedImages           []llm.GeneratedImage
	GeneratedFiles            generatedFileBatch
	AttachmentTool            *attachmentTool
	InputTokens               int64
	CacheReadTokens           int64
	CacheWriteTokens          int64
	OutputTokens              int64
	ReasoningTokens           int64
	AssistantLatency          int64
	ResponseID                string
	StatefulPromptFingerprint string
	ToolCallRows              []model.ToolCall
	PersistedToolCallKeys     map[string]struct{}
	Route                     *channel.ResolvedRoute
	ReuseUserMessage          bool
	// SkipEmbed 将消息向量化推迟到审核屏障通过之后。
	SkipEmbed bool
}

type persistInterruptedMessageGenerationInput struct {
	SendInput              SendMessageInput
	UserMessage            *model.Message
	AssistantMessage       *model.Message
	AssistantText          string
	AssistantReasoningText string
	// EstimatedInputTokens / EstimatedOutputTokens / EstimatedReasoningTokens 是用量累加器按调用
	// 解析出的中断计费口径：已完成调用采用观测值，未上报的部分才用预估补齐。
	EstimatedInputTokens     int64
	EstimatedOutputTokens    int64
	EstimatedReasoningTokens int64
	UpstreamCallStarted      bool
	Usage                    llm.Usage
	UsageRecovered           bool
	AssistantLatency         int64
	Error                    error
	ToolCallRows             []model.ToolCall
	PersistedToolCallKeys    map[string]struct{}
	TraceRecorder            *messageTraceRecorder
	Route                    *channel.ResolvedRoute
	EffectiveOptions         map[string]any
	ServerSideToolUsage      map[string]int64
	// MCPToolUsage 聚合中断前成功的 MCP 调用；错误中断时也需带出已产生的上游费用。
	MCPToolUsage     []MCPToolUsageItem
	LLMCallCount     int
	StartedAt        time.Time
	ReuseUserMessage bool
}

type interruptedMessageGenerationMetrics struct {
	InputTokens      int64
	OutputTokens     int64
	LatencyMS        int64
	ErrorCode        string
	ErrorMessage     string
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
}

const (
	interruptedUsageSourceObserved  = "observed"
	interruptedUsageSourceRecovered = "recovered"
	interruptedUsageSourceEstimated = "estimated"
	interruptedUsageSourceMixed     = "mixed"
)

type persistMessageToolCallsInput struct {
	SendInput             SendMessageInput
	AssistantMessageID    uint
	RunID                 string
	Rows                  []model.ToolCall
	PersistedToolCallKeys map[string]struct{}
}

func (s *Service) persistSuccessfulMessageGeneration(ctx context.Context, input persistMessageGenerationInput) error {
	if input.ReuseUserMessage {
		input.AssistantMessage.InputTokens = input.InputTokens
		input.AssistantMessage.CacheReadTokens = input.CacheReadTokens
		input.AssistantMessage.CacheWriteTokens = input.CacheWriteTokens
	} else {
		input.UserMessage.InputTokens = input.InputTokens
		input.UserMessage.CacheReadTokens = input.CacheReadTokens
		input.UserMessage.CacheWriteTokens = input.CacheWriteTokens
		input.UserMessage.TokenUsage = input.InputTokens + input.CacheReadTokens + input.CacheWriteTokens
	}

	if completed, err := s.persistAssistantArtifactsIfPresent(ctx, input); err != nil {
		return err
	} else if completed {
		return s.finishSuccessfulMessageGeneration(ctx, input)
	}

	if !input.ReuseUserMessage {
		msgID := input.UserMessage.ID
		inputTokens, cacheReadTokens, cacheWriteTokens := input.InputTokens, input.CacheReadTokens, input.CacheWriteTokens
		background.Go(s.logger, "user_message_usage_update", func() {
			bgCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_ = s.repo.UpdateMessageUsage(bgCtx, msgID, repository.MessageUsageUpdate{
				InputTokens:      inputTokens,
				CacheReadTokens:  cacheReadTokens,
				CacheWriteTokens: cacheWriteTokens,
			})
		})
	}

	if err := s.repo.UpdateAssistantMessageCompletion(
		ctx,
		input.AssistantMessage.ID,
		repository.AssistantMessageCompletionUpdate{
			Content:          input.AssistantText,
			ReasoningContent: input.AssistantReasoningContent,
			KnowledgeSources: input.AssistantMessage.KnowledgeSources,
			InputTokens:      assistantCompletionInputTokens(input),
			OutputTokens:     input.OutputTokens,
			CacheReadTokens:  assistantCompletionCacheReadTokens(input),
			CacheWriteTokens: assistantCompletionCacheWriteTokens(input),
			ReasoningTokens:  input.ReasoningTokens,
			LatencyMS:        input.AssistantLatency,
			Status:           "success",
			ReasoningEffort:  input.AssistantMessage.ReasoningEffort,
		},
	); err != nil {
		return err
	}
	input.AssistantMessage.Content = input.AssistantText
	input.AssistantMessage.ReasoningContent = input.AssistantReasoningContent
	input.AssistantMessage.TokenUsage = input.OutputTokens + input.ReasoningTokens
	input.AssistantMessage.OutputTokens = input.OutputTokens
	input.AssistantMessage.ReasoningTokens = input.ReasoningTokens
	input.AssistantMessage.LatencyMS = input.AssistantLatency
	input.AssistantMessage.Status = "success"
	if input.ReuseUserMessage {
		input.AssistantMessage.TokenUsage = input.InputTokens + input.CacheReadTokens + input.CacheWriteTokens + input.OutputTokens + input.ReasoningTokens
	}

	return s.finishSuccessfulMessageGeneration(ctx, input)
}

func assistantCompletionInputTokens(input persistMessageGenerationInput) int64 {
	if input.ReuseUserMessage {
		return input.InputTokens
	}
	return 0
}

func assistantCompletionCacheReadTokens(input persistMessageGenerationInput) int64 {
	if input.ReuseUserMessage {
		return input.CacheReadTokens
	}
	return 0
}

func assistantCompletionCacheWriteTokens(input persistMessageGenerationInput) int64 {
	if input.ReuseUserMessage {
		return input.CacheWriteTokens
	}
	return 0
}

// persistAssistantArtifactsIfPresent 将制品与回复一次性关联，复用现有消息附件接口。
func (s *Service) persistAssistantArtifactsIfPresent(ctx context.Context, input persistMessageGenerationInput) (bool, error) {
	hasFiles := input.GeneratedFiles.present() || input.AttachmentTool.used()
	var normalized *assistantImageContentNormalization
	var err error
	if len(input.GeneratedImages) > 0 {
		normalized, err = s.normalizeAssistantGeneratedImages(ctx, assistantGeneratedImagesInput{
			UserID:             input.SendInput.UserID,
			ConversationID:     input.SendInput.ConversationID,
			AssistantMessageID: input.AssistantMessage.ID,
			ModelName:          successfulMessageGenerationModelName(input),
			ArtifactSource:     mediaArtifactSourceFor(input.Route),
			GeneratedImages:    input.GeneratedImages,
		})
	} else if !hasFiles {
		normalized, err = s.normalizeAssistantImageContent(ctx, assistantImageContentInput{
			UserID:             input.SendInput.UserID,
			ConversationID:     input.SendInput.ConversationID,
			AssistantMessageID: input.AssistantMessage.ID,
			ModelName:          successfulMessageGenerationModelName(input),
			Content:            input.AssistantText,
		})
	}
	if err == nil && hasFiles {
		if normalized == nil {
			normalized = &assistantImageContentNormalization{}
		}
		err = s.appendGeneratedFiles(ctx, input, normalized)
	}
	if err != nil || normalized == nil {
		return false, err
	}
	contentType := "image"
	content := normalized.Content
	if hasFiles {
		contentType = "mixed"
		if len(normalized.AttachmentRows) == 0 {
			contentType = "text"
		}
		content = strings.TrimSpace(documentReplyText(input.AssistantText) + "\n\n" + normalized.Content)
	} else if len(input.GeneratedImages) > 0 && strings.TrimSpace(input.AssistantText) != "" {
		contentType = "mixed"
		content = strings.TrimSpace(input.AssistantText) + "\n\n" + normalized.Content
	}

	if input.ReuseUserMessage {
		if err := s.repo.CompleteAssistantMessageWithGeneratedAttachments(
			ctx,
			input.AssistantMessage.ID,
			repository.AssistantMessageCompletionUpdate{
				ContentType:      contentType,
				Content:          content,
				ReasoningContent: input.AssistantReasoningContent,
				KnowledgeSources: input.AssistantMessage.KnowledgeSources,
				InputTokens:      input.InputTokens,
				OutputTokens:     input.OutputTokens,
				CacheReadTokens:  input.CacheReadTokens,
				CacheWriteTokens: input.CacheWriteTokens,
				ReasoningTokens:  input.ReasoningTokens,
				LatencyMS:        input.AssistantLatency,
				Status:           "success",
				ErrorCode:        input.AssistantMessage.ErrorCode,
				ReasoningEffort:  input.AssistantMessage.ReasoningEffort,
			},
			normalized.AttachmentRows,
		); err != nil {
			return false, err
		}
	} else {
		if err := s.repo.CompleteAssistantMessageWithAttachments(
			ctx,
			input.UserMessage.ID,
			repository.MessageUsageUpdate{
				InputTokens:      input.InputTokens,
				CacheReadTokens:  input.CacheReadTokens,
				CacheWriteTokens: input.CacheWriteTokens,
			},
			input.AssistantMessage.ID,
			repository.AssistantMessageCompletionUpdate{
				ContentType:      contentType,
				Content:          content,
				ReasoningContent: input.AssistantReasoningContent,
				KnowledgeSources: input.AssistantMessage.KnowledgeSources,
				OutputTokens:     input.OutputTokens,
				ReasoningTokens:  input.ReasoningTokens,
				LatencyMS:        input.AssistantLatency,
				Status:           "success",
				ErrorCode:        input.AssistantMessage.ErrorCode,
				ReasoningEffort:  input.AssistantMessage.ReasoningEffort,
			},
			normalized.AttachmentRows,
		); err != nil {
			return false, err
		}
	}

	input.AssistantMessage.ContentType = contentType
	input.AssistantMessage.Content = content
	input.AssistantMessage.ReasoningContent = input.AssistantReasoningContent
	if input.ReuseUserMessage {
		input.AssistantMessage.InputTokens = input.InputTokens
		input.AssistantMessage.CacheReadTokens = input.CacheReadTokens
		input.AssistantMessage.CacheWriteTokens = input.CacheWriteTokens
	}
	input.AssistantMessage.TokenUsage = input.OutputTokens + input.ReasoningTokens
	if input.ReuseUserMessage {
		input.AssistantMessage.TokenUsage += input.InputTokens + input.CacheReadTokens + input.CacheWriteTokens
	}
	input.AssistantMessage.OutputTokens = input.OutputTokens
	input.AssistantMessage.ReasoningTokens = input.ReasoningTokens
	input.AssistantMessage.LatencyMS = input.AssistantLatency
	input.AssistantMessage.Status = "success"
	input.AssistantMessage.Attachments = marshalAttachmentSnapshots(normalized.AttachmentSnapshots)
	input.AttachmentTool.finalize(input.ToolCallRows, true)
	return true, nil
}

func successfulMessageGenerationModelName(input persistMessageGenerationInput) string {
	if input.Conversation != nil {
		if value := strings.TrimSpace(input.Conversation.Model); value != "" {
			return value
		}
	}
	return strings.TrimSpace(input.SendInput.PlatformModelName)
}

func (s *Service) finishSuccessfulMessageGeneration(ctx context.Context, input persistMessageGenerationInput) error {
	if err := s.persistMessageToolCalls(ctx, persistMessageToolCallsInput{
		SendInput:             input.SendInput,
		AssistantMessageID:    input.AssistantMessage.ID,
		RunID:                 input.AssistantMessage.RunID,
		Rows:                  input.ToolCallRows,
		PersistedToolCallKeys: input.PersistedToolCallKeys,
	}); err != nil {
		return err
	}

	// 非默认分支不代表会话主链，不能覆盖后续默认消息使用的 Responses 状态。
	if normalizeBranchReason(input.SendInput.BranchReason) == "default" {
		s.updateStatefulResponseAsync(ctx, input.SendInput.ConversationID, input.ResponseID, input.StatefulPromptFingerprint)
	}
	if input.SkipEmbed {
		return nil
	}
	if input.ReuseUserMessage {
		s.embedMessagePairAsync(ctx, input.SendInput, nil, input.AssistantMessage)
	} else {
		s.embedMessagePairAsync(ctx, input.SendInput, input.UserMessage, input.AssistantMessage)
	}

	return nil
}

// persistInterruptedMessageGeneration 在模型调用已经产生可见内容或工具轨迹后失败时，保留本轮 assistant 消息。
// 显式取消由取消流程单独处理，避免把用户主动停止误标为异常中断。
// 取消/中断/上游错误产生的部分输出在持久化后
// 仍受审核屏障约束。
func (s *Service) persistInterruptedMessageGeneration(ctx context.Context, input persistInterruptedMessageGenerationInput) *SendMessageResult {
	if !shouldPersistInterruptedMessageGeneration(input) {
		return nil
	}
	persistCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	metrics := resolveInterruptedMessageGenerationMetrics(input)

	if input.ReuseUserMessage {
		input.AssistantMessage.InputTokens = metrics.InputTokens
		input.AssistantMessage.CacheReadTokens = metrics.CacheReadTokens
		input.AssistantMessage.CacheWriteTokens = metrics.CacheWriteTokens
	} else {
		if err := s.repo.UpdateMessageUsage(
			persistCtx,
			input.UserMessage.ID,
			repository.MessageUsageUpdate{
				InputTokens:      metrics.InputTokens,
				CacheReadTokens:  metrics.CacheReadTokens,
				CacheWriteTokens: metrics.CacheWriteTokens,
			},
		); err != nil {
			s.logger.Warn("persist_interrupted_user_usage_failed",
				zap.String("trace_id", traceid.FromContext(ctx)),
				zap.Uint("message_id", input.UserMessage.ID),
				zap.Error(err),
			)
		}
		if err := s.repo.UpdateMessageState(persistCtx, input.UserMessage.ID, "success", "", ""); err != nil {
			s.logger.Warn("persist_interrupted_user_state_failed",
				zap.String("trace_id", traceid.FromContext(ctx)),
				zap.Uint("message_id", input.UserMessage.ID),
				zap.Error(err),
			)
		}
	}
	if err := s.repo.UpdateAssistantMessageCompletion(
		persistCtx,
		input.AssistantMessage.ID,
		repository.AssistantMessageCompletionUpdate{
			Content:          input.AssistantText,
			ReasoningContent: strings.TrimSpace(input.AssistantReasoningText),
			KnowledgeSources: input.AssistantMessage.KnowledgeSources,
			InputTokens:      interruptedCompletionInputTokens(input, metrics),
			OutputTokens:     metrics.OutputTokens,
			CacheReadTokens:  interruptedCompletionCacheReadTokens(input, metrics),
			CacheWriteTokens: interruptedCompletionCacheWriteTokens(input, metrics),
			ReasoningTokens:  metrics.ReasoningTokens,
			LatencyMS:        metrics.LatencyMS,
			ReasoningEffort:  input.AssistantMessage.ReasoningEffort,
			Status:           retainedGenerationStatus(input.Error),
			ErrorCode:        metrics.ErrorCode,
			ErrorMessage:     metrics.ErrorMessage,
		},
	); err != nil {
		s.logger.Error("persist_interrupted_assistant_completion_failed",
			zap.String("trace_id", traceid.FromContext(ctx)),
			zap.Uint("message_id", input.AssistantMessage.ID),
			zap.Error(err),
		)
		return nil
	}
	applyInterruptedMessageGenerationState(input, metrics)

	if err := s.persistMessageToolCalls(persistCtx, persistMessageToolCallsInput{
		SendInput:             input.SendInput,
		AssistantMessageID:    input.AssistantMessage.ID,
		RunID:                 input.AssistantMessage.RunID,
		Rows:                  input.ToolCallRows,
		PersistedToolCallKeys: input.PersistedToolCallKeys,
	}); err != nil {
		s.logger.Warn("persist_interrupted_tool_calls_failed",
			zap.String("trace_id", traceid.FromContext(ctx)),
			zap.Uint("message_id", input.AssistantMessage.ID),
			zap.Error(err),
		)
	}
	if input.TraceRecorder != nil {
		input.TraceRecorder.failWithContext(persistCtx, input.Error)
		input.TraceRecorder.attachToMessage(input.AssistantMessage)
	}

	return buildInterruptedSendMessageResult(input, metrics)
}

// shouldPersistInterruptedMessageGeneration 只在已有可计费用量、可展示内容或可追踪工具结果时保留中断消息。
func shouldPersistInterruptedMessageGeneration(input persistInterruptedMessageGenerationInput) bool {
	if input.Error == nil || input.UserMessage == nil || input.AssistantMessage == nil {
		return false
	}
	hasRetainedToolTrace := len(input.ToolCallRows) > 0 || len(input.ServerSideToolUsage) > 0 || len(input.MCPToolUsage) > 0
	hasObservedUsage := input.Usage.HasObservedInput() || input.Usage.HasObservedOutput()
	hasEstimatedCanceledInput := errors.Is(input.Error, ErrMessageGenerationCanceled) &&
		input.UpstreamCallStarted &&
		input.EstimatedInputTokens > 0
	return strings.TrimSpace(input.AssistantText) != "" ||
		strings.TrimSpace(input.AssistantReasoningText) != "" ||
		hasRetainedToolTrace ||
		hasObservedUsage ||
		hasEstimatedCanceledInput
}

// resolveInterruptedMessageGenerationMetrics 统一处理中断消息的真实 usage 与估算兜底。
// 从后台 Responses 找回的用量是权威值，输出侧不再叠加任何预估。
func resolveInterruptedMessageGenerationMetrics(input persistInterruptedMessageGenerationInput) interruptedMessageGenerationMetrics {
	inputTokens := resolveObservedOrHigherEstimatedTokens(input.Usage.InputTokens, input.EstimatedInputTokens)
	outputTokens := input.Usage.OutputTokens
	reasoningTokens := input.Usage.ReasoningTokens
	if !input.UsageRecovered {
		outputTokens = resolveObservedOrHigherEstimatedTokens(input.Usage.OutputTokens, input.EstimatedOutputTokens)
		reasoningTokens = resolveObservedOrHigherEstimatedTokens(input.Usage.ReasoningTokens, input.EstimatedReasoningTokens)
	}
	latencyMS := input.AssistantLatency
	if latencyMS < 0 {
		latencyMS = time.Since(input.StartedAt).Milliseconds()
	}
	if latencyMS < 0 {
		latencyMS = 0
	}
	return interruptedMessageGenerationMetrics{
		InputTokens:      inputTokens,
		OutputTokens:     outputTokens,
		LatencyMS:        latencyMS,
		ErrorCode:        classifyRunErrorCode(input.Error),
		ErrorMessage:     textutil.TruncateTrimmed(messageErrorSummary(input.Error), 255),
		CacheReadTokens:  input.Usage.CacheReadTokens,
		CacheWriteTokens: input.Usage.CacheWriteTokens,
		ReasoningTokens:  reasoningTokens,
	}
}

func interruptedUsageSource(input persistInterruptedMessageGenerationInput, metrics interruptedMessageGenerationMetrics) string {
	hasObserved := input.Usage != (llm.Usage{})
	hasEstimated := metrics.InputTokens > input.Usage.InputTokens ||
		metrics.OutputTokens > input.Usage.OutputTokens ||
		metrics.ReasoningTokens > input.Usage.ReasoningTokens
	if input.UsageRecovered {
		if hasEstimated {
			return interruptedUsageSourceMixed
		}
		return interruptedUsageSourceRecovered
	}
	switch {
	case hasObserved && hasEstimated:
		return interruptedUsageSourceMixed
	case hasObserved:
		return interruptedUsageSourceObserved
	default:
		return interruptedUsageSourceEstimated
	}
}

func interruptedCompletionInputTokens(input persistInterruptedMessageGenerationInput, metrics interruptedMessageGenerationMetrics) int64 {
	if input.ReuseUserMessage {
		return metrics.InputTokens
	}
	return 0
}

func interruptedCompletionCacheReadTokens(input persistInterruptedMessageGenerationInput, metrics interruptedMessageGenerationMetrics) int64 {
	if input.ReuseUserMessage {
		return metrics.CacheReadTokens
	}
	return 0
}

func interruptedCompletionCacheWriteTokens(input persistInterruptedMessageGenerationInput, metrics interruptedMessageGenerationMetrics) int64 {
	if input.ReuseUserMessage {
		return metrics.CacheWriteTokens
	}
	return 0
}

// applyInterruptedMessageGenerationState 同步内存消息对象，保证后续响应、run 记录和持久化状态一致。
func applyInterruptedMessageGenerationState(input persistInterruptedMessageGenerationInput, metrics interruptedMessageGenerationMetrics) {
	if !input.ReuseUserMessage {
		input.UserMessage.Status = "success"
		input.UserMessage.ErrorCode = ""
		input.UserMessage.ErrorMessage = ""
		input.UserMessage.InputTokens = metrics.InputTokens
		input.UserMessage.CacheReadTokens = metrics.CacheReadTokens
		input.UserMessage.CacheWriteTokens = metrics.CacheWriteTokens
		input.UserMessage.TokenUsage = metrics.InputTokens + metrics.CacheReadTokens + metrics.CacheWriteTokens
	}

	input.AssistantMessage.Content = input.AssistantText
	input.AssistantMessage.ReasoningContent = strings.TrimSpace(input.AssistantReasoningText)
	if input.ReuseUserMessage {
		input.AssistantMessage.InputTokens = metrics.InputTokens
		input.AssistantMessage.CacheReadTokens = metrics.CacheReadTokens
		input.AssistantMessage.CacheWriteTokens = metrics.CacheWriteTokens
	}
	input.AssistantMessage.TokenUsage = metrics.OutputTokens + metrics.ReasoningTokens
	if input.ReuseUserMessage {
		input.AssistantMessage.TokenUsage += metrics.InputTokens + metrics.CacheReadTokens + metrics.CacheWriteTokens
	}
	input.AssistantMessage.OutputTokens = metrics.OutputTokens
	input.AssistantMessage.ReasoningTokens = metrics.ReasoningTokens
	input.AssistantMessage.LatencyMS = metrics.LatencyMS
	input.AssistantMessage.Status = retainedGenerationStatus(input.Error)
	input.AssistantMessage.ErrorCode = metrics.ErrorCode
	input.AssistantMessage.ErrorMessage = metrics.ErrorMessage
}

func retainedGenerationStatus(err error) string {
	if errors.Is(err, ErrMessageGenerationCanceled) {
		return "canceled"
	}
	return "interrupted"
}

// buildInterruptedSendMessageResult 构造中断回复响应，供 handler 继续走计费和前端展示链路。
func buildInterruptedSendMessageResult(input persistInterruptedMessageGenerationInput, metrics interruptedMessageGenerationMetrics) *SendMessageResult {
	result := &SendMessageResult{
		UserMessage:         *input.UserMessage,
		AssistantMessage:    *input.AssistantMessage,
		Billable:            true,
		EffectiveOptions:    input.EffectiveOptions,
		UsageSpeed:          input.Usage.Speed,
		UsageServiceTier:    input.Usage.ServiceTier,
		UsageSource:         interruptedUsageSource(input, metrics),
		RawUsageJSON:        input.Usage.RawUsageJSON,
		CacheWrite5mTokens:  input.Usage.CacheWrite5mTokens,
		CacheWrite1hTokens:  input.Usage.CacheWrite1hTokens,
		ServerSideToolUsage: input.ServerSideToolUsage,
		MCPToolUsage:        input.MCPToolUsage,
		LLMCallCount:        input.LLMCallCount,
		LatencyMS:           metrics.LatencyMS,
		StartedAt:           input.StartedAt,
	}
	if input.Route != nil {
		result.UpstreamID = input.Route.UpstreamID
		result.UpstreamName = input.Route.UpstreamName
		result.PlatformModelName = input.Route.PlatformModelName
		result.RoutedBindingCode = input.Route.BindingCode
		result.UpstreamModelName = input.Route.UpstreamModel
		result.UpstreamProtocol = input.Route.Protocol
	}
	return result
}

// persistMessageToolCalls 持久化工具调用并写入上下文 artifact，成功和中断路径共用同一套归属规则。
func (s *Service) persistMessageToolCalls(ctx context.Context, input persistMessageToolCallsInput) error {
	rows := normalizeMessageToolCallRows(input)
	if len(rows) == 0 {
		return nil
	}
	unpersisted := make([]model.ToolCall, 0, len(rows))
	for _, row := range rows {
		if _, ok := input.PersistedToolCallKeys[toolCallPersistenceKey(row)]; !ok {
			unpersisted = append(unpersisted, row)
		}
	}
	if len(unpersisted) > 0 {
		if err := s.repo.CreateConversationToolCalls(ctx, unpersisted); err != nil {
			return err
		}
	}
	s.persistToolContextArtifacts(ctx, toolContextArtifactInput{
		ConversationID: input.SendInput.ConversationID,
		UserID:         input.SendInput.UserID,
		MessageID:      input.AssistantMessageID,
		RunID:          input.RunID,
		Rows:           rows,
	})
	return nil
}

// normalizeMessageToolCallRows 补齐工具调用归属字段，避免不同路径写入的 trace 缺少 message/run 关联。
func normalizeMessageToolCallRows(input persistMessageToolCallsInput) []model.ToolCall {
	if len(input.Rows) == 0 {
		return nil
	}
	rows := append([]model.ToolCall(nil), input.Rows...)
	for i := range rows {
		if rows[i].ConversationID == 0 {
			rows[i].ConversationID = input.SendInput.ConversationID
		}
		if rows[i].UserID == 0 {
			rows[i].UserID = input.SendInput.UserID
		}
		if rows[i].MessageID == 0 {
			rows[i].MessageID = input.AssistantMessageID
		}
		if strings.TrimSpace(rows[i].RunID) == "" {
			rows[i].RunID = input.RunID
		}
	}
	return rows
}

func (s *Service) updateStatefulResponseAsync(ctx context.Context, conversationID uint, responseID string, promptFingerprint string) {
	respID := strings.TrimSpace(responseID)
	if respID == "" {
		return
	}
	fingerprint := strings.TrimSpace(promptFingerprint)
	if fingerprint == "" {
		return
	}
	background.Go(s.logger, "stateful_response_update", func() {
		bgCtx, cancel := background.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = s.repo.UpdateConversationStatefulResponse(bgCtx, conversationID, respID, fingerprint)
	})
}

func (s *Service) embedMessagePairAsync(ctx context.Context, input SendMessageInput, userMessage *model.Message, assistantMessage *model.Message) {
	cfg := s.cfg.Snapshot()
	if !cfg.EmbeddingEnabled || !cfg.MessageEmbeddingEnabled {
		return
	}
	background.Go(s.logger, "message_pair_embedding", func() {
		asyncCtx, cancel := background.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		s.embedMessagePair(asyncCtx, input.ConversationID, input.UserID, userMessage, assistantMessage)
	})
}
