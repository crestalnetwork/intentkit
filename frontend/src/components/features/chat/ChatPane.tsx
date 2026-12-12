"use client";

import { AlertCircle, ArrowDown, X } from "lucide-react";

import { AgentAvatar } from "@/components/features/AgentAvatar";
import { ChatSidebarTrigger } from "@/components/features/chat/ChatLayout";
import type { ChatAgentIdentity } from "@/components/features/chat/ChatMessage";
import type { StickToBottom } from "@/hooks/useStickToBottom";

interface ChatHeaderProps {
  agent: ChatAgentIdentity;
  title: React.ReactNode;
  subtitle?: React.ReactNode;
  subtitleTitle?: string;
  badge?: React.ReactNode;
  actions?: React.ReactNode;
  // Wraps the identity block, e.g. in a Link to the agent's activity page.
  renderIdentity?: (identity: React.ReactNode) => React.ReactNode;
}

export function ChatHeader({
  agent,
  title,
  subtitle,
  subtitleTitle,
  badge,
  actions,
  renderIdentity,
}: ChatHeaderProps) {
  const identity = (
    <div className="flex min-w-0 items-center gap-3">
      <AgentAvatar name={agent.name} src={agent.avatarUrl} className="h-8 w-8" />
      <div className="min-w-0">
        <div className="flex items-center gap-2">
          <h1 className="truncate text-sm font-semibold">{title}</h1>
          {badge}
        </div>
        {subtitle && (
          <p className="truncate text-xs text-muted-foreground" title={subtitleTitle}>
            {subtitle}
          </p>
        )}
      </div>
    </div>
  );
  return (
    <header className="flex h-14 shrink-0 items-center gap-2 border-b px-4 md:gap-3">
      <ChatSidebarTrigger />
      {renderIdentity ? renderIdentity(identity) : identity}
      {actions && <div className="ml-auto flex shrink-0 items-center gap-2">{actions}</div>}
    </header>
  );
}

function ChatErrorBanner({
  message,
  onDismiss,
}: {
  message: string;
  onDismiss: () => void;
}) {
  return (
    <div className="mx-auto mt-3 flex w-full max-w-3xl items-center gap-2 rounded-lg border border-destructive/40 bg-destructive/5 px-3 py-2 text-sm text-destructive">
      <AlertCircle className="h-4 w-4 shrink-0" />
      <span className="flex-1">{message}</span>
      <button
        type="button"
        onClick={onDismiss}
        className="rounded p-0.5 transition-colors hover:bg-destructive/10"
        title="Dismiss"
      >
        <X className="h-4 w-4" />
        <span className="sr-only">Dismiss</span>
      </button>
    </div>
  );
}

interface ChatPaneProps {
  header: React.ReactNode;
  // From useStickToBottom; pages with their own scroll logic pass just `ref`.
  scroller: Pick<StickToBottom, "ref"> & Partial<Omit<StickToBottom, "ref">>;
  error?: string | null;
  onDismissError?: () => void;
  footer: React.ReactNode;
  children: React.ReactNode;
}

// Full-height chat column: compact header, a scrolling message area centred
// in a reading-width column, and the composer pinned at the bottom, with a
// "jump to latest" button while the user is scrolled up.
export function ChatPane({
  header,
  scroller: { ref, onScroll, isAtBottom, scrollToBottom },
  error,
  onDismissError,
  footer,
  children,
}: ChatPaneProps) {
  const showJump = !!scrollToBottom && isAtBottom === false;
  return (
    <div className="flex min-w-0 flex-1 flex-col">
      {header}
      {error && (
        <div className="px-4">
          <ChatErrorBanner message={error} onDismiss={() => onDismissError?.()} />
        </div>
      )}
      <div ref={ref} onScroll={onScroll} className="flex-1 overflow-y-auto">
        <div className="mx-auto flex min-h-full w-full max-w-3xl flex-col gap-6 px-4 py-6">
          {children}
        </div>
      </div>
      <div className="relative shrink-0 px-4 pb-4 pt-2">
        {showJump && (
          <button
            type="button"
            onClick={() => scrollToBottom("smooth")}
            className="absolute -top-10 left-1/2 inline-flex h-8 w-8 -translate-x-1/2 items-center justify-center rounded-full border bg-background text-muted-foreground shadow-sm transition-colors hover:text-foreground"
            title="Jump to latest"
          >
            <ArrowDown className="h-4 w-4" />
            <span className="sr-only">Jump to latest</span>
          </button>
        )}
        <div className="mx-auto w-full max-w-3xl">{footer}</div>
      </div>
    </div>
  );
}

// Centred placeholder for an empty conversation.
export function ChatEmptyState({
  agent,
  title,
  description,
  children,
}: {
  agent: ChatAgentIdentity;
  title: React.ReactNode;
  description?: React.ReactNode;
  children?: React.ReactNode;
}) {
  return (
    <div className="flex flex-1 flex-col items-center justify-center py-10 text-center">
      <AgentAvatar name={agent.name} src={agent.avatarUrl} className="mb-4 h-12 w-12" />
      <p className="text-lg font-semibold">{title}</p>
      {description && (
        <p className="mt-1 max-w-md whitespace-pre-wrap text-sm text-muted-foreground">
          {description}
        </p>
      )}
      {children}
    </div>
  );
}
