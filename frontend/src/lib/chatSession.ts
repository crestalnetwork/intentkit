import type { QueryKey } from "@tanstack/react-query";

import type { StreamSnapshot } from "@/lib/chatStreamStore";
import {
  apiMessageToUIMessage,
  foldToolResultMessage,
  type ChatMessage,
  type ChatMessagesResponse,
  type ChatThread,
  type UIMessage,
} from "@/types/chat";

// Chat endpoints of one conversation partner (an agent or the lead), bound
// to it by the factories next to chatApi/leadApi.
export interface ChatSessionApi {
  // Query key of the thread list, shared by every page showing it.
  threadsKey: QueryKey;
  listChats: () => Promise<ChatThread[]>;
  listMessages: (chatId: string) => Promise<ChatMessagesResponse>;
  createChat: (firstMessage: string) => Promise<ChatThread>;
  sendMessageStream: (
    chatId: string,
    message: string,
    signal: AbortSignal,
  ) => AsyncGenerator<ChatMessage>;
  cancelGeneration: (chatId: string) => Promise<unknown>;
  updateChatSummary: (chatId: string, summary: string) => Promise<unknown>;
  deleteChat: (chatId: string) => Promise<unknown>;
}

// A chat page's thread selection: a thread, or a fresh conversation.
export type ChatUrlTarget = { threadId: string } | { isNew: true };

// URL of the chat page at `basePath` showing `target`; a null thread is the
// bare page, which opens the latest thread itself.
export function chatThreadPath(
  basePath: string,
  target: ChatUrlTarget | { threadId: null | undefined },
): string {
  if ("isNew" in target) return `${basePath}?new=true`;
  if (!target.threadId) return basePath;
  return `${basePath}?${new URLSearchParams({ thread: target.threadId }).toString()}`;
}

// A bare chat URL reopens the latest thread unless it has been idle this long.
export const STALE_THREAD_MS = 3 * 24 * 60 * 60 * 1000;

export function latestThread(threads: ChatThread[]): ChatThread | undefined {
  let latest: ChatThread | undefined;
  for (const thread of threads) {
    if (!latest || Date.parse(thread.updated_at) > Date.parse(latest.updated_at)) {
      latest = thread;
    }
  }
  return latest;
}

// Thread a bare chat URL opens, or null for a fresh one.
export function pickInitialThread(
  threads: ChatThread[],
  now = Date.now(),
): string | null {
  const latest = latestThread(threads);
  if (!latest || now - Date.parse(latest.updated_at) > STALE_THREAD_MS) {
    return null;
  }
  return latest.id;
}

// Appends the notice of a stopped generation unless it is shown already. It
// is UI-only (never persisted), so its id derives from the thread.
export function withCancelNotice(
  messages: UIMessage[],
  threadId: string,
): UIMessage[] {
  const id = `system-cancelled-${threadId}`;
  if (messages.some((m) => m.id === id)) return messages;
  return [
    ...messages,
    {
      id,
      role: "system",
      content: "User cancelled the conversation",
      timestamp: new Date(),
    },
  ];
}

// Applies stream frames in order: a finished tool call folds its result into
// the pending frame that announced it, and a frame whose id is already shown
// (a streaming delta) replaces it in place.
export function applyStreamMessages(
  current: UIMessage[],
  frames: ChatMessage[],
  { skipPending = false } = {},
): UIMessage[] {
  let next = [...current];
  for (const frame of frames) {
    const uiMsg = apiMessageToUIMessage(frame);
    next = foldToolResultMessage(next, uiMsg);
    if (skipPending && uiMsg.pending) continue;
    // Deltas and appends land at the tail, so search from there.
    const idx = next.findLastIndex((m) => m.id === uiMsg.id);
    if (idx < 0) next.push(uiMsg);
    else next[idx] = uiMsg;
  }
  return next;
}

// Removes the calls of pending frames that a finished tool message in the
// list resolved, dropping frames left without calls.
function foldResolvedCalls(messages: UIMessage[]): UIMessage[] {
  if (!messages.some((m) => m.pending)) return messages;
  const resolved = new Set<string>();
  for (const m of messages) {
    if (m.authorType !== "tool" || m.pending) continue;
    for (const call of m.toolCalls ?? []) if (call.id) resolved.add(call.id);
  }
  if (resolved.size === 0) return messages;
  return messages
    .map((m) =>
      m.pending
        ? {
            ...m,
            toolCalls: (m.toolCalls ?? []).filter(
              (c) => !c.id || !resolved.has(c.id),
            ),
          }
        : m,
    )
    .filter((m) => !m.pending || (m.toolCalls?.length ?? 0) > 0);
}

// Thread history from the API with the background stream's current state on
// top: the DB can lag the stream by a tick, and a generation still running
// after a navigation exists only in the stream.
export function mergeHistory(
  history: UIMessage[],
  snapshot: StreamSnapshot | null,
  threadId: string,
): UIMessage[] {
  if (!snapshot) return history;
  // Pending frames from a finished stream are stale.
  const merged = applyStreamMessages(history, snapshot.messages, {
    skipPending: snapshot.status !== "active",
  });
  // A result can already be in the DB while the snapshot still holds its
  // pending frame (SSE event in flight); no orphan spinner may survive.
  const folded = foldResolvedCalls(merged);
  return snapshot.status === "cancelled"
    ? withCancelNotice(folded, threadId)
    : folded;
}
