"use client";

import { cn } from "@/lib/utils";
import { ImageAttachment } from "@/components/features/ImageAttachment";
import { VideoAttachment } from "@/components/features/VideoAttachment";
import type { ChatMessageAttachment } from "@/types/chat";

const UI_ATTACHMENT_TYPES = new Set(["card", "choice", "image", "video"]);

function isUIAttachment(att: ChatMessageAttachment): boolean {
  return UI_ATTACHMENT_TYPES.has(att.type);
}

const optionLabels: Record<string, string> = { a: "A.", b: "B.", c: "C." };

function CardAttachment({ att }: { att: ChatMessageAttachment }) {
  const json = att.json as Record<string, string> | undefined;
  const isClickable = !!att.url;
  const card = (
    <div
      className={cn(
        "max-w-sm overflow-hidden rounded-xl border bg-card transition-shadow",
        isClickable && "cursor-pointer hover:shadow-md",
      )}
    >
      {json?.image_url && (
        // eslint-disable-next-line @next/next/no-img-element
        <img
          src={json.image_url}
          alt={json?.title || "Card image"}
          className="h-40 w-full object-cover"
        />
      )}
      <div className="p-3">
        <div className="flex items-center justify-between gap-2">
          <h4 className="text-sm font-medium">{json?.title}</h4>
          {json?.label && (
            <span className="shrink-0 rounded bg-muted px-2 py-0.5 text-xs text-muted-foreground">
              {json.label}
            </span>
          )}
        </div>
        {json?.description && (
          <p className="mt-1 text-xs text-muted-foreground">
            {json.description}
          </p>
        )}
      </div>
    </div>
  );
  if (!isClickable) return card;

  const url = att.url!;
  return (
    <a href={url} {...(isExternalUrl(url) ? { target: "_blank", rel: "noopener noreferrer" } : {})}>
      {card}
    </a>
  );
}

// Absolute http(s) URL on another origin; malformed URLs count as internal
// rather than throwing and taking the whole transcript down.
function isExternalUrl(url: string): boolean {
  if (!/^https?:\/\//i.test(url)) return false;
  try {
    return new URL(url).origin !== window.location.origin;
  } catch {
    return false;
  }
}

function ChoiceAttachment({
  att,
  onSendMessage,
}: {
  att: ChatMessageAttachment;
  onSendMessage: (message: string) => void;
}) {
  const options = att.json as Record<
    string,
    { title: string; content: string }
  > | null;
  if (!options) return null;
  return (
    <div className="space-y-2">
      {Object.entries(options).map(([key, opt]) => (
        <button
          key={key}
          type="button"
          className="w-full cursor-pointer rounded-xl border bg-card p-3 text-left transition-colors hover:bg-muted"
          onClick={() => onSendMessage(opt.title)}
        >
          <div className="text-sm font-medium">
            {optionLabels[key] || `${key.toUpperCase()}.`} {opt.title}
          </div>
          <div className="text-xs text-muted-foreground">{opt.content}</div>
        </button>
      ))}
    </div>
  );
}

// Renders the UI attachments of a message (nothing if it has none). Without
// `onSendMessage` (e.g. a read-only transcript) choice prompts are hidden,
// since they can't be answered.
export function AttachmentList({
  attachments,
  onSendMessage,
  className,
}: {
  attachments?: ChatMessageAttachment[];
  onSendMessage?: (message: string) => void;
  className?: string;
}) {
  const uiAttachments = (attachments ?? []).filter(
    (att) => isUIAttachment(att) && (att.type !== "choice" || !!onSendMessage),
  );
  if (uiAttachments.length === 0) return null;
  return (
    <div className={cn("space-y-2", className)}>
      {uiAttachments.map((att, i) => (
        <div key={i}>
          {att.lead_text && <p className="mb-3 mt-2 text-sm">{att.lead_text}</p>}
          {att.type === "card" && <CardAttachment att={att} />}
          {att.type === "choice" && onSendMessage && (
            <ChoiceAttachment att={att} onSendMessage={onSendMessage} />
          )}
          {att.type === "image" && <ImageAttachment att={att} />}
          {att.type === "video" && <VideoAttachment att={att} />}
        </div>
      ))}
    </div>
  );
}
