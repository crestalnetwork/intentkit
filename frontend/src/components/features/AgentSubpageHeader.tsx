"use client";

import { AgentAvatar } from "@/components/features/AgentAvatar";
import { PageHeader } from "@/components/features/Page";
import { ChatSidebarTrigger } from "@/components/features/chat/ChatLayout";
import { getImageUrl } from "@/lib/utils";

interface AgentSubpageHeaderProps {
  agentId: string;
  agent?: { name?: string | null; picture?: string | null };
  // Section name, e.g. "Posts"; also used in the tab title.
  section: string;
  actions?: React.ReactNode;
}

// Header for the per-agent list pages (posts, activities, tasks), with the
// chat sidebar trigger on narrow screens.
export function AgentSubpageHeader({
  agentId,
  agent,
  section,
  actions,
}: AgentSubpageHeaderProps) {
  const displayName = agent?.name || agentId;
  return (
    <PageHeader
      back={{ href: `/agent/${agentId}`, label: "Back to Agent" }}
      mobileLeading={<ChatSidebarTrigger />}
      title={
        <span className="flex items-center gap-3">
          <AgentAvatar name={displayName} src={getImageUrl(agent?.picture)} className="h-8 w-8" />
          {displayName}
        </span>
      }
      description={section}
      documentTitle={`${displayName} · ${section}`}
      actions={actions}
    />
  );
}
