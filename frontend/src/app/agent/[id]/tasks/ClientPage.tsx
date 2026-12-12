"use client";

import { useParams } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { Plus } from "lucide-react";
import { Button } from "@/components/ui/button";
import { agentApi, autonomousApi } from "@/lib/api";
import { useAgentSlugRewrite } from "@/hooks/useAgentSlugRewrite";
import { TaskList } from "@/app/tasks/TaskList";
import { useTaskEditor } from "@/app/tasks/useTaskEditor";
import { AgentSubpageHeader } from "@/components/features/AgentSubpageHeader";
import { AgentSubpageLayout } from "@/components/features/AgentSubpageLayout";
import { canEditAgent } from "@/lib/agentMeta";

export default function AgentTasksPage() {
  const params = useParams();
  const agentId = params.id as string;

  const { data: agent, isLoading: isLoadingAgent } = useQuery({
    queryKey: ["agent", agentId],
    queryFn: () => agentApi.getById(agentId),
    enabled: !!agentId,
  });

  useAgentSlugRewrite(agentId, agent?.slug);

  // Real agent ID for filtering/creating (agentId from params may be a slug)
  const resolvedId = agent?.id;

  // All team tasks; filtered below to the ones targeting this agent.
  const {
    data: allTasks = [],
    isLoading: isLoadingTasks,
    error: tasksError,
  } = useQuery({
    queryKey: ["all-tasks"],
    queryFn: () => autonomousApi.listTasks(),
  });

  const tasks = allTasks.filter(
    (t) => !!resolvedId && t.target_agent_id === resolvedId,
  );

  const editor = useTaskEditor({ defaultTargetAgentId: resolvedId });

  const canEdit = canEditAgent(agent);

  return (
    <AgentSubpageLayout
      agentId={agentId}
      agent={agent}
      isLoading={isLoadingAgent}
      activeTab="tasks"
    >
      <AgentSubpageHeader
        agentId={agentId}
        agent={agent}
        section="Tasks"
        actions={
          canEdit ? (
            <Button onClick={editor.createTask}>
              <Plus className="mr-2 h-4 w-4" />
              New Task
            </Button>
          ) : undefined
        }
      />

      <TaskList
        tasks={tasks}
        isLoading={isLoadingTasks}
        error={tasksError}
        emptyText="This agent has no autonomous tasks assigned to it."
        actions={canEdit ? editor.actions : undefined}
        showTarget={false}
      />

      {editor.dialogs}
    </AgentSubpageLayout>
  );
}
