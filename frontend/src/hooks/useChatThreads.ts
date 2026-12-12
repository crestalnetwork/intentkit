"use client";

import { useCallback } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";

import type { ChatSessionApi } from "@/lib/chatSession";
import { cancelChatStream } from "@/lib/chatStreamStore";
import type { ChatThread } from "@/types/chat";

// Never fetched: stands in while the conversation partner is unknown.
const PENDING_KEY = ["chats", "pending"];

// Thread list of a conversation partner with rename and delete, for every
// page that shows the chat sidebar.
export function useChatThreads(api: ChatSessionApi | null) {
  const queryClient = useQueryClient();
  const {
    data: threads = [],
    isPending: isLoadingThreads,
    refetch: refetchThreads,
  } = useQuery({
    queryKey: api?.threadsKey ?? PENDING_KEY,
    queryFn: () => api!.listChats(),
    enabled: !!api,
  });

  const updateTitle = useCallback(
    async (threadId: string, title: string) => {
      if (!api) return;
      await api.updateChatSummary(threadId, title);
      await refetchThreads();
    },
    [api, refetchThreads],
  );

  const deleteThread = useCallback(
    async (threadId: string) => {
      if (!api) return;
      // A generation left running would keep spending on a deleted thread.
      cancelChatStream(threadId);
      await api.deleteChat(threadId);
      queryClient.setQueryData<ChatThread[]>(api.threadsKey, (list) =>
        list?.filter((t) => t.id !== threadId),
      );
      void refetchThreads();
    },
    [api, queryClient, refetchThreads],
  );

  return { threads, isLoadingThreads, refetchThreads, updateTitle, deleteThread };
}
