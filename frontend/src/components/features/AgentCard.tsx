"use client";

import { Card } from "@/components/ui/card";
import { AgentResponse } from "@/types/agent";
import { getImageUrl } from "@/lib/utils";
import { AgentAvatar } from "@/components/features/AgentAvatar";
import Link from "next/link";
import { useToolsetTitles } from "@/hooks/useToolCatalog";

const MAX_TOOLSET_CHIPS = 3;

interface AgentCardProps {
  agent: AgentResponse;
}

export function AgentCard({ agent }: AgentCardProps) {
  const displayName = agent.name || agent.id;
  const displayDescription = agent.description || "No description available";
  const resolvedImage = getImageUrl(agent.picture);

  const toolsets = useToolsetTitles(agent);
  const modelLabel = agent.model.includes("/") ? agent.model.split("/").pop() : agent.model;

  const handleImageError = (event: React.SyntheticEvent<HTMLImageElement>) => {
    if (!resolvedImage) return;
    const target = event.currentTarget;
    const currentRetry = Number(target.dataset.retry ?? "0");
    if (currentRetry < 1) {
      const separator = resolvedImage.includes("?") ? "&" : "?";
      target.dataset.retry = String(currentRetry + 1);
      target.src = `${resolvedImage}${separator}ts=${Date.now()}`;
    }
  };

  return (
    <Link href={`/agent/${agent.slug || agent.id}`} className="group block h-full">
      <Card className="flex h-full flex-col p-5 transition-all group-hover:border-foreground/20 group-hover:shadow-sm">
        <div className="flex items-start gap-3">
          <AgentAvatar
            name={displayName}
            src={resolvedImage}
            className="h-10 w-10"
            onImageError={handleImageError}
          />
          <div className="min-w-0 flex-1">
            <h3 className="truncate font-semibold leading-tight">{displayName}</h3>
            <p className="mt-1 truncate text-xs text-muted-foreground" title={agent.model}>
              {modelLabel}
            </p>
          </div>
        </div>
        <p className="mt-3 line-clamp-3 flex-1 text-sm text-muted-foreground wrap-break-word">
          {displayDescription}
        </p>
        {toolsets.length > 0 && (
          <div className="mt-4 flex flex-wrap gap-1.5">
            {toolsets.slice(0, MAX_TOOLSET_CHIPS).map((title) => (
              <span
                key={title}
                className="inline-flex items-center rounded-md bg-muted px-2 py-0.5 text-xs text-muted-foreground"
              >
                {title}
              </span>
            ))}
            {toolsets.length > MAX_TOOLSET_CHIPS && (
              <span className="inline-flex items-center px-1 py-0.5 text-xs text-muted-foreground">
                +{toolsets.length - MAX_TOOLSET_CHIPS}
              </span>
            )}
          </div>
        )}
      </Card>
    </Link>
  );
}
