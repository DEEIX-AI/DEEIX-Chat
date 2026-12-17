import { MODERATION_BLOCKED_BILLED_REASON, parseBillingSnapshot } from "@/features/chat/model/billing-snapshot";
import type { ChatAreaMessage, ChatMessageProcessTrace, MessageAttachment } from "@/features/chat/types/messages";
import type { MessageDTO, MessageProcessTraceDTO, UpstreamDebugInfo } from "@/shared/api/conversation-types";
import { normalizeMessageReasoningEffort } from "@/features/chat/model/chat-reasoning-effort";
import { isUIBlockState } from "@/shared/components/markdown/ui-blocks/ui-block-state";
import { isRecord, parseJSON } from "@/shared/lib/type-guards";

function parseAttachmentDurationSeconds(value: unknown): number | undefined {
  const parsed = Number(value);
  if (!Number.isFinite(parsed) || parsed <= 0) {
    return undefined;
  }
  return Math.ceil(parsed);
}

export function parseAttachments(raw: string): MessageAttachment[] {
  if (!raw) return [];
  try {
    const parsed: unknown = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    return parsed
      .filter(isRecord)
      .map((item) => ({
        fileID: String(item.file_id ?? ""),
        fileName: String(item.file_name ?? ""),
        mimeType: String(item.mime_type ?? ""),
        detectedMime: String(item.detected_mime ?? ""),
        fileCategory: String(item.file_category ?? ""),
        sizeBytes: Number(item.file_size ?? 0),
        durationSeconds: parseAttachmentDurationSeconds(item.duration_seconds),
        kind: item.kind === "image" ? ("image" as const) : ("file" as const),
        processingStatus: String(item.processing_status ?? ""),
        processingReady: Boolean(item.processing_ready),
        processingErrorCode: String(item.processing_error_code ?? ""),
        processingErrorMessage: String(item.processing_error_message ?? ""),
      }))
      .filter((item) => item.fileID && item.fileName);
  } catch {
    return [];
  }
}

export function mapProcessTrace(trace: MessageProcessTraceDTO | null | undefined): ChatMessageProcessTrace | undefined {
  if (!trace?.enabled) {
    return undefined;
  }
  const mapBlock = (block: typeof trace.process) =>
    block
      ? {
          title: block.title,
          summary: block.summary,
          contentMarkdown: block.contentMarkdown,
          status: block.status,
          stage: block.stage,
          roundID: block.roundID,
          parentEventID: block.parentEventID,
          startedAt: block.startedAt,
          updatedAt: block.updatedAt,
          payloadJson: block.payloadJSON,
        }
      : undefined;
  const promptTrace = trace.promptTrace
    ? {
        mode: trace.promptTrace.mode,
        promptFingerprint: trace.promptTrace.promptFingerprint,
        statefulUsed: trace.promptTrace.statefulUsed,
        statefulDisabledReason: trace.promptTrace.statefulDisabledReason,
        totalTokenEstimate: trace.promptTrace.totalTokenEstimate,
        sentTokenEstimate: trace.promptTrace.sentTokenEstimate,
        fullMessageCount: trace.promptTrace.fullMessageCount,
        sentMessageCount: trace.promptTrace.sentMessageCount,
        statefulSavedMessages: trace.promptTrace.statefulSavedMessages,
        statefulSavedTokens: trace.promptTrace.statefulSavedTokens,
        blocks: trace.promptTrace.blocks?.map((block) => ({
          kind: block.kind,
          title: block.title,
          tokenEstimate: block.tokenEstimate,
          cacheable: block.cacheable,
          sourceCount: block.sourceCount,
          sourceRefs: block.sourceRefs?.map((ref) => ({
            sourceType: ref.sourceType,
            sourceID: ref.sourceID,
            title: ref.title,
            artifactID: ref.artifactID,
          })),
        })) ?? [],
      }
    : undefined;
  return {
    enabled: true,
    status: trace.status,
    process: mapBlock(trace.process),
    tools: mapBlock(trace.tools),
    upstreamThink: mapBlock(trace.upstreamThink),
    promptTrace,
    events: trace.events?.map((event) => ({
      eventID: event.eventID,
      eventType: event.eventType,
      phase: event.phase,
      stage: event.stage,
      roundID: event.roundID,
      parentEventID: event.parentEventID,
      title: event.title,
      summary: event.summary,
      contentMarkdown: event.contentMarkdown,
      status: event.status,
      seq: event.seq,
      startedAt: event.startedAt,
      endedAt: event.endedAt,
      updatedAt: event.updatedAt,
      payloadJson: event.payloadJSON,
    })),
    detailOmitted: trace.detailOmitted || undefined,
  };
}

function isUpstreamDebugInfo(value: unknown): value is UpstreamDebugInfo {
  return isRecord(value) && (isRecord(value.request) || isRecord(value.response));
}

function parseUpstreamDebugInfo(value: unknown): UpstreamDebugInfo | undefined {
  return isUpstreamDebugInfo(value) ? value : undefined;
}

function parseUpstreamDebugPayload(payloadJSON: string | undefined): UpstreamDebugInfo | undefined {
  if (!payloadJSON) {
    return undefined;
  }
  const parsed = parseJSON(payloadJSON.trim());
  return isRecord(parsed) ? parseUpstreamDebugInfo(parsed.upstream_debug) : undefined;
}

function upstreamDebugScore(value: UpstreamDebugInfo): number {
  let score = 0;
  if (value.request?.body?.trim()) score += 8;
  if (value.response?.body?.trim()) score += 4;
  if (value.request?.headers && Object.keys(value.request.headers).length > 0) score += 2;
  if (value.response?.headers && Object.keys(value.response.headers).length > 0) score += 1;
  return score;
}

function extractInlineAlertDetails(item: MessageDTO): UpstreamDebugInfo | undefined {
  const trace = item.processTrace;
  const payloads = [
    trace?.process?.payloadJSON,
    trace?.tools?.payloadJSON,
    trace?.upstreamThink?.payloadJSON,
    ...(trace?.events?.map((event) => event.payloadJSON) ?? []),
  ];
  return payloads.reduce<UpstreamDebugInfo | undefined>((best, payloadJSON) => {
    const current = parseUpstreamDebugPayload(payloadJSON);
    if (!current) {
      return best;
    }
    if (!best || upstreamDebugScore(current) > upstreamDebugScore(best)) {
      return current;
    }
    return best;
  }, undefined);
}

const ROOT_BRANCH_KEY = "__root__";

type MessageLabels = {
  generationInterrupted: string;
  streamInterrupted?: string;
  imageRunning?: string;
  moderationBlocked?: string;
  moderationBlockedDescription?: string;
  moderationEventID?: (eventID: string) => string;
  moderationCategories?: (categories: string[]) => string;
  /** Notice that upstream usage incurred before a block is still billed; appended to the block notice when the ledger snapshot has `billed_reason`. */
  moderationBilled?: string;
  resolveErrorMessage?: (errorCode: string, fallback: string, details?: UpstreamDebugInfo) => string;
};

function resolveAssistantErrorMessage(item: MessageDTO, labels: MessageLabels, details?: UpstreamDebugInfo): string {
  const fallback = item.errorMessage.trim();
  if (item.errorCode === "stream_interrupted" || item.errorCode === "conversation_run.stream_interrupted") {
    return labels.streamInterrupted || fallback;
  }
  const errorCode = item.errorCode.trim();
  if (errorCode && labels.resolveErrorMessage) {
    return labels.resolveErrorMessage(errorCode, fallback, details);
  }
  return fallback;
}

export function mapServerMessage(
  item: MessageDTO,
  labels: MessageLabels = {
    generationInterrupted: "Generation interrupted",
  },
  options: {
    liveRunIDs?: ReadonlySet<string>;
    liveActivityLabels?: ReadonlyMap<string, string>;
  } = {},
): ChatAreaMessage {
  const publicID = item.publicID.trim();
  const runID = item.runID?.trim() || "";
  const role = item.role === "assistant" ? "assistant" : item.role === "system" ? "system" : "user";
  const msg: ChatAreaMessage = {
    key: chatMessageKey(role, `server-${publicID}`, runID),
    publicID,
    parentPublicID: item.parentPublicID?.trim() || null,
    sourcePublicID: item.sourcePublicID?.trim() || null,
    role,
    contentType: item.contentType,
    content: item.content,
    branchReason: item.branchReason || "default",
    status: item.status || "success",
    errorCode: item.errorCode || undefined,
    runID: runID || undefined,
    platformModelName: item.platformModelName?.trim() || undefined,
    serverMessageID: item.id,
    createdAt: item.createdAt,
    updatedAt: item.updatedAt,
    editedAt: item.editedAt ?? null,
    myFeedback: item.myFeedback || null,
    thumbsUpCount: item.thumbsUpCount ?? 0,
    thumbsDownCount: item.thumbsDownCount ?? 0,
  };
  const parsedAttachments = parseAttachments(item.attachments);
  if (parsedAttachments.length > 0) {
    msg.attachments = parsedAttachments;
  }
  if (item.role === "user") {
    msg.inputTokens = item.inputTokens ?? 0;
    msg.cacheReadTokens = item.cacheReadTokens ?? 0;
    msg.cacheWriteTokens = item.cacheWriteTokens ?? 0;
  }
  if (item.role === "assistant") {
    // Only the keys the user changed are sent back; unknown shapes are dropped so
    // a malformed payload never reaches a block.
    const uiState = isUIBlockState(item.uiState) ? item.uiState : undefined;
    if (uiState && Object.keys(uiState).length > 0) {
      msg.uiState = uiState;
    }
    msg.inputTokens = item.inputTokens ?? 0;
    msg.outputTokens = item.outputTokens ?? 0;
    msg.cacheReadTokens = item.cacheReadTokens ?? 0;
    msg.cacheWriteTokens = item.cacheWriteTokens ?? 0;
    msg.reasoningTokens = item.reasoningTokens ?? 0;
    msg.reasoningEffort = normalizeMessageReasoningEffort(item.reasoningEffort);
    msg.latencyMS = item.latencyMS ?? 0;
    msg.billingCost = item.billingCost;
    msg.knowledgeSources = item.knowledgeSources?.map((source) => ({
      file_name: source.fileName,
      file_id: source.fileID,
      chunk_index: source.chunkIndex,
      score: source.score,
      preview: source.preview,
      modality: source.modality === "image" ? "image" : "text",
    }));
    msg.processTrace = mapProcessTrace(item.processTrace);
    const status = item.status.trim().toLowerCase();
    const moderationBlocked = status === "blocked" || item.errorCode === "content_moderation.blocked";
    if (moderationBlocked) {
      const eventID = item.moderation?.eventID?.trim() || "";
      const categories = item.moderation?.categories?.filter(Boolean) ?? [];
      const billedAfterBlock =
        parseBillingSnapshot(item.billingCost?.pricingSnapshotJSON).billed_reason === MODERATION_BLOCKED_BILLED_REASON;
      msg.inlineAlert = {
        title: labels.moderationBlocked || "Content blocked",
        message: [
          labels.moderationBlockedDescription ||
            item.errorMessage?.trim() ||
            "This response was withdrawn after a safety check.",
          eventID && labels.moderationEventID ? labels.moderationEventID(eventID) : "",
          categories.length > 0 && labels.moderationCategories
            ? labels.moderationCategories(categories)
            : "",
          billedAfterBlock ? labels.moderationBilled || "" : "",
        ]
          .filter(Boolean)
          .join("\n"),
      };
    } else if ((status === "error" || status === "interrupted") && item.errorMessage?.trim()) {
      const details = extractInlineAlertDetails(item);
      msg.inlineAlert = {
        title: labels.generationInterrupted,
        message: resolveAssistantErrorMessage(item, labels, details),
        // The server sets errorRequestID only for failed assistant messages; it survives reloads.
        errorId: item.errorRequestID?.trim() || undefined,
        details,
      };
    }
    if (item.status === "pending") {
      const liveRunID = item.runID?.trim() || "";
      const live = Boolean(liveRunID && options.liveRunIDs?.has(liveRunID));
      msg.isPending = live;
      msg.isStreaming = live;
      msg.activityLabel = live
        ? options.liveActivityLabels?.get(liveRunID) ||
          (item.contentType === "image" ? labels.imageRunning : undefined)
        : undefined;
    }
  }
  return msg;
}

export function chatMessageKey(
  role: ChatAreaMessage["role"],
  fallbackKey: string,
  runID?: string | null,
) {
  const normalizedRunID = runID?.trim() || "";
  return normalizedRunID && role !== "system"
    ? `${role}-run-${normalizedRunID}`
    : fallbackKey;
}

export function toBranchKey(publicID?: string | null): string {
  return publicID?.trim() || ROOT_BRANCH_KEY;
}

export function buildChildrenIndex(messages: ChatAreaMessage[]) {
  const children = new Map<string, ChatAreaMessage[]>();
  for (const item of messages) {
    const parentKey = toBranchKey(item.parentPublicID);
    const siblings = children.get(parentKey) ?? [];
    siblings.push(item);
    children.set(parentKey, siblings);
  }
  return children;
}

export function reconcileBranchSelections(messages: ChatAreaMessage[], previous: Record<string, string>) {
  const next: Record<string, string> = {};
  const children = buildChildrenIndex(messages);
  const messagesByPublicID = new Map<string, ChatAreaMessage>();
  let latestPublicID = "";

  for (const item of messages) {
    const publicID = item.publicID.trim();
    if (publicID) {
      messagesByPublicID.set(publicID, item);
      latestPublicID = publicID;
    }
  }

  const visited = new Set<string>();
  let current = latestPublicID ? messagesByPublicID.get(latestPublicID) ?? null : null;

  while (current) {
    const publicID = current.publicID.trim();
    if (!publicID || visited.has(publicID)) {
      break;
    }
    visited.add(publicID);
    next[toBranchKey(current.parentPublicID)] = publicID;

    const parentPublicID = current.parentPublicID?.trim() || "";
    current = parentPublicID ? messagesByPublicID.get(parentPublicID) ?? null : null;
  }

  for (const [parentKey, siblings] of children.entries()) {
    const existing = previous[parentKey];
    if (existing && siblings.some((item) => item.publicID === existing)) {
      next[parentKey] = existing;
      continue;
    }
    if (next[parentKey]) {
      continue;
    }
    const latest = siblings[siblings.length - 1];
    if (latest) {
      next[parentKey] = latest.publicID;
    }
  }
  return next;
}

export function buildVisibleMessages(
  messages: ChatAreaMessage[],
  selections: Record<string, string>,
): ChatAreaMessage[] {
  const children = buildChildrenIndex(messages);
  const reconciledSelections = reconcileBranchSelections(messages, selections);
  let visible: ChatAreaMessage[] = [];
  const visited = new Set<string>();
  let parentKey = ROOT_BRANCH_KEY;

  while (true) {
    const siblings = children.get(parentKey);
    if (!siblings || siblings.length === 0) {
      break;
    }

    const selectedPublicID = reconciledSelections[parentKey] || siblings[siblings.length - 1]?.publicID;
    const selected = siblings.find((item) => item.publicID === selectedPublicID) ?? siblings[siblings.length - 1];
    if (!selected || visited.has(selected.publicID)) {
      break;
    }

    visited.add(selected.publicID);
    visible.push(selected);
    parentKey = selected.publicID;
  }

  if (visible.length === 0 && messages.length > 0) {
    visible = buildTailVisibleMessages(messages);
  }

  const withBranchNavigators = visible.map((item) => {
    if (item.role !== "user" && item.role !== "assistant") {
      return item;
    }
    const siblings = children.get(toBranchKey(item.parentPublicID)) ?? [];
    if (siblings.length <= 1) {
      return item;
    }
    const currentIndex = siblings.findIndex((candidate) => candidate.publicID === item.publicID);
    if (currentIndex < 0) {
      return item;
    }
    return {
      ...item,
      branchNavigator: {
        parentPublicID: item.parentPublicID,
        index: currentIndex + 1,
        total: siblings.length,
        canPrevious: currentIndex > 0,
        canNext: currentIndex < siblings.length - 1,
      },
    };
  });

  return withBranchNavigators.map((item, index) => {
    if (item.role !== "assistant") {
      return item;
    }
    // Assistant-only retries reuse the original user message, but own the
    // prompt-side usage for their generation. A zero value is authoritative
    // and must not fall back to the reused user's first-run usage.
    if (item.branchReason === "retry" && item.sourcePublicID?.trim()) {
      return item;
    }
    const previous = index > 0 ? withBranchNavigators[index - 1] : null;
    if (previous?.role !== "user") {
      return item;
    }
    return {
      ...item,
      inputTokens: item.inputTokens && item.inputTokens > 0 ? item.inputTokens : previous.inputTokens,
      cacheReadTokens: item.cacheReadTokens && item.cacheReadTokens > 0 ? item.cacheReadTokens : previous.cacheReadTokens,
      cacheWriteTokens: item.cacheWriteTokens && item.cacheWriteTokens > 0 ? item.cacheWriteTokens : previous.cacheWriteTokens,
    };
  });
}

function buildTailVisibleMessages(messages: ChatAreaMessage[]): ChatAreaMessage[] {
  const byPublicID = new Map(messages.map((item) => [item.publicID, item]));
  const visible: ChatAreaMessage[] = [];
  const visited = new Set<string>();
  let current = messages.at(-1) ?? null;

  while (current && !visited.has(current.publicID)) {
    visited.add(current.publicID);
    visible.push(current);
    const parentPublicID = current.parentPublicID?.trim() || "";
    current = parentPublicID ? byPublicID.get(parentPublicID) ?? null : null;
  }

  return visible.reverse();
}
