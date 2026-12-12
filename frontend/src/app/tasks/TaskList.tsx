"use client";

import Link from "next/link";
import { ListChecks } from "lucide-react";

import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import type { AutonomousTask } from "@/lib/api";
import {
  TaskFields,
  TaskMenu,
  TaskStatusBadge,
  taskDescription,
  taskTitle,
  type TaskActions,
} from "@/app/tasks/TaskParts";
import { EmptyState, InlineError } from "@/components/features/InlineState";

interface TaskListProps {
  tasks: AutonomousTask[];
  isLoading: boolean;
  error: unknown;
  // Body of the empty state.
  emptyText: string;
  // Without actions the card menu is hidden (read-only list).
  actions?: TaskActions;
  showTarget?: boolean;
}

// Task cards with their loading, error and empty states.
export function TaskList({
  tasks,
  isLoading,
  error,
  emptyText,
  actions,
  showTarget,
}: TaskListProps) {

  if (isLoading) {
    return (
      <div className="space-y-3">
        {[0, 1].map((i) => (
          <Skeleton key={i} className="h-32" />
        ))}
      </div>
    );
  }
  if (error) {
    return (
      <InlineError title="Error loading tasks" error={error} />
    );
  }
  if (tasks.length === 0) {
    return (
      <EmptyState icon={ListChecks} title="No tasks yet">
        {emptyText}
      </EmptyState>
    );
  }
  return (
    <div className="space-y-3">
      {tasks.map((task) => {
        const href = `/tasks/${task.id}`;
        return (
        <Card key={task.id} className="w-full">
          <CardHeader className="pb-2">
            <div className="flex items-start justify-between gap-3">
              <div className="min-w-0 space-y-1">
                <CardTitle className="text-lg">
                  <Link href={href} className="hover:underline">
                    {taskTitle(task)}
                  </Link>
                </CardTitle>
                <CardDescription>{taskDescription(task)}</CardDescription>
              </div>
              <div className="flex shrink-0 items-center gap-2">
                <TaskStatusBadge task={task} />
                {actions && (
                  <TaskMenu task={task} actions={actions} runsHref={href} />
                )}
              </div>
            </div>
          </CardHeader>
          <CardContent className="pt-2">
            <TaskFields task={task} showTarget={showTarget} />
          </CardContent>
        </Card>
        );
      })}
    </div>
  );
}
