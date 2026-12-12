import { describe, expect, it } from "vitest";

import type { ChatMessage, ChatThread } from "@/types/chat";

import {
  STALE_THREAD_MS,
  applyStreamMessages,
  chatThreadPath,
  latestThread,
  mergeHistory,
  pickInitialThread,
  withCancelNotice,
} from "./chatSession";

const NOW = Date.parse("2026-10-01T12:00:00Z");

function thread(id: string, msAgo: number): ChatThread {
  return {
    id,
    agent_id: "a",
    user_id: "u",
    rounds: 1,
    created_at: new Date(NOW - msAgo).toISOString(),
    updated_at: new Date(NOW - msAgo).toISOString(),
  } as ChatThread;
}

function frame(id: string, over: Partial<ChatMessage> = {}): ChatMessage {
  return {
    id,
    agent_id: "a",
    chat_id: "c",
    author_id: "a",
    author_type: "agent",
    thread_type: "web",
    message: id,
    created_at: new Date(NOW).toISOString(),
    ...over,
  };
}

const pendingCall = (id: string, callId: string) =>
  frame(id, {
    author_type: "tool",
    pending: true,
    tool_calls: [{ id: callId, name: "search", parameters: {} }],
  });
const callResult = (id: string, callId: string) =>
  frame(id, {
    author_type: "tool",
    tool_calls: [{ id: callId, name: "search", parameters: {}, success: true }],
  });

describe("pickInitialThread", () => {
  it("opens the most recently updated thread", () => {
    const threads = [thread("old", 5_000), thread("new", 1_000), thread("mid", 3_000)];
    expect(pickInitialThread(threads, NOW)).toBe("new");
    expect(latestThread(threads)?.id).toBe("new");
  });

  it("starts fresh without threads or when the latest went stale", () => {
    expect(pickInitialThread([], NOW)).toBeNull();
    expect(pickInitialThread([thread("t", STALE_THREAD_MS + 1)], NOW)).toBeNull();
    expect(pickInitialThread([thread("t", STALE_THREAD_MS - 1)], NOW)).toBe("t");
  });
});

describe("applyStreamMessages", () => {
  it("appends new frames and replaces streamed deltas in place", () => {
    const first = applyStreamMessages([], [frame("m1"), frame("m2")]);
    const next = applyStreamMessages(first, [frame("m1", { message: "m1 done" })]);
    expect(next.map((m) => m.content)).toEqual(["m1 done", "m2"]);
  });

  it("folds a tool result into the pending frame that announced it", () => {
    const shown = applyStreamMessages([], [pendingCall("p", "call-1")]);
    const next = applyStreamMessages(shown, [callResult("r", "call-1")]);
    expect(next.map((m) => m.id)).toEqual(["r"]);
  });
});

describe("mergeHistory", () => {
  const history = applyStreamMessages([], [frame("h1")]);

  it("returns the history as is without a stream", () => {
    expect(mergeHistory(history, null, "c")).toBe(history);
  });

  it("overlays a running stream, pending frames included", () => {
    const merged = mergeHistory(history, {
      sessionId: 1,
      status: "active",
      messages: [frame("s1"), pendingCall("p", "call-1")],
    }, "c");
    expect(merged.map((m) => m.id)).toEqual(["h1", "s1", "p"]);
  });

  it("drops pending frames of a finished stream", () => {
    const merged = mergeHistory(
      history,
      { sessionId: 1, status: "done", messages: [frame("s1"), pendingCall("p", "call-1")] },
      "c",
    );
    expect(merged.map((m) => m.id)).toEqual(["h1", "s1"]);
  });

  it("folds results already persisted into the stream's pending frames", () => {
    const persisted = applyStreamMessages([], [callResult("r", "call-1")]);
    const merged = mergeHistory(
      persisted,
      { sessionId: 1, status: "active", messages: [pendingCall("p", "call-1")] },
      "c",
    );
    expect(merged.map((m) => m.id)).toEqual(["r"]);
  });
});

describe("cancel notice", () => {
  it("is appended once", () => {
    const once = withCancelNotice([], "c");
    expect(withCancelNotice(once, "c")).toBe(once);
    expect(once.map((m) => m.role)).toEqual(["system"]);
  });

  it("closes the history of a cancelled stream", () => {
    const merged = mergeHistory(
      [],
      { sessionId: 1, status: "cancelled", messages: [frame("s1")] },
      "c",
    );
    expect(merged.map((m) => m.id)).toEqual(["s1", "system-cancelled-c"]);
  });
});

describe("chatThreadPath", () => {
  it("builds the URL of each selection", () => {
    expect(chatThreadPath("/lead", { threadId: "a b" })).toBe("/lead?thread=a+b");
    expect(chatThreadPath("/lead", { isNew: true })).toBe("/lead?new=true");
    expect(chatThreadPath("/lead", { threadId: null })).toBe("/lead");
  });
});
