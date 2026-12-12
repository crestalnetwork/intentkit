"use client";

import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { ArrowLeft, Loader2 } from "lucide-react";

import { MarkdownRenderer } from "@/components/ui/markdown-renderer";
import { skillApi } from "@/lib/api";
import { PageContainer } from "@/components/features/Page";
import { useDocumentTitle } from "@/hooks/useDocumentTitle";

import { DeleteSkillButton, SkillMeta } from "../SkillParts";

export default function SkillDetailPage() {
  const params = useParams();
  const name = params.name as string;
  const router = useRouter();

  const {
    data: skill,
    isLoading,
    error,
  } = useQuery({
    queryKey: ["skill", name],
    queryFn: () => skillApi.get(name),
    enabled: !!name,
  });

  useDocumentTitle(skill?.name ?? "Skill");

  return (
    <PageContainer className="space-y-6">
      <Link
        href="/skills"
        className="inline-flex items-center text-sm text-muted-foreground hover:text-foreground"
      >
        <ArrowLeft className="mr-1 h-4 w-4" />
        All skills
      </Link>
      {isLoading ? (
        <div className="flex justify-center py-10">
          <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
        </div>
      ) : error || !skill ? (
        <p className="text-sm text-destructive">
          {(error as Error | null)?.message || "Failed to load skill."}
        </p>
      ) : (
        <>
          <div className="space-y-2">
            <div className="flex items-start justify-between gap-4">
              <h1 className="font-mono text-2xl font-bold break-all">
                {skill.name}
              </h1>
              <DeleteSkillButton
                skill={skill}
                onDeleted={() => router.push("/skills")}
              />
            </div>
            <p className="text-sm">{skill.description}</p>
            <SkillMeta skill={skill} />
            <p className="text-xs text-muted-foreground">
              To change this skill, ask the team lead in chat.
            </p>
          </div>
          <div className="rounded-md border p-4">
            <MarkdownRenderer>{skill.content}</MarkdownRenderer>
          </div>
        </>
      )}
    </PageContainer>
  );
}
