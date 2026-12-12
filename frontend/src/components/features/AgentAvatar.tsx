import { Bot } from "lucide-react";

import { cn } from "@/lib/utils";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";

interface AgentAvatarProps {
  name: string;
  // Resolved image URL (see getImageUrl); falls back to a bot icon.
  src?: string | null;
  className?: string;
  title?: string;
  onImageError?: React.ReactEventHandler<HTMLImageElement>;
}

// The one avatar style for agents: bordered circle, neutral bot fallback.
export function AgentAvatar({ name, src, className, title, onImageError }: AgentAvatarProps) {
  return (
    <Avatar className={cn("h-7 w-7 shrink-0 border", className)} title={title}>
      {src ? (
        <AvatarImage src={src} alt={name} className="object-cover" onError={onImageError} />
      ) : null}
      <AvatarFallback className="bg-muted text-muted-foreground">
        <Bot className="h-[55%] w-[55%]" />
      </AvatarFallback>
    </Avatar>
  );
}
