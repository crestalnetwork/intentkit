"use client";

import { useLayoutEffect, useRef } from "react";
import { ArrowUp, Square } from "lucide-react";

import { cn } from "@/lib/utils";

// Upper bound for the auto-growing textarea before it starts scrolling.
const MAX_HEIGHT_PX = 200;

interface ChatComposerProps {
  value: string;
  onChange: (value: string) => void;
  onSubmit: () => void;
  onStop?: () => void;
  isSending: boolean;
  placeholder?: string;
  className?: string;
}

export function ChatComposer({
  value,
  onChange,
  onSubmit,
  onStop,
  isSending,
  placeholder = "Message…",
  className,
}: ChatComposerProps) {
  const textareaRef = useRef<HTMLTextAreaElement>(null);

  // Grow with the content up to MAX_HEIGHT_PX.
  useLayoutEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, MAX_HEIGHT_PX)}px`;
  }, [value]);

  const canSend = !isSending && value.trim().length > 0;

  return (
    <form
      onSubmit={(e) => {
        e.preventDefault();
        if (canSend) onSubmit();
      }}
      className={cn(
        "flex items-end gap-2 rounded-2xl border bg-background p-2 shadow-xs transition-[color,box-shadow] focus-within:border-ring focus-within:ring-[3px] focus-within:ring-ring/20",
        className,
      )}
    >
      <textarea
        ref={textareaRef}
        rows={1}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={(e) => {
          // Don't send while an IME is composing (e.g. typing Chinese);
          // older Safari reports the committing Enter only via keyCode 229.
          if (e.nativeEvent.isComposing || e.keyCode === 229) return;
          if (e.key === "Enter" && !e.shiftKey) {
            e.preventDefault();
            if (canSend) onSubmit();
          }
        }}
        placeholder={isSending ? "Waiting for response…" : placeholder}
        aria-label="Message"
        autoFocus
        className="max-h-[200px] min-h-9 flex-1 resize-none bg-transparent px-2 py-1.5 text-sm leading-6 outline-hidden placeholder:text-muted-foreground"
      />
      {isSending && onStop ? (
        <button
          type="button"
          onClick={onStop}
          title="Stop generation"
          className="inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-foreground text-background transition-opacity hover:opacity-80"
        >
          <Square className="h-3.5 w-3.5 fill-current" />
          <span className="sr-only">Stop</span>
        </button>
      ) : (
        <button
          type="submit"
          disabled={!canSend}
          title="Send (Enter) · New line (Shift+Enter)"
          className="inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-primary text-primary-foreground transition-opacity hover:opacity-90 disabled:cursor-not-allowed disabled:opacity-30"
        >
          <ArrowUp className="h-4 w-4" />
          <span className="sr-only">Send</span>
        </button>
      )}
    </form>
  );
}
