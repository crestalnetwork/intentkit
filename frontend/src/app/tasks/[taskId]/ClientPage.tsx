"use client";

import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { ArrowLeft } from "lucide-react";

import { Button } from "@/components/ui/button";
import { autonomousApi } from "@/lib/api";
import {
  TaskFields,
  TaskMenu,
  TaskStatusBadge,
  taskDescription,
  taskTitle,
} from "@/app/tasks/TaskParts";
import { useTaskEditor } from "@/app/tasks/useTaskEditor";
import { PageContainer, PageHeader } from "@/components/features/Page";
import { ExecutionsSection } from "./ExecutionsSection";
import { Skeleton } from "@/components/ui/skeleton";
import { InlineError } from "@/components/features/InlineState";

export default function TaskDetailPage() {
  const params = useParams();
  const taskId = params.taskId as string;
  const router = useRouter();

  const {
    data: task,
    isLoading,
    error,
  } = useQuery({
    queryKey: ["task", taskId],
    queryFn: () => autonomousApi.getTask(taskId),
    enabled: !!taskId,
  });

  const editor = useTaskEditor({
    onDeleted: () => router.push("/tasks"),
  });

  if (isLoading) {
    return (
      <PageContainer className="space-y-4">
        <Skeleton className="h-10 w-1/2" />
        <Skeleton className="h-40" />
      </PageContainer>
    );
  }

  if (error || !task) {
    return (
      <PageContainer>
        <InlineError title="Error loading task" error={error} message="Task not found." />
        <Button variant="outline" className="mt-4" asChild>
          <Link href="/tasks">
            <ArrowLeft className="mr-2 h-4 w-4" />
            Back to Tasks
          </Link>
        </Button>
      </PageContainer>
    );
  }

  return (
    <PageContainer>
      <PageHeader
        title={taskTitle(task)}
        description={taskDescription(task)}
        back={{ href: "/tasks", label: "Back to Tasks" }}
        actions={
          <>
            <TaskStatusBadge task={task} />
            <TaskMenu task={task} actions={editor.actions} />
          </>
        }
      />

      <TaskFields task={task} />

      <ExecutionsSection taskId={taskId} />

      {editor.dialogs}
    </PageContainer>
  );
}
