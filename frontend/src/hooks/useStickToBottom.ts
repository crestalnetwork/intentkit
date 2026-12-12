"use client";

import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";

// Distance from the bottom (px) that still counts as "at the bottom".
const BOTTOM_THRESHOLD_PX = 80;

// Keeps a scroll container pinned to the bottom while new content arrives,
// but only if the user is already there: scrolling up to read history pauses
// the auto-scroll until they come back (or call `scrollToBottom`).
//
// `content` is whatever changes when content is appended (e.g. the message
// list); `resetKey` (e.g. the thread id) re-pins on switching conversations.
export function useStickToBottom(
  content: unknown,
  resetKey?: unknown,
) {
  const ref = useRef<HTMLDivElement>(null);
  const pinnedRef = useRef(true);
  // True while our own smooth scroll is animating; its intermediate scroll
  // events must not be read as the user scrolling away.
  const autoScrollingRef = useRef(false);
  const lastScrollTopRef = useRef(0);
  const [isAtBottom, setIsAtBottom] = useState(true);

  const onScroll = useCallback(() => {
    const el = ref.current;
    if (!el) return;
    const atBottom =
      el.scrollHeight - el.scrollTop - el.clientHeight < BOTTOM_THRESHOLD_PX;
    if (autoScrollingRef.current) {
      // Moving up mid-animation means the user took over the scroll.
      const userScrolledUp = el.scrollTop < lastScrollTopRef.current;
      lastScrollTopRef.current = el.scrollTop;
      if (!atBottom && !userScrolledUp) return;
      autoScrollingRef.current = false;
    }
    pinnedRef.current = atBottom;
    setIsAtBottom(atBottom);
  }, []);

  const scrollToBottom = useCallback((behavior: ScrollBehavior = "auto") => {
    const el = ref.current;
    pinnedRef.current = true;
    autoScrollingRef.current = behavior === "smooth";
    lastScrollTopRef.current = el?.scrollTop ?? 0;
    if (el) el.scrollTo({ top: el.scrollHeight, behavior });
  }, []);

  // Declared before the content effect so a combined change re-pins first.
  useLayoutEffect(() => {
    pinnedRef.current = true;
  }, [resetKey]);

  useLayoutEffect(() => {
    const el = ref.current;
    if (el && pinnedRef.current) el.scrollTop = el.scrollHeight;
  }, [content]);

  // Images and attachments grow the content after they load, without any
  // `content` change; follow that growth while pinned. Re-attached on content
  // changes because the container may mount after the hook (loading states).
  useEffect(() => {
    const el = ref.current;
    const inner = el?.firstElementChild;
    if (!el || !inner) return;
    const observer = new ResizeObserver(() => {
      if (pinnedRef.current) el.scrollTop = el.scrollHeight;
    });
    observer.observe(inner);
    return () => observer.disconnect();
  }, [content, resetKey]);

  return { ref, onScroll, isAtBottom, scrollToBottom };
}

export type StickToBottom = ReturnType<typeof useStickToBottom>;
