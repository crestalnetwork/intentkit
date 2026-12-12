"use client";

import { useEffect, useState } from "react";
import { usePathname } from "next/navigation";

// Give up on a navigation that never lands (cancelled, errored) after this.
const STALE_AFTER_MS = 15_000;

// Thin bar at the top of the viewport while a client-side navigation is in
// flight, so a click on a slow-to-compile or slow-to-fetch page gives
// immediate feedback. Starts on same-origin link clicks that change the
// pathname and ends as soon as the pathname changes.
export function NavigationProgress() {
  const pathname = usePathname();
  const [startedFrom, setStartedFrom] = useState<string | null>(null);
  const loading = startedFrom !== null && startedFrom === pathname;

  useEffect(() => {
    // Capture phase: next/link calls preventDefault in its own handler, so
    // a bubble-phase listener could not tell its clicks from cancelled ones.
    const onClick = (e: MouseEvent) => {
      if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
        return;
      }
      const anchor = (e.target as Element | null)?.closest?.("a");
      if (!anchor || anchor.hasAttribute("download")) return;
      if (anchor.target && anchor.target !== "_self") return;
      const url = new URL(anchor.href, window.location.href);
      if (url.origin !== window.location.origin) return;
      if (url.pathname === window.location.pathname) return;
      setStartedFrom(window.location.pathname);
    };
    document.addEventListener("click", onClick, true);
    return () => document.removeEventListener("click", onClick, true);
  }, []);

  useEffect(() => {
    if (!loading) return;
    const timer = setTimeout(() => setStartedFrom(null), STALE_AFTER_MS);
    return () => clearTimeout(timer);
  }, [loading]);

  if (!loading) return null;
  return (
    <div
      role="status"
      aria-label="Loading page"
      className="pointer-events-none fixed inset-x-0 top-0 z-[100] h-0.5"
    >
      <div className="h-full animate-nav-progress bg-primary" />
    </div>
  );
}
