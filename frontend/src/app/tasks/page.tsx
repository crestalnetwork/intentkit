"use client";

import { useQuery } from "@tanstack/react-query";
import { Plus } from "lucide-react";

import { Button } from "@/components/ui/button";
import { autonomousApi } from "@/lib/api";
import { TaskList } from "@/app/tasks/TaskList";
import { useTaskEditor } from "@/app/tasks/useTaskEditor";
import { PageContainer, PageHeader } from "@/components/features/Page";

export default function AllTasksPage() {
  const {
    data: tasks = [],
    isLoading,
    error,
  } = useQuery({
    queryKey: ["all-tasks"],
    queryFn: () => autonomousApi.listTasks(),
  });

  const editor = useTaskEditor();

  return (
    <PageContainer>
      <PageHeader
        title="Tasks"
        description="Autonomous tasks scheduled for your team."
        actions={
          <Button onClick={editor.createTask}>
            <Plus className="mr-2 h-4 w-4" />
            New Task
          </Button>
        }
      />
      <TaskList
        tasks={tasks}
        isLoading={isLoading}
        error={error}
        emptyText="Your team has no autonomous tasks configured."
        actions={editor.actions}
      />
      {editor.dialogs}
    </PageContainer>
  );
}
