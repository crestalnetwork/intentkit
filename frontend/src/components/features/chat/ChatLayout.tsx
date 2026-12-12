"use client";

import { createContext, useContext, useEffect, useMemo, useState } from "react";
import { PanelLeft } from "lucide-react";

import { Button } from "@/components/ui/button";

interface ChatSidebarState {
  open: boolean;
  setOpen: (open: boolean) => void;
}

// Outside a ChatLayout the drawer simply never opens.
const ChatSidebarContext = createContext<ChatSidebarState>({
  open: false,
  setOpen: () => {},
});

// Mobile drawer state of the ChatSidebar rendered inside the nearest ChatLayout.
export function useChatSidebar() {
  return useContext(ChatSidebarContext);
}

// Tailwind's `md`, where the sidebar switches from drawer to inline.
const INLINE_SIDEBAR_QUERY = "(min-width: 48rem)";

// Full-height two-column chat page: the sidebar slot is shown inline from
// `md` up; below it ChatSidebar renders as a drawer opened by a
// ChatSidebarTrigger.
export function ChatLayout({
  sidebar,
  children,
}: {
  sidebar: React.ReactNode;
  children: React.ReactNode;
}) {
  const [open, setOpen] = useState(false);
  const state = useMemo(() => ({ open, setOpen }), [open]);

  // A drawer left open while the viewport grows past `md` would keep its
  // overlay and scroll lock over the inline layout; back/forward moves to
  // another conversation, which the drawer would hide.
  useEffect(() => {
    const mq = window.matchMedia(INLINE_SIDEBAR_QUERY);
    const onChange = () => mq.matches && setOpen(false);
    const close = () => setOpen(false);
    mq.addEventListener("change", onChange);
    window.addEventListener("popstate", close);
    return () => {
      mq.removeEventListener("change", onChange);
      window.removeEventListener("popstate", close);
    };
  }, []);

  return (
    <ChatSidebarContext value={state}>
      {/* Sized to the viewport below the site header. `relative overflow-clip` bounds absolutely positioned
          descendants, such as sr-only labels inside the scrolling panes, which
          would otherwise stretch the document and scroll the whole page on
          phones. */}
      <div className="relative flex h-[calc(100dvh-var(--site-header-h))] overflow-clip">
        <div className="hidden md:flex">{sidebar}</div>
        {children}
      </div>
    </ChatSidebarContext>
  );
}

// Scrolling main column for ChatLayout pages that are not a ChatPane.
export function ChatLayoutMain({ children }: { children: React.ReactNode }) {
  return <div className="min-w-0 flex-1 overflow-y-auto">{children}</div>;
}

// Opens the sidebar drawer; hidden from `md` up where the sidebar is inline.
export function ChatSidebarTrigger() {
  const { setOpen } = useChatSidebar();
  return (
    <Button
      variant="ghost"
      size="icon"
      className="-ml-2 h-8 w-8 shrink-0 md:hidden"
      onClick={() => setOpen(true)}
    >
      <PanelLeft className="h-4 w-4" />
      <span className="sr-only">Show chats</span>
    </Button>
  );
}
