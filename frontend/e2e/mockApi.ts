import type { Page, Route } from "@playwright/test";

import type { ChatMessage, ChatMessagesResponse } from "@/types/chat";

import * as data from "./fixtures/data";
import llms from "./fixtures/llms.json";
import tools from "./fixtures/tools.json";

// The browser calls the backend directly (NEXT_PUBLIC_API_BASE_URL, e.g.
// http://localhost:8000) or through the dev server's /api rewrite. Globs,
// unlike a predicate, let the browser skip routing for every other request.
const API_ORIGINS = ["http://localhost:8000", "http://127.0.0.1:8000"];
const PROXY_PREFIX = "/api";

// A single page of a cursor-paginated list.
const cursorPage = <T>(data: T[]) => ({ data, has_more: false, next_cursor: null });
// The API returns messages newest first.
export const messages = (items: ChatMessage[]): ChatMessagesResponse =>
  cursorPage([...items].reverse());

// Stand-in for every toolset icon the API serves under /tools/.
const TOOL_ICON =
  '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16"><rect width="16" height="16" rx="4" fill="#a1a1aa"/></svg>';

const findAgent = (id: string) => data.agents.find((a) => a.id === id);

type Handler = (m: RegExpMatchArray) => unknown;
const value = (body: unknown): Handler => () => body;

// GET routes: each handler gets the path's regex match and returns the JSON
// body, or undefined for a 404.
const GET_ROUTES: Array<[RegExp, Handler]> = [
  [/^\/metadata\/tools$/, value(tools)],
  [/^\/metadata\/llms$/, value(llms)],
  [/^\/public\/agents$/, value(data.agents.slice(0, 2))],
  [/^\/lead\/info$/, value(data.lead)],
  [/^\/lead\/channel\/default$/, value({ default_channel: null, default_channel_chat_id: null })],
  [/^\/lead\/chats$/, value(data.leadChats)],
  [/^\/lead\/channels$/, value([])],
  [/^\/lead\/chats\/([^/]+)\/messages$/, (m) =>
    messages(m[1] === "lead-chat-1" ? data.leadMessages : [])],
  [/^\/agents$/, value(data.agents)],
  [/^\/agents\/([^/]+)$/, (m) => findAgent(m[1])],
  [/^\/agents\/([^/]+)\/editable$/, (m) => findAgent(m[1])],
  [/^\/agents\/([^/]+)\/chats$/, (m) => data.agentChats.filter((c) => c.agent_id === m[1])],
  [/^\/agents\/([^/]+)\/chats\/([^/]+)\/messages$/, (m) =>
    messages(m[2] === "agent-chat-1" ? data.agentMessages : [])],
  [/^\/subscriptions$/, value([])],
  [/^\/skills$/, value([])],
  [/^\/wallets$/, value([])],
  [/^\/autonomous$/, value(data.tasks)],
  [/^\/autonomous\/([^/]+)$/, (m) => data.tasks.find((t) => t.id === m[1])],
  [/^\/autonomous\/([^/]+)\/executions$/, (m) =>
    cursorPage(data.taskExecutions.filter((e) => e.task_id === m[1]))],
  [/^\/posts$/, value(data.posts)],
  [/^\/posts\/([^/]+)$/, (m) => data.posts.find((p) => p.id === m[1])],
  [/^\/activities$/, value(data.activities)],
];

// Serves every backend request from fixtures. Requests without a fixture
// get a 404 and are returned so the test can fail on them: a page silently
// rendering an error state would otherwise end up in the baseline.
export async function mockApi(p: Page, appOrigin: string): Promise<string[]> {
  const unmatched: string[] = [];
  const serve = (route: Route, pathname: string) => {
    const req = route.request();
    if (req.method() === "GET") {
      if (pathname.startsWith("/tools/")) {
        return route.fulfill({ contentType: "image/svg+xml", body: TOOL_ICON });
      }
      for (const [pattern, handler] of GET_ROUTES) {
        const m = pathname.match(pattern);
        if (!m) continue;
        const json = handler(m);
        if (json !== undefined) return route.fulfill({ json });
        break;
      }
    }
    unmatched.push(`${req.method()} ${pathname}`);
    return route.fulfill({ status: 404, json: { detail: "No fixture" } });
  };
  for (const origin of API_ORIGINS) {
    await p.route(`${origin}/**`, (route) =>
      serve(route, new URL(route.request().url()).pathname));
  }
  await p.route(`${appOrigin}${PROXY_PREFIX}/**`, (route) =>
    serve(route, new URL(route.request().url()).pathname.slice(PROXY_PREFIX.length)));
  return unmatched;
}
