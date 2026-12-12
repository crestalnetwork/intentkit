"use client";

import { useRef, useEffect, useCallback, useMemo } from "react";
import { useQuery, useInfiniteQuery } from "@tanstack/react-query";
import { Loader2 } from "lucide-react";
import { useRouter } from "next/navigation";
import { leadApi, channelApi, leadChatSession } from "@/lib/api";
import { useChatThreads } from "@/hooks/useChatThreads";
import { ChatSidebar } from "@/components/features/ChatSidebar";
import { ChatLayout } from "@/components/features/chat/ChatLayout";
import { useDocumentTitle } from "@/hooks/useDocumentTitle";
import { ChatMessageList } from "@/components/features/chat/ChatMessage";
import {
  ChatEmptyState,
  ChatHeader,
  ChatPane,
} from "@/components/features/chat/ChatPane";
import { apiMessageToUIMessage } from "@/types/chat";
import type { UIMessage } from "@/types/chat";
import { LEAD_AGENT_ID, buildLeadThreadPath, buildExtraNavLinks, CHANNEL_DISPLAY_NAMES } from "../../constants";

const LEAD_IDENTITY = { name: "Team Lead" };

export default function DefaultChannelPage() {
  const router = useRouter();
  const scrollRef = useRef<HTMLDivElement>(null);
  const topSentinelRef = useRef<HTMLDivElement>(null);
  const autoScrolledRef = useRef(false);

  // Sidebar data
  const { threads, isLoadingThreads, updateTitle, deleteThread } =
    useChatThreads(leadChatSession);

  const { data: defaultChannelInfo } = useQuery({
    queryKey: ["defaultChannelInfo"],
    queryFn: () => channelApi.getDefaultChannel(),
    staleTime: 5 * 60 * 1000,
  });

  const extraNavLinks = useMemo(
    () => buildExtraNavLinks(defaultChannelInfo),
    [defaultChannelInfo],
  );

  // Fetch messages with infinite scroll (newest first from API, reversed for display)
  const {
    data,
    fetchNextPage,
    hasNextPage,
    isFetchingNextPage,
    isLoading: isLoadingMessages,
  } = useInfiniteQuery({
    queryKey: ["defaultChannelMessages"],
    queryFn: ({ pageParam }) =>
      channelApi.listDefaultChannelMessages(pageParam as string | undefined, 50),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (lastPage) =>
      lastPage.has_more ? lastPage.next_cursor : undefined,
  });

  // Flatten and reverse pages to get chronological order
  const messages = useMemo(() => {
    if (!data) return [];
    const allMessages: UIMessage[] = [];
    // Pages come newest-first; reverse to get oldest-first for display
    for (let i = data.pages.length - 1; i >= 0; i--) {
      const page = data.pages[i];
      const reversed = [...page.data].reverse();
      allMessages.push(...reversed.map(apiMessageToUIMessage));
    }
    return allMessages;
  }, [data]);

  // Auto-scroll to bottom on initial load
  useEffect(() => {
    if (!autoScrolledRef.current && messages.length > 0 && scrollRef.current) {
      scrollRef.current.scrollTop = scrollRef.current.scrollHeight;
      autoScrolledRef.current = true;
    }
  }, [messages]);

  // Load more when scrolling to top
  useEffect(() => {
    const sentinel = topSentinelRef.current;
    const container = scrollRef.current;
    if (!sentinel || !container) return;

    const observer = new IntersectionObserver(
      (entries) => {
        if (entries[0].isIntersecting && hasNextPage && !isFetchingNextPage) {
          const prevScrollHeight = container.scrollHeight;
          fetchNextPage().then(() => {
            // Maintain scroll position after prepending older messages
            requestAnimationFrame(() => {
              const newScrollHeight = container.scrollHeight;
              container.scrollTop = newScrollHeight - prevScrollHeight;
            });
          });
        }
      },
      { root: container, threshold: 0.1 },
    );
    observer.observe(sentinel);
    return () => observer.disconnect();
  }, [hasNextPage, isFetchingNextPage, fetchNextPage]);

  // Sidebar handlers
  const handleSelectThread = useCallback(
    (threadId: string) => {
      router.push(buildLeadThreadPath(threadId));
    },
    [router],
  );

  const handleNewThread = useCallback(() => {
    router.push("/lead?new=true");
  }, [router]);


  const channelLabel = defaultChannelInfo?.default_channel
    ? CHANNEL_DISPLAY_NAMES[defaultChannelInfo.default_channel] ??
      defaultChannelInfo.default_channel
    : "Default Channel";

  useDocumentTitle("Default Channel");

  return (
    <ChatLayout
      sidebar={
        <ChatSidebar
          agentId={LEAD_AGENT_ID}
          activeTab="chat"
          threads={threads}
          currentThreadId={null}
          isNewThread={false}
          onSelectThread={handleSelectThread}
          onNewThread={handleNewThread}
          onUpdateTitle={updateTitle}
          onDeleteThread={deleteThread}
          isLoading={isLoadingThreads}
          hideNavLinks
          extraNavLinks={extraNavLinks}
        />
      }
    >
      <ChatPane
        header={
          <ChatHeader
            agent={LEAD_IDENTITY}
            title="Default Channel"
            subtitle={`${channelLabel} conversation history (read-only)`}
          />
        }
        scroller={{ ref: scrollRef }}
        footer={
          <p className="rounded-xl bg-muted/50 px-3 py-2.5 text-center text-xs text-muted-foreground">
            This is a read-only view of the default channel conversation
          </p>
        }
      >
        {/* Top sentinel for infinite scroll */}
        <div ref={topSentinelRef} className="-mb-6 h-1" />

        {isFetchingNextPage && (
          <div className="flex justify-center py-2">
            <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
          </div>
        )}

        {isLoadingMessages ? (
          <div className="flex flex-1 flex-col items-center justify-center text-center text-muted-foreground">
            <Loader2 className="mb-4 h-6 w-6 animate-spin" />
            <p className="text-sm">Loading messages…</p>
          </div>
        ) : (
          <ChatMessageList
            messages={messages}
            agent={LEAD_IDENTITY}
            empty={
              <ChatEmptyState
                agent={LEAD_IDENTITY}
                title="No messages yet"
                description="Messages from the default channel will appear here."
              />
            }
          />
        )}
      </ChatPane>
    </ChatLayout>
  );
}
