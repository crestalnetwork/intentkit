"use client";

import { useParams } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { Pencil } from "lucide-react";
import Link from "next/link";
import { Timeline } from "@/components/features/Timeline";
import { Button } from "@/components/ui/button";
import { AgentSubpageHeader } from "@/components/features/AgentSubpageHeader";
import { AgentSubpageLayout } from "@/components/features/AgentSubpageLayout";
import { agentApi } from "@/lib/api";
import { getImageUrl } from "@/lib/utils";
import { useAgentSlugRewrite } from "@/hooks/useAgentSlugRewrite";
import { canEditAgent } from "@/lib/agentMeta";

export default function AgentActivitiesPage() {
  const params = useParams();
  const agentId = params.id as string;

  // Fetch agent data
  const { data: agent, isLoading: isLoadingAgent } = useQuery({
    queryKey: ["agent", agentId],
    queryFn: () => agentApi.getById(agentId),
    enabled: !!agentId,
  });

  useAgentSlugRewrite(agentId, agent?.slug);

  // The real agent ID for API calls (agentId from params may be a slug after URL rewrite)
  const resolvedId = agent?.id;

  const canEdit = canEditAgent(agent);

  return (
    <AgentSubpageLayout
      agentId={agentId}
      agent={agent}
      isLoading={isLoadingAgent}
      activeTab="activities"
    >
      <AgentSubpageHeader
        agentId={agentId}
        agent={agent}
        section="Activities"
        actions={
          canEdit ? (
            <Button variant="outline" size="sm" asChild>
              <Link href={`/agent/${agentId}/edit`}>
                <Pencil className="mr-2 h-4 w-4" />
                Edit
              </Link>
            </Button>
          ) : undefined
        }
      />
      <Timeline
        agentId={resolvedId}
        agentPicture={getImageUrl(agent?.picture)}
      />
    </AgentSubpageLayout>
  );
}
