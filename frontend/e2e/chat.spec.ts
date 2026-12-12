import { expect, test } from "@playwright/test";

import type { Chat } from "@/types/chat";

import { NOW, lead, leadChats, message } from "./fixtures/data";
import { messages } from "./mockApi";
import { open, sse } from "./support";

// Chat behavior on the lead page; the agent page shares the same session
// hook. Interaction only, so the desktop project covers it.
test.skip(({ isMobile }) => isMobile, "covered by the desktop project");

// Matches the backend whether called directly or through the /api rewrite.
const API = "**/lead/chats";
const NEW_CHAT_ID = "lead-chat-new";

const newChat: Chat = {
  id: NEW_CHAT_ID,
  agent_id: lead.id,
  user_id: "system",
  summary: "Hello lead",
  rounds: 1,
  created_at: NOW.toISOString(),
  updated_at: NOW.toISOString(),
};

test("a bare URL opens the latest thread", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/lead", "Updated: SOL is on the watch list");
  await expect(page).toHaveURL(/\?thread=lead-chat-1$/);
  expect(unmatched).toEqual([]);
});

test("the first message creates a thread and streams the reply", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/lead?new=true", "Ask the team lead");
  const sent = message({
    id: "user-1",
    chat_id: NEW_CHAT_ID,
    author_type: "web",
    message: "Hello lead",
    created_at: NOW.toISOString(),
  });
  const reply = message({
    id: "reply-1",
    chat_id: NEW_CHAT_ID,
    author_type: "agent",
    author_id: lead.id,
    message: "Hi! What should the team work on?",
    created_at: NOW.toISOString(),
  });
  let created = false;
  await page.route(API, (route) =>
    route.request().method() === "POST"
      ? ((created = true), route.fulfill({ json: newChat }))
      : route.fallback(),
  );
  await page.route(`${API}/${NEW_CHAT_ID}/messages**`, (route) =>
    route.request().method() === "POST"
      ? route.fulfill({ contentType: "text/event-stream", body: sse([reply]) })
      : // Persisted by now.
        route.fulfill({ json: messages([sent, reply]) }),
  );

  await page.getByLabel("Message").fill(sent.message);
  await page.getByRole("button", { name: "Send" }).click();

  await expect(page.getByText(reply.message)).toBeVisible();
  await expect(page).toHaveURL(new RegExp(`\\?thread=${NEW_CHAT_ID}$`));
  expect(created).toBe(true);
  // The reload after the stream keeps the user's message.
  await page.waitForLoadState("networkidle");
  await expect(page.getByText(sent.message, { exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Send" })).toBeVisible();
  expect(unmatched).toEqual([]);
});

test("stopping a generation shows the cancel notice", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/lead?thread=lead-chat-1", "Updated: SOL is on the watch list");
  let cancelled = false;
  // A stream that never answers until the page aborts it.
  await page.route(`${API}/lead-chat-1/messages**`, (route) =>
    route.request().method() === "POST" ? undefined : route.fallback(),
  );
  await page.route(`${API}/lead-chat-1/cancel`, (route) => {
    cancelled = true;
    return route.fulfill({ json: { cancelled: true } });
  });

  await page.getByLabel("Message").fill("Never mind");
  await page.getByRole("button", { name: "Send" }).click();
  await page.getByRole("button", { name: "Stop" }).click();

  await expect(page.getByText("User cancelled the conversation")).toBeVisible();
  await expect(page.getByRole("button", { name: "Send" })).toBeVisible();
  expect(cancelled).toBe(true);
  expect(unmatched).toEqual([]);
});

test("deleting the open thread moves to the latest one left", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/lead?thread=lead-chat-1", "Updated: SOL is on the watch list");
  let deleted = false;
  await page.route(`${API}/lead-chat-1`, (route) => {
    deleted = true;
    return route.fulfill({ status: 204 });
  });
  await page.route(API, (route) =>
    route.fulfill({ json: deleted ? leadChats.slice(1) : leadChats }),
  );

  const row = page.getByRole("complementary").getByText("Weekly market brief agent");
  await row.hover();
  await page.getByRole("button", { name: "Thread actions" }).first().click();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();

  await expect(page).toHaveURL(/\?thread=lead-chat-2$/);
  await expect(row).toBeHidden();
  expect(deleted).toBe(true);
  expect(unmatched).toEqual([]);
});

test("a failed send puts the draft back", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/lead?new=true", "Ask the team lead");
  await page.route(API, (route) =>
    route.request().method() === "POST"
      ? route.fulfill({ status: 500, json: { detail: "down" } })
      : route.fallback(),
  );

  await page.getByLabel("Message").fill("Try again later");
  await page.getByRole("button", { name: "Send" }).click();

  await expect(page.getByLabel("Message")).toHaveValue("Try again later");
  // The optimistic bubble is withdrawn.
  await expect(page.getByRole("paragraph").filter({ hasText: "Try again later" })).toBeHidden();
  expect(unmatched).toEqual([]);
});

type Marked = Window & { marker?: boolean };

test("an agent subpage opens threads without reloading the app", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/agent/market-analyst/tasks", "Weekly market brief");
  // A full page load would drop this marker.
  await page.evaluate(() => ((window as Marked).marker = true));

  await page.getByRole("complementary").getByText("ETH liquidity on Base").click();

  await expect(page).toHaveURL(/\/agent\/market-analyst\?thread=agent-chat-1$/);
  await expect(page.getByText("Depth on WETH/USDC").first()).toBeVisible();
  expect(await page.evaluate(() => (window as Marked).marker)).toBe(true);
  expect(unmatched).toEqual([]);
});

test("New Chat on an agent subpage starts a fresh thread", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/agent/market-analyst/tasks", "Weekly market brief");
  await page.getByRole("complementary").getByRole("button", { name: "New Chat Thread" }).click();
  await expect(page).toHaveURL(/\/agent\/market-analyst\?new=true$/);
  expect(unmatched).toEqual([]);
});
