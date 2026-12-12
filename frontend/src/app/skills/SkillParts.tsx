"use client";

import Link from "next/link";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { formatDistanceToNow } from "date-fns";
import { Loader2, Trash2 } from "lucide-react";

import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { toast } from "@/hooks/use-toast";
import { skillApi } from "@/lib/api";
import type { SkillAgentRef, TeamSkillWithUsage } from "@/types/skill";

function agentLabel(agent: SkillAgentRef): string {
  return agent.name || agent.slug || agent.id;
}

/** "Lead" badge, usage line with agent links, and relative update time. */
export function SkillMeta({ skill }: { skill: TeamSkillWithUsage }) {
  const count = skill.used_by.length;
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
      {skill.lead_enabled ? (
        <Badge
          variant="secondary"
          title="Also available to the team lead"
        >
          Lead
        </Badge>
      ) : null}
      <span>
        {count === 0 ? (
          "Not used by any agent"
        ) : (
          <>
            Used by {count} {count === 1 ? "agent" : "agents"}:{" "}
            {skill.used_by.map((agent, i) => (
              <span key={agent.id}>
                {i > 0 ? ", " : null}
                <Link
                  href={`/agent/${agent.slug || agent.id}`}
                  className="underline hover:text-foreground"
                >
                  {agentLabel(agent)}
                </Link>
              </span>
            ))}
          </>
        )}
      </span>
      <span>
        Updated{" "}
        {formatDistanceToNow(new Date(skill.updated_at), { addSuffix: true })}
      </span>
    </div>
  );
}

/**
 * Delete button with a confirmation dialog. The server refuses (409
 * SkillInUse) while any agent still has the skill enabled; its message names
 * those agents and is shown in the error toast.
 */
export function DeleteSkillButton({
  skill,
  onDeleted,
}: {
  skill: TeamSkillWithUsage;
  onDeleted?: () => void;
}) {
  const queryClient = useQueryClient();
  const inUse = skill.used_by.length > 0;

  const deleteMutation = useMutation({
    mutationFn: () => skillApi.delete(skill.name),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["skills"] });
      queryClient.removeQueries({ queryKey: ["skill", skill.name] });
      toast({ title: `Skill "${skill.name}" deleted`, variant: "success" });
      onDeleted?.();
    },
    onError: (error: Error) => {
      toast({
        title: "Failed to delete skill",
        description: error.message,
        variant: "destructive",
      });
    },
  });

  return (
    <AlertDialog>
      <AlertDialogTrigger asChild>
        <Button
          size="sm"
          variant="ghost"
          className="h-7 px-2 text-xs text-destructive hover:text-destructive"
          disabled={deleteMutation.isPending}
        >
          {deleteMutation.isPending ? (
            <Loader2 className="mr-1 h-3 w-3 animate-spin" />
          ) : (
            <Trash2 className="mr-1 h-3 w-3" />
          )}
          Delete
        </Button>
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>Delete skill &quot;{skill.name}&quot;?</AlertDialogTitle>
          <AlertDialogDescription>
            {inUse
              ? `This skill is still enabled on ${skill.used_by
                  .map(agentLabel)
                  .join(", ")}. Remove it from those agents first, or the delete will be refused.`
              : "Agents will no longer be able to load it. This cannot be undone."}
          </AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>Cancel</AlertDialogCancel>
          <AlertDialogAction onClick={() => deleteMutation.mutate()}>
            Delete
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}
