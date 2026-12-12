import { expect, test } from "@playwright/test";

import { open } from "./support";

// Each page is ready once `ready` is visible, i.e. its fixtures rendered.
// Chat pages fill the viewport exactly and scroll inside their panes.
const PAGES: Array<{ name: string; path: string; ready: string; chat?: boolean }> = [
  { name: "lead-chat", path: "/lead?thread=lead-chat-1", ready: "Updated: SOL is on the watch list", chat: true },
  { name: "lead-empty", path: "/lead?new=true", ready: "Ask the team lead", chat: true },
  { name: "lead-channels", path: "/lead/channels", ready: "Chat with your lead from", chat: true },
  { name: "agents", path: "/agents", ready: "Release Scribe" },
  { name: "agent-chat", path: "/agent/market-analyst?thread=agent-chat-1", ready: "Depth on WETH/USDC", chat: true },
  { name: "agent-empty", path: "/agent/riddle-artist?new=true", ready: "Creates riddles", chat: true },
  { name: "agent-tasks", path: "/agent/market-analyst/tasks", ready: "Weekly market brief", chat: true },
  { name: "agent-edit", path: "/agent/market-analyst/edit", ready: "Display name of the agent" },
  { name: "tasks", path: "/tasks", ready: "Weekly market brief" },
  { name: "task-detail", path: "/tasks/t1", ready: "Posted the weekly market brief." },
  { name: "posts", path: "/posts", ready: "Five things to read this morning" },
  { name: "timeline", path: "/timeline", ready: "Posted today's digest" },
];

for (const { name, path, ready, chat } of PAGES) {
  test(name, async ({ page, baseURL }) => {
    const unmatched = await open(page, baseURL, path, ready);
    if (chat) {
      const overflow = await page.evaluate(
        () => document.documentElement.scrollHeight - window.innerHeight,
      );
      expect(overflow, "chat page must not scroll as a whole").toBe(0);
    }
    expect(unmatched, "requests without a fixture").toEqual([]);
    await expect(page).toHaveScreenshot(`${name}.png`, { fullPage: true });
  });
}

// Narrow-screen-only controls: the chat list drawer and the nav menu.
test.describe("mobile", () => {
  test.skip(({ isMobile }) => !isMobile, "only rendered on narrow screens");

  test("chat drawer", async ({ page, baseURL }) => {
    const unmatched = await open(page, baseURL, "/lead?thread=lead-chat-1", "Updated: SOL is on the watch list");
    await page.getByRole("button", { name: "Show chats" }).click();
    const drawer = page.getByRole("dialog", { name: "Chats" });
    await expect(drawer.getByText("Weekly market brief agent")).toBeVisible();
    await expect(page).toHaveScreenshot("chat-drawer.png");
    // Picking a thread closes the drawer.
    await drawer.getByText("Schedule the release notes task").click();
    await expect(drawer).toBeHidden();
    await expect(page).toHaveURL(/thread=lead-chat-2$/);
    // So does going back to the previous thread.
    await page.getByRole("button", { name: "Show chats" }).click();
    await expect(drawer).toBeVisible();
    await page.goBack();
    await expect(drawer).toBeHidden();
    await expect(page).toHaveURL(/thread=lead-chat-1$/);
    expect(unmatched, "requests without a fixture").toEqual([]);
  });

  test("nav menu", async ({ page, baseURL }) => {
    const unmatched = await open(page, baseURL, "/agents", "Release Scribe");
    await page.getByRole("button", { name: "Open navigation" }).click();
    await expect(page.getByRole("menuitem", { name: "Tasks" })).toBeVisible();
    await expect(page).toHaveScreenshot("nav-menu.png");
    expect(unmatched, "requests without a fixture").toEqual([]);
  });
});
