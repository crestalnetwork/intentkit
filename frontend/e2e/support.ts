import { expect, type Page } from "@playwright/test";

import type { ChatMessage } from "@/types/chat";

import { NOW } from "./fixtures/data";
import { mockApi } from "./mockApi";

// Opens `path` against the mocked API with the clock frozen, once `ready` is
// visible (its fixtures rendered). Returns the requests without a fixture.
export async function open(
  page: Page,
  baseURL: string | undefined,
  path: string,
  ready: string,
) {
  await page.clock.setFixedTime(NOW);
  const unmatched = await mockApi(page, new URL(baseURL!).origin);
  await page.goto(path);
  await expect(page.getByText(ready).first()).toBeVisible();
  // Let late requests (avatars, follow-up queries) settle.
  await page.waitForLoadState("networkidle");
  return unmatched;
}

// A chat stream response body carrying `frames`.
export function sse(frames: ChatMessage[]): string {
  return frames
    .map((f) => `event: message\ndata: ${JSON.stringify(f)}\n\n`)
    .join("");
}
