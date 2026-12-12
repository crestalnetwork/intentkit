"use client";

import { useQuery } from "@tanstack/react-query";

import { MemorySections } from "@/components/features/MemorySections";
import { PageContainer, PageHeader } from "@/components/features/Page";
import { memoryApi } from "@/lib/api";

export default function ClientPage() {
  const {
    data: memories = [],
    isLoading,
    error,
  } = useQuery({
    queryKey: ["memories"],
    queryFn: () => memoryApi.list(),
    staleTime: 30_000,
  });

  return (
    <PageContainer>
      <PageHeader
        title="Memory"
        description={
          <>
            Agents keep these memories themselves as they work: what people
            told them, what they worked out, and what they still mean to
            confirm. To change something, tell the agent in a conversation — it
            records the correction as a newer entry.
          </>
        }
      />
      {isLoading ? (
        <p className="text-sm text-muted-foreground">Loading memories...</p>
      ) : error ? (
        <p className="text-sm text-destructive">Failed to load memories.</p>
      ) : (
        <MemorySections memories={memories} />
      )}
    </PageContainer>
  );
}
