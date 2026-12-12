"use client";

import { Fragment, memo } from "react";
import { Check, Copy } from "lucide-react";

import { cn } from "@/lib/utils";
import { MarkdownRenderer } from "@/components/ui/markdown-renderer";
import { AgentAvatar } from "@/components/features/AgentAvatar";
import { ChatTimeSeparator } from "@/components/features/ChatTimeSeparator";
import { ThinkingBlock } from "@/components/features/ThinkingBlock";
import { ToolCallBadgeList } from "@/components/features/ToolCallBadge";
import { AttachmentList } from "@/components/features/chat/ChatAttachments";
import { useCopyToClipboard } from "@/hooks/useCopyToClipboard";
import { formatExactTime, shouldShowTimeSeparator } from "@/lib/chatTime";
import type { UIMessage } from "@/types/chat";

export const chatProseClass =
  "prose prose-sm prose-zinc dark:prose-invert max-w-none wrap-break-word leading-relaxed [&>*:first-child]:mt-0 [&>*:last-child]:mb-0";

export interface ChatAgentIdentity {
  name: string;
  avatarUrl?: string | null;
}

function CopyButton({ text }: { text: string }) {
  const { copied, copy } = useCopyToClipboard();
  return (
    <button
      type="button"
      onClick={() => void copy(text)}
      className="inline-flex h-7 w-7 items-center justify-center rounded-md text-muted-foreground transition-colors hover:bg-muted hover:text-foreground"
      title={copied ? "Copied" : "Copy"}
    >
      {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
      <span className="sr-only">Copy message</span>
    </button>
  );
}

// Indent that lines thinking/tool rows up with agent text (avatar + gap).
const AGENT_INDENT = "pl-10";

interface ChatMessageItemProps {
  msg: UIMessage;
  agent: ChatAgentIdentity;
  // Omit for read-only transcripts: choice prompts are then hidden.
  onSendMessage?: (text: string) => void;
}

function ChatMessageItemImpl({
  msg,
  agent,
  onSendMessage,
}: ChatMessageItemProps) {
  if (msg.role === "system") {
    return (
      <div className="flex justify-center">
        <span
          className={cn(
            "rounded-full px-3 py-1 text-xs",
            msg.errorType
              ? "bg-destructive/10 text-destructive"
              : "bg-muted text-muted-foreground",
          )}
        >
          {msg.content}
        </span>
      </div>
    );
  }

  if (msg.authorType === "thinking") {
    return (
      <div className={AGENT_INDENT}>
        <ThinkingBlock thinking={msg.content} />
      </div>
    );
  }

  if (msg.authorType === "tool") {
    return (
      <div className={cn(AGENT_INDENT, "space-y-2")}>
        {msg.toolCalls && msg.toolCalls.length > 0 && (
          <ToolCallBadgeList toolCalls={msg.toolCalls} />
        )}
        <AttachmentList attachments={msg.attachments} onSendMessage={onSendMessage} />
      </div>
    );
  }

  const time = formatExactTime(msg.timestamp);
  const attachments = (
    <AttachmentList
      attachments={msg.attachments}
      onSendMessage={onSendMessage}
      className="mb-2"
    />
  );

  if (msg.role === "user") {
    return (
      <div className="flex justify-end">
        <div
          className="max-w-[85%] rounded-2xl bg-muted px-4 py-2.5 text-sm"
          title={time}
        >
          {attachments}
          <div className="whitespace-pre-wrap wrap-break-word">{msg.content}</div>
        </div>
      </div>
    );
  }

  return (
    <>
      {msg.thinking && (
        <div className={AGENT_INDENT}>
          <ThinkingBlock thinking={msg.thinking} />
        </div>
      )}
      <div className="group flex gap-3">
        <AgentAvatar name={agent.name} src={agent.avatarUrl} className="mt-0.5" title={time} />
        <div className="min-w-0 flex-1">
          {attachments}
          <MarkdownRenderer className={chatProseClass} enableBreaks>
            {msg.content}
          </MarkdownRenderer>
          {msg.content && (
            <div className="-ml-1.5 mt-1 flex h-7 items-center opacity-0 transition-opacity focus-within:opacity-100 group-hover:opacity-100 [@media(hover:none)]:opacity-100">
              <CopyButton text={msg.content} />
            </div>
          )}
        </div>
      </div>
    </>
  );
}

// Memoized so a streaming update or a composer keystroke re-renders only the
// messages that changed. `agent` is compared by value because pages build it
// inline each render.
export const ChatMessageItem = memo(
  ChatMessageItemImpl,
  (prev, next) =>
    prev.msg === next.msg &&
    prev.onSendMessage === next.onSendMessage &&
    prev.agent.name === next.agent.name &&
    prev.agent.avatarUrl === next.agent.avatarUrl,
);

function ChatTypingIndicator({ agent }: { agent: ChatAgentIdentity }) {
  return (
    <div className="flex items-center gap-3">
      <AgentAvatar name={agent.name} src={agent.avatarUrl} />
      <div className="flex items-center gap-1">
        <span className="h-1.5 w-1.5 animate-bounce rounded-full bg-muted-foreground/60 [animation-delay:-0.3s]" />
        <span className="h-1.5 w-1.5 animate-bounce rounded-full bg-muted-foreground/60 [animation-delay:-0.15s]" />
        <span className="h-1.5 w-1.5 animate-bounce rounded-full bg-muted-foreground/60" />
      </div>
    </div>
  );
}

interface ChatMessageListProps extends Omit<ChatMessageItemProps, "msg"> {
  messages: UIMessage[];
  // Rendered instead of the list when there are no messages.
  empty: React.ReactNode;
  // Shows the typing indicator after the last message.
  isSending?: boolean;
}

// Messages with IM-style time separators between ones far apart in time.
export function ChatMessageList({
  messages,
  empty,
  isSending,
  ...itemProps
}: ChatMessageListProps) {
  return (
    <>
      {messages.length === 0
        ? empty
        : messages.map((msg, index) => (
            <Fragment key={msg.id}>
              {shouldShowTimeSeparator(
                index > 0 ? messages[index - 1].timestamp : undefined,
                msg.timestamp,
              ) && <ChatTimeSeparator date={msg.timestamp} />}
              <ChatMessageItem msg={msg} {...itemProps} />
            </Fragment>
          ))}
      {isSending && <ChatTypingIndicator agent={itemProps.agent} />}
    </>
  );
}
