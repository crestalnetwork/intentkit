"use client";

import { useMemo } from "react";
import { useQuery } from "@tanstack/react-query";
import { getImageUrl } from "@/lib/utils";
import { leadApi, channelApi, leadChatSession } from "@/lib/api";
import { ChatSidebar } from "@/components/features/ChatSidebar";
import { ChatLayout } from "@/components/features/chat/ChatLayout";
import { useChatSession } from "@/hooks/useChatSession";
import { useChatUrl } from "@/hooks/useChatUrl";
import { useDocumentTitle } from "@/hooks/useDocumentTitle";
import { ChatComposer } from "@/components/features/chat/ChatComposer";
import { ChatMessageList } from "@/components/features/chat/ChatMessage";
import {
  ChatEmptyState,
  ChatHeader,
  ChatPane,
} from "@/components/features/chat/ChatPane";
import { agentMetaLine } from "@/lib/agentMeta";
import { useToolsetTitles } from "@/hooks/useToolCatalog";
import { LEAD_AGENT_ID, buildExtraNavLinks } from "./constants";

export default function LeadChatPage() {

  // Fetch lead agent info
  const { data: leadAgent } = useQuery({
    queryKey: ["leadInfo"],
    queryFn: () => leadApi.getInfo(),
    staleTime: 10 * 60 * 1000,
  });

  // Fetch default channel info for sidebar nav
  const { data: defaultChannelInfo } = useQuery({
    queryKey: ["defaultChannelInfo"],
    queryFn: () => channelApi.getDefaultChannel(),
    staleTime: 5 * 60 * 1000,
  });

  const extraNavLinks = useMemo(
    () => buildExtraNavLinks(defaultChannelInfo),
    [defaultChannelInfo],
  );

  const url = useChatUrl("/lead");
  const session = useChatSession({
    api: leadChatSession,
    url,
  });

  useDocumentTitle("Team Lead");

  const leadIdentity = {
    name: "Team Lead",
    avatarUrl: getImageUrl(leadAgent?.picture) ?? null,
  };
  const leadToolsets = useToolsetTitles(leadAgent);
  const leadMeta = leadAgent ? agentMetaLine(leadAgent, leadToolsets) : null;

  return (
    <ChatLayout
      sidebar={
        <ChatSidebar
          agentId={LEAD_AGENT_ID}
          activeTab="chat"
          threads={session.threads}
          currentThreadId={session.currentThreadId}
          isNewThread={session.isNewThread}
          onSelectThread={session.selectThread}
          onNewThread={session.newThread}
          onUpdateTitle={session.updateTitle}
          onDeleteThread={session.deleteThread}
          isLoading={session.isLoadingThreads}
          hideNavLinks
          extraNavLinks={extraNavLinks}
        />
      }
    >
      <ChatPane
        header={
          <ChatHeader
            agent={leadIdentity}
            title="Team Lead"
            subtitle={leadMeta?.text ?? "Team lead assistant"}
            subtitleTitle={leadMeta?.title}
          />
        }
        scroller={session.scroller}
        error={session.error}
        onDismissError={session.dismissError}
        footer={
          <ChatComposer
            value={session.draft}
            onChange={session.setDraft}
            onSubmit={session.submitDraft}
            onStop={session.stopGeneration}
            isSending={session.isSending}
            placeholder="Message the team lead…"
          />
        }
      >
        <ChatMessageList
          messages={session.messages}
          agent={leadIdentity}
          onSendMessage={session.sendMessage}
          isSending={session.isSending}
          empty={
            <ChatEmptyState
              agent={leadIdentity}
              title="Team Lead"
              description="Ask the team lead to create and manage agents, schedule tasks, or get work done with your agents."
            />
          }
        />
      </ChatPane>
    </ChatLayout>
  );
}
