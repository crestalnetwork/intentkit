"use client";

import { useCallback, useEffect, useRef, useState } from "react";

import type { ChatUrl } from "@/hooks/useChatUrl";
import { useChatThreads } from "@/hooks/useChatThreads";
import { useStickToBottom } from "@/hooks/useStickToBottom";
import {
  applyStreamMessages,
  latestThread,
  mergeHistory,
  pickInitialThread,
  withCancelNotice,
  type ChatSessionApi,
} from "@/lib/chatSession";
import {
  cancelChatStream,
  getChatStreamSnapshot,
  startChatStream,
  subscribeToChatStream,
  type StreamStatus,
} from "@/lib/chatStreamStore";
import {
  apiMessageToUIMessage,
  dropPendingMessages,
  type UIMessage,
} from "@/types/chat";

interface ChatSessionOptions {
  // Null until the conversation partner is known; nothing loads before.
  // Keep it stable (useMemo).
  api: ChatSessionApi | null;
  url: ChatUrl;
  // False holds a bare URL as is instead of opening a thread, e.g. while the
  // page decides to redirect elsewhere.
  autoSelect?: boolean;
}

// Thread list, messages, composer draft and streaming of a chat page. The
// URL is the source of truth for the selected thread; generations run in the
// module-level chatStreamStore, so they survive navigating away and back.
export function useChatSession({
  api,
  url,
  autoSelect = true,
}: ChatSessionOptions) {
  const { threads, isLoadingThreads, refetchThreads, updateTitle, deleteThread } =
    useChatThreads(api);

  const { navigate } = url;
  const currentThreadId = url.isNew ? null : url.threadId;
  const isNewThread = url.isNew;

  const [messages, setMessages] = useState<UIMessage[]>([]);
  const [draft, setDraft] = useState("");
  const [error, setError] = useState<string | null>(null);
  // Creating the thread for a first message, before its stream exists.
  const [isCreating, setIsCreating] = useState(false);
  // Thread whose generation is running, as last reported by the store.
  const [streamingThreadId, setStreamingThreadId] = useState<string | null>(null);
  const isSending =
    isCreating || (!!currentThreadId && streamingThreadId === currentThreadId);
  // Thread whose messages are on screen; switching away clears them first.
  const shownThreadRef = useRef<string | null>(null);
  const scroller = useStickToBottom(messages, currentThreadId);
  const { scrollToBottom } = scroller;

  // A bare URL opens the latest thread, or a new one when that went stale.
  useEffect(() => {
    if (url.isNew || url.threadId || !autoSelect || isLoadingThreads) return;
    const threadId = pickInitialThread(threads);
    navigate(threadId ? { threadId } : { isNew: true }, "replace");
  }, [url.isNew, url.threadId, autoSelect, isLoadingThreads, threads, navigate]);

  // Load the thread's history, with any running generation on top. Also
  // reruns when a send ends, replacing the streamed frames with the
  // persisted ones.
  useEffect(() => {
    // While sending, the optimistic user message is already shown and the
    // server may not have persisted it yet; a load here would flash empty.
    if (isSending) return;
    const threadId = api ? currentThreadId : null;
    if (shownThreadRef.current !== threadId) {
      shownThreadRef.current = threadId;
      setMessages([]);
    }
    if (!threadId || !api) return;

    let stale = false;
    api
      .listMessages(threadId)
      .then((response) => {
        if (stale) return;
        const history = response.data.reverse().map(apiMessageToUIMessage);
        setMessages(
          mergeHistory(history, getChatStreamSnapshot(threadId), threadId),
        );
      })
      .catch((err) => {
        if (stale) return;
        console.error("Failed to load messages:", err);
        setError("Failed to load message history");
      });
    return () => {
      stale = true;
    };
  }, [currentThreadId, api, isSending]);

  // Follow the thread's generation, including one started before a
  // navigation away from the page.
  useEffect(() => {
    if (!currentThreadId) return;
    const threadId = currentThreadId;
    // Cursor into the frames of the session last seen.
    let sessionId: number | null = null;
    let processed = 0;
    let appliedStatus: StreamStatus | null = null;

    return subscribeToChatStream(threadId, (snapshot) => {
      // The thread a first message created is selected now (or the user
      // moved on), so its creation no longer stands in for the stream.
      setIsCreating(false);
      if (!snapshot) {
        setStreamingThreadId((id) => (id === threadId ? null : id));
        return;
      }
      if (snapshot.sessionId !== sessionId) {
        sessionId = snapshot.sessionId;
        processed = 0;
        appliedStatus = null;
      }

      const frames = snapshot.messages;
      if (frames.length > processed) {
        // Slice now: the updater runs deferred, after `processed` may have
        // advanced past this snapshot.
        const fresh = frames.slice(processed);
        processed = frames.length;
        setMessages((prev) => applyStreamMessages(prev, fresh));
      }

      if (snapshot.status === "active") {
        setStreamingThreadId(threadId);
        return;
      }
      setStreamingThreadId((id) => (id === threadId ? null : id));
      if (appliedStatus === snapshot.status) return;
      appliedStatus = snapshot.status;

      // Calls that never reported a result are not in the DB either.
      setMessages(dropPendingMessages);
      if (snapshot.status === "cancelled") {
        setMessages((prev) => withCancelNotice(prev, threadId));
      } else if (snapshot.status === "error" && snapshot.error) {
        setError(snapshot.error.message);
      } else if (snapshot.status === "done") {
        void refetchThreads();
      }
    });
  }, [currentThreadId, refetchThreads]);

  const selectThread = useCallback(
    (threadId: string) => {
      setError(null);
      navigate({ threadId }, "push");
    },
    [navigate],
  );

  const newThread = useCallback(() => {
    setError(null);
    navigate({ isNew: true }, "push");
  }, [navigate]);

  // Deleting the open thread moves to the latest one left.
  const removeThread = useCallback(
    async (threadId: string) => {
      await deleteThread(threadId);
      if (threadId !== currentThreadId) return;
      setError(null);
      const next = latestThread(threads.filter((t) => t.id !== threadId));
      navigate(next ? { threadId: next.id } : { isNew: true }, "replace");
    },
    [deleteThread, currentThreadId, threads, navigate],
  );

  // Creates the thread for a first message and selects it.
  const createThread = useCallback(
    async (firstMessage: string) => {
      const { id } = await api!.createChat(firstMessage);
      // The messages on screen are this thread's already; selecting it must
      // not clear them.
      shownThreadRef.current = id;
      navigate({ threadId: id }, "replace");
      void refetchThreads();
      return id;
    },
    [api, navigate, refetchThreads],
  );

  // Sends `text` as a user message (from the composer or a choice button);
  // resolves to whether it went out.
  const sendMessage = useCallback(
    async (text: string) => {
      if (!text.trim() || isSending || !api) return false;

      const userMessage: UIMessage = {
        id: `user-${Date.now()}`,
        role: "user",
        content: text,
        timestamp: new Date(),
      };
      setMessages((prev) => [...prev, userMessage]);
      setError(null);
      if (!currentThreadId) setIsCreating(true);

      let threadId: string;
      try {
        threadId = currentThreadId ?? (await createThread(text));
      } catch (err) {
        setError(err instanceof Error ? err.message : "Failed to send message");
        setMessages((prev) => prev.filter((m) => m.id !== userMessage.id));
        setIsCreating(false);
        return false;
      }
      startChatStream(threadId, (signal) =>
        api.sendMessageStream(threadId, text, signal),
      );
      return true;
    },
    [isSending, api, currentThreadId, createThread],
  );

  // Sends the composer draft, following the conversation to the bottom; a
  // failed send puts it back unless the user typed something new.
  const submitDraft = useCallback(() => {
    const text = draft;
    setDraft("");
    scrollToBottom();
    void sendMessage(text).then((sent) => {
      if (!sent) setDraft((current) => current || text);
    });
  }, [scrollToBottom, sendMessage, draft]);

  const dismissError = useCallback(() => setError(null), []);

  const stopGeneration = useCallback(async () => {
    if (!currentThreadId || !api) return;
    cancelChatStream(currentThreadId);
    try {
      await api.cancelGeneration(currentThreadId);
    } catch {
      // Best-effort: aborting the stream already stops the UI.
    }
  }, [api, currentThreadId]);

  return {
    threads,
    isLoadingThreads,
    currentThreadId,
    isNewThread,
    messages,
    scroller,
    draft,
    setDraft,
    submitDraft,
    isSending,
    error,
    dismissError,
    selectThread,
    newThread,
    updateTitle,
    deleteThread: removeThread,
    sendMessage,
    stopGeneration,
  };
}
