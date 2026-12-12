"use client";

import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { toast } from "@/hooks/use-toast";
import { autonomousApi, type AutonomousTask } from "@/lib/api";
import { TaskDialog } from "@/app/tasks/TaskDialog";
import { taskTitle, type TaskActions } from "@/app/tasks/TaskParts";

interface TaskEditorOptions {
  // After a delete, e.g. to leave the task's page.
  onDeleted?: () => void;
  // Preselected target agent of new tasks.
  defaultTargetAgentId?: string;
}

// Create/edit dialog and the toggle/delete confirmation for tasks. Render
// `dialogs` once and wire the actions to the task cards or menus; every
// change refreshes the task queries of all pages.
export function useTaskEditor({
  onDeleted,
  defaultTargetAgentId,
}: TaskEditorOptions = {}) {
  const queryClient = useQueryClient();
  // A deleted task's own query is left alone: refetching it would 404 on
  // the page being left.
  const refresh = (includeTask = true) => {
    void queryClient.invalidateQueries({ queryKey: ["all-tasks"] });
    if (includeTask) {
      void queryClient.invalidateQueries({ queryKey: ["task"] });
    }
  };

  const [confirm, setConfirm] = useState<{
    task: AutonomousTask;
    type: "toggle" | "delete";
  } | null>(null);
  // The task stays set while the dialog closes, so its title and form do
  // not flip to "new" mid-animation.
  const [dialog, setDialog] = useState<{ open: boolean; task: AutonomousTask | null }>({
    open: false,
    task: null,
  });

  const save = async (data: Partial<AutonomousTask>) => {
    if (dialog.task) {
      await autonomousApi.updateTask(dialog.task.id, data);
    } else {
      await autonomousApi.createTask(data);
    }
    refresh();
  };

  const runConfirmed = async () => {
    if (!confirm) return;
    const { task, type } = confirm;
    try {
      if (type === "toggle") {
        await autonomousApi.updateTask(task.id, { enabled: !task.enabled });
        refresh();
      } else {
        await autonomousApi.deleteTask(task.id);
        refresh(false);
        onDeleted?.();
      }
    } catch (error) {
      toast({
        title: `Failed to ${type === "toggle" ? "update" : "delete"} task`,
        description: error instanceof Error ? error.message : undefined,
        variant: "destructive",
      });
    } finally {
      setConfirm(null);
    }
  };

  const actions: TaskActions = {
    onToggle: (task) => setConfirm({ task, type: "toggle" }),
    onEdit: (task) => setDialog({ open: true, task }),
    onDelete: (task) => setConfirm({ task, type: "delete" }),
  };

  const dialogs = (
    <>
      <AlertDialog
        open={!!confirm}
        onOpenChange={(open) => !open && setConfirm(null)}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Are you sure?</AlertDialogTitle>
            <AlertDialogDescription>
              {confirm &&
                (confirm.type === "toggle"
                  ? `This will ${confirm.task.enabled ? "disable" : "enable"} the task "${taskTitle(confirm.task)}".`
                  : `This will permanently delete the task "${taskTitle(confirm.task)}" and its run history. This action cannot be undone.`)}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={runConfirmed}>
              {confirm?.type === "delete" ? "Delete" : "Confirm"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      <TaskDialog
        open={dialog.open}
        onOpenChange={(open) => setDialog((d) => ({ ...d, open }))}
        task={dialog.task}
        onSave={save}
        defaultTargetAgentId={defaultTargetAgentId}
      />
    </>
  );

  return {
    createTask: () => setDialog({ open: true, task: null }),
    actions,
    dialogs,
  };
}
