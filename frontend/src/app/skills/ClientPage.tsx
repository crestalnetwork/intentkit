"use client";

import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { Loader2, Sparkles } from "lucide-react";

import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { skillApi } from "@/lib/api";
import { PageContainer, PageHeader } from "@/components/features/Page";

import { DeleteSkillButton, SkillMeta } from "./SkillParts";

export default function ClientPage() {
  const {
    data: skills = [],
    isLoading,
    error,
  } = useQuery({
    queryKey: ["skills"],
    queryFn: () => skillApi.list(),
  });

  return (
    <PageContainer>
      <PageHeader
        title="Skills"
        description="Skills are reusable instructions that agents load on demand when a task matches their description. Enable them per agent in the agent settings. To create or change a skill, ask the team lead in chat."
      />
      {isLoading ? (
        <div className="flex justify-center py-10">
          <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
        </div>
      ) : error ? (
        <p className="text-sm text-destructive">Failed to load skills.</p>
      ) : skills.length === 0 ? (
        <Card>
          <CardContent className="py-10 text-center text-sm text-muted-foreground">
            No skills yet. Ask the team lead in chat to create one.
          </CardContent>
        </Card>
      ) : (
        <div className="space-y-4">
          {skills.map((skill) => (
            <Card key={skill.id}>
              <CardHeader className="pb-2">
                <CardTitle className="flex items-center gap-2 text-base">
                  <Sparkles className="h-4 w-4 text-muted-foreground" />
                  <Link
                    href={`/skills/${encodeURIComponent(skill.name)}`}
                    className="font-mono hover:underline"
                  >
                    {skill.name}
                  </Link>
                </CardTitle>
              </CardHeader>
              <CardContent className="space-y-3">
                <p className="text-sm">{skill.description}</p>
                <SkillMeta skill={skill} />
                <div className="flex items-center gap-1.5">
                  <DeleteSkillButton skill={skill} />
                </div>
              </CardContent>
            </Card>
          ))}
        </div>
      )}
    </PageContainer>
  );
}
