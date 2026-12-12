"use client";

import Link from "next/link";
import cronstrue from "cronstrue";
import { History, MoreHorizontal, Pencil, Power, Trash } from "lucide-react";

import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import type { AutonomousTask } from "@/lib/api";
import { TargetAgentLabel } from "@/app/tasks/TargetAgentLabel";

// Building blocks shared by the task cards and the task detail page.

export function taskTitle(task: AutonomousTask) {
  return task.name || "Untitled Task";
}

export function taskDescription(task: AutonomousTask) {
  return task.description || "No description provided";
}

function describeCron(cron: string) {
  try {
    return cronstrue.toString(cron);
  } catch {
    return cron;
  }
}

export function TaskStatusBadge({ task }: { task: AutonomousTask }) {
  return (
    <Badge variant={task.enabled ? "default" : "secondary"}>
      {task.enabled ? "Enabled" : "Disabled"}
    </Badge>
  );
}

export interface TaskActions {
  onToggle: (task: AutonomousTask) => void;
  onEdit: (task: AutonomousTask) => void;
  onDelete: (task: AutonomousTask) => void;
}

export function TaskMenu({
  task,
  actions,
  runsHref,
}: {
  task: AutonomousTask;
  actions: TaskActions;
  // Link to the run history; omitted on the page that shows it.
  runsHref?: string;
}) {
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button variant="ghost" className="h-8 w-8 p-0">
          <span className="sr-only">Task actions</span>
          <MoreHorizontal className="h-4 w-4" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {runsHref && (
          <DropdownMenuItem asChild>
            <Link href={runsHref}>
              <History className="mr-2 h-4 w-4" />
              View Runs
            </Link>
          </DropdownMenuItem>
        )}
        <DropdownMenuItem onClick={() => actions.onToggle(task)}>
          <Power className="mr-2 h-4 w-4" />
          {task.enabled ? "Disable" : "Enable"}
        </DropdownMenuItem>
        <DropdownMenuItem onClick={() => actions.onEdit(task)}>
          <Pencil className="mr-2 h-4 w-4" />
          Edit
        </DropdownMenuItem>
        <DropdownMenuItem
          className="text-destructive focus:text-destructive"
          onClick={() => actions.onDelete(task)}
        >
          <Trash className="mr-2 h-4 w-4" />
          Delete
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function Field({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div>
      <span className="font-semibold text-muted-foreground">{label}: </span>
      {children}
    </div>
  );
}

// Schedule, next run, target agent, author and prompt of a task.
export function TaskFields({
  task,
  showTarget = true,
}: {
  task: AutonomousTask;
  // Hidden where the page already belongs to the target agent.
  showTarget?: boolean;
}) {
  return (
    <>
      <div className="grid grid-cols-1 gap-4 text-sm md:grid-cols-2">
        <Field label="Schedule">
          {task.cron ? (
            <div className="flex flex-col">
              <span>{describeCron(task.cron)}</span>
              <span className="mt-0.5 font-mono text-xs text-muted-foreground">
                {task.cron}
              </span>
            </div>
          ) : (
            "Not scheduled"
          )}
        </Field>
        <Field label="Next Run">
          {task.next_run_time
            ? new Date(task.next_run_time).toLocaleString()
            : "Not scheduled"}
        </Field>
        {showTarget && (
          <Field label="Target Agent">
            <TargetAgentLabel
              targetAgentId={task.target_agent_id}
              targetAgent={task.target_agent}
            />
          </Field>
        )}
        {task.created_by && task.created_by !== "system" && (
          <Field label="Created by">
            <span className="font-mono">{task.created_by}</span>
          </Field>
        )}
      </div>
      {task.prompt && (
        <div className="mt-4">
          <div className="mb-1 text-xs font-semibold text-muted-foreground">
            Prompt:
          </div>
          <div className="max-h-40 overflow-y-auto whitespace-pre-wrap rounded-md bg-muted/50 p-3 font-mono text-xs">
            {task.prompt}
          </div>
        </div>
      )}
    </>
  );
}
