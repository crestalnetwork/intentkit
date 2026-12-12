"use client";

import { useRouter } from "next/navigation";

import { ChatSidebar } from "@/components/features/ChatSidebar";
import { ChatLayout, ChatLayoutMain } from "@/components/features/chat/ChatLayout";
import { PageContainer } from "@/components/features/Page";
import { Skeleton } from "@/components/ui/skeleton";
import { useChatThreads } from "@/hooks/useChatThreads";
import { agentChatSession } from "@/lib/api";
import { chatThreadPath } from "@/lib/chatSession";
import type { AgentResponse } from "@/types/agent";

interface AgentSubpageLayoutProps {
  // Id or slug from the URL.
  agentId: string;
  agent: AgentResponse | undefined;
  isLoading: boolean;
  activeTab: "activities" | "posts" | "tasks";
  children: React.ReactNode;
}

// Chat layout of an agent's non-chat pages: its chat list in the sidebar
// (opening a thread goes to the chat page) and the page content beside it.
export function AgentSubpageLayout({
  agentId,
  agent,
  isLoading,
  activeTab,
  children,
}: AgentSubpageLayoutProps) {
  const router = useRouter();
  const { threads, isLoadingThreads, updateTitle, deleteThread } = useChatThreads(
    agent ? agentChatSession(agent.id) : null,
  );
  const chatPath = `/agent/${agentId}`;

  return (
    <ChatLayout
      sidebar={
        isLoading ? (
          <Skeleton className="w-64 rounded-none border-r bg-muted/30" />
        ) : (
          <ChatSidebar
            agentId={agentId}
            activeTab={activeTab}
            threads={threads}
            currentThreadId={null}
            isNewThread={false}
            onSelectThread={(threadId) =>
              router.push(chatThreadPath(chatPath, { threadId }))
            }
            onNewThread={() => router.push(chatThreadPath(chatPath, { isNew: true }))}
            onUpdateTitle={updateTitle}
            onDeleteThread={deleteThread}
            isLoading={isLoadingThreads}
            enableActivity={
              agent?.enable_activity !== false || agent?.enable_post !== false
            }
            enablePost={agent?.enable_post !== false}
          />
        )
      }
    >
      <ChatLayoutMain>
        <PageContainer>
          {isLoading ? (
            <div className="space-y-4">
              <Skeleton className="h-8 w-1/3" />
              <Skeleton className="h-[500px]" />
            </div>
          ) : (
            children
          )}
        </PageContainer>
      </ChatLayoutMain>
    </ChatLayout>
  );
}
