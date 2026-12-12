"use client";

import { useEffect } from "react";

import { APP_NAME } from "@/lib/constants";

// Sets the browser tab title for client-rendered pages, which cannot
// export Next.js metadata. Passing undefined leaves the title untouched.
export function useDocumentTitle(title: string | null | undefined) {
  useEffect(() => {
    if (!title) return;
    document.title = `${title} · ${APP_NAME}`;
    return () => {
      document.title = APP_NAME;
    };
  }, [title]);
}
