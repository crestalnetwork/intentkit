"use client";

import { useCallback, useMemo } from "react";
import { useRouter, useSearchParams } from "next/navigation";

import { chatThreadPath, type ChatUrlTarget } from "@/lib/chatSession";

// The thread selection held in a chat page's URL (`?thread=` / `?new=true`).
// A bare URL has neither until useChatSession picks one.
export interface ChatUrl {
  threadId: string | null;
  isNew: boolean;
  navigate: (target: ChatUrlTarget, mode?: "push" | "replace") => void;
}

// Thread selection of the chat page at `basePath`, read from and written to
// its search params.
export function useChatUrl(basePath: string): ChatUrl {
  const router = useRouter();
  const searchParams = useSearchParams();
  const threadId = searchParams.get("thread") || null;
  const isNew = searchParams.get("new") === "true";

  const navigate = useCallback(
    (target: ChatUrlTarget, mode: "push" | "replace" = "replace") => {
      router[mode](chatThreadPath(basePath, target));
    },
    [router, basePath],
  );

  return useMemo(
    () => ({ threadId, isNew, navigate }),
    [threadId, isNew, navigate],
  );
}
