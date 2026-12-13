import { afterEach, describe, expect, it, vi } from "vitest";

import { agentChatSession, chatApi, leadChatSession } from "./api";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

function mockStream(body: string, splitBytes: boolean) {
  const bytes = new TextEncoder().encode(body);
  const stream = new ReadableStream({
    start(controller) {
      if (splitBytes) {
        for (const byte of bytes) controller.enqueue(Uint8Array.of(byte));
      } else {
        controller.enqueue(bytes);
      }
      controller.close();
    },
  });
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(stream)));
}

for (const [name, api] of [
  ["agent", agentChatSession("test-agent")],
  ["lead", leadChatSession],
] as const) {
  describe(name, () => {
    async function receive() {
      const messages = [];
      const { signal } = new AbortController();
      for await (const msg of api.sendMessageStream("thread", "hello", signal)) {
        messages.push(msg);
      }
      return messages;
    }

    it.each([true, false])("reads SSE events with split bytes = %s", async (split) => {
      const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
      mockStream(
        ': heartbeat\r\n\r\nevent: message\r\ndata: {"message":"你好🌍"}\r\n\r\n' +
          'event: other\ndata: {"ignored":true}\n\n' +
          'event: message\ndata: {"message":"second"}\n\n' +
          'event: message\ndata: [DONE]\n\n' +
          'event: message\ndata: {"message":"past end"}\n\n',
        split,
      );
      expect(await receive()).toEqual([{ message: "你好🌍" }, { message: "second" }]);
      expect(warn).not.toHaveBeenCalled();
    });

    it.each(['{"message":"private', "null", "{}"])("rejects invalid event %s without logging the payload", async (data) => {
      const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
      mockStream(`event: message\ndata: ${data}\n\n`, false);
      await expect(receive()).rejects.toThrow("Invalid chat stream message");
      expect(warn).not.toHaveBeenCalled();
    });

    it("accepts a final frame at EOF and multiline data", async () => {
      mockStream('event: message\ndata: {\ndata: "message":"end"}', true);
      expect(await receive()).toEqual([{ message: "end" }]);
    });

    it("surfaces the Go error response for messages and cancellation", async () => {
      vi.stubGlobal("fetch", vi.fn(async () =>
        Response.json({ error: "ChatNotFound", msg: "Chat not found" }, { status: 404 }),
      ));
      await expect(receive()).rejects.toThrow("Chat not found");
      await expect(api.cancelGeneration("thread")).rejects.toThrow("Chat not found");
      await expect(api.updateChatSummary("thread", "title")).rejects.toThrow("Chat not found");
    });
  });
}

it("keeps compatible error messages and handles a non-JSON gateway failure", async () => {
  vi.stubGlobal("fetch", vi.fn()
    .mockResolvedValueOnce(Response.json({ message: "Old error" }, { status: 422 }))
    .mockResolvedValueOnce(new Response("Bad gateway", { status: 502 })),
  );
  await expect(chatApi.createChat("agent")).rejects.toThrow("Old error");
  await expect(chatApi.createChat("agent")).rejects.toThrow("Failed to create chat: 502");
});
