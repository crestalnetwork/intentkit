import { expect, test } from "@playwright/test";

import { agents } from "./fixtures/data";
import { open } from "./support";

// Task actions shared by the task list and detail pages.
test.skip(({ isMobile }) => isMobile, "covered by the desktop project");

// Matches the backend whether called directly or through the /api rewrite.
const TASK = "**/autonomous/t1";

test("task menu edits and toggles a task", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/tasks", "Weekly market brief");
  const patches: unknown[] = [];
  await page.route(TASK, (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    patches.push(route.request().postDataJSON());
    return route.fulfill({ json: {} });
  });
  const menu = page.getByRole("button", { name: "Task actions" }).first();

  await menu.click();
  await page.getByRole("menuitem", { name: "Edit" }).click();
  const dialog = page.getByRole("alertdialog", { name: "Edit Autonomous Task" });
  await expect(dialog.getByLabel("Name")).toHaveValue("Weekly market brief");
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toBeHidden();

  await menu.click();
  await page.getByRole("menuitem", { name: "Disable" }).click();
  const confirm = page.getByRole("alertdialog", { name: "Are you sure?" });
  await expect(confirm).toContainText('disable the task "Weekly market brief"');
  await confirm.getByRole("button", { name: "Confirm" }).click();
  await expect(confirm).toBeHidden();
  expect(patches).toEqual([{ enabled: false }]);
  expect(unmatched).toEqual([]);
});

test("deleting a task from its page returns to the list", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/tasks/t1", "Posted the weekly market brief.");
  let deleted = false;
  await page.route(TASK, (route) => {
    if (route.request().method() !== "DELETE") return route.fallback();
    deleted = true;
    return route.fulfill({ status: 204 });
  });

  await page.getByRole("button", { name: "Task actions" }).click();
  await expect(page.getByRole("menuitem", { name: "View Runs" })).toBeHidden();
  await page.getByRole("menuitem", { name: "Delete" }).click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();

  await expect(page).toHaveURL(/\/tasks$/);
  expect(deleted).toBe(true);
  expect(unmatched).toEqual([]);
});

test("agent tasks page hides task actions for agents you can't edit", async ({
  page,
  baseURL,
}) => {
  const path = "/agent/market-analyst/tasks";
  const unmatched = await open(page, baseURL, path, "Weekly market brief");
  const menu = page.getByRole("button", { name: "Task actions" });
  await expect(menu).toBeVisible();

  const agent = agents.find((a) => a.id === "market-analyst")!;
  await page.route("**/agents/market-analyst", (route) =>
    route.fulfill({ json: { ...agent, owner: "someone-else" } }),
  );
  await page.reload();
  await expect(page.getByText("Weekly market brief")).toBeVisible();
  await expect(menu).toBeHidden();
  await expect(page.getByRole("button", { name: "New Task" })).toBeHidden();
  expect(unmatched).toEqual([]);
});
