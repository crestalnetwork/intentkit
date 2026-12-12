"use client";

import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { Bot, Plus } from "lucide-react";

import { Button } from "@/components/ui/button";
import { agentApi } from "@/lib/api";
import type { AgentResponse } from "@/types/agent";
import { AgentCard } from "@/components/features/AgentCard";
import { PageContainer, PageHeader } from "@/components/features/Page";
import { Skeleton } from "@/components/ui/skeleton";
import { EmptyState, InlineError } from "@/components/features/InlineState";

export default function AgentsPage() {
  const {
    data: agents,
    isLoading: isAgentsLoading,
    error: agentsError,
  } = useQuery({
    queryKey: ["agents"],
    queryFn: agentApi.getAll,
  });

  return (
    <PageContainer width="wide">
      <PageHeader
        title="Agents"
        description="Manage your autonomous agents."
        actions={
          <Link href="/agent/new">
            <Button size="sm">
              <Plus className="mr-2 h-4 w-4" />
              New Agent
            </Button>
          </Link>
        }
      />

      {isAgentsLoading ? (
        <div className="grid gap-4 md:grid-cols-2 lg:grid-cols-3">
          {[1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-[140px] rounded-lg" />
          ))}
        </div>
      ) : agentsError ? (
        <InlineError title="Error loading agents" error={agentsError} />
      ) : agents && agents.length === 0 ? (
        <EmptyState icon={Bot} title="No agents found">
          Create an agent to get started.
        </EmptyState>
      ) : (
        <div className="grid gap-4 grid-cols-1 md:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
          {[...(agents || [])]
            .sort(
              (a, b) =>
                new Date(b.updated_at).getTime() -
                new Date(a.updated_at).getTime()
            )
            .map((agent: AgentResponse) => (
              <AgentCard key={agent.id} agent={agent} />
            ))}
        </div>
      )}
    </PageContainer>
  );
}
