import { expect, test } from "@playwright/test";

import { open } from "./support";

test.skip(({ isMobile }) => isMobile, "covered by the desktop project");

const EDIT = "/agent/market-analyst/edit";

test("section bar jumps to a section and follows the scroll", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, EDIT, "Display name of the agent");
  const nav = page.getByRole("navigation", { name: "Form sections" });
  await expect(nav.getByRole("link", { name: "Basic" })).toHaveAttribute("aria-current", "location");

  await nav.getByRole("link", { name: "Tools" }).click();
  await expect(page.getByRole("heading", { name: "Tools", exact: true })).toBeInViewport();
  await expect(nav.getByRole("link", { name: "Tools" })).toHaveAttribute("aria-current", "location");
  expect(unmatched).toEqual([]);
});

test("a rejected save brings the first invalid field into view", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, EDIT, "Display name of the agent");
  await page.getByLabel("Agent Name").fill("");
  await page.getByRole("navigation", { name: "Form sections" }).getByRole("link", { name: "Tools" }).click();
  await expect(page.getByLabel("Agent Name")).not.toBeInViewport();

  await page.getByRole("button", { name: "Save Changes" }).click();

  const name = page.getByLabel("Agent Name");
  await expect(name).toBeFocused();
  await expect(name).toBeInViewport();
  await expect(page.getByText("Agent name is required")).toBeVisible();
  await expect(
    page.getByRole("navigation", { name: "Form sections" }).getByRole("link", { name: /Basic/ }),
  ).toContainText("has errors");
  expect(unmatched).toEqual([]);
});

test("the editor accepts Go character limits without truncating emoji", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, EDIT, "Display name of the agent");
  const name = "A".repeat(49) + "🌍";
  const description = "中".repeat(1999) + "🌍";
  const patches: Record<string, unknown>[] = [];
  await page.route("**/agents/market-analyst", (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    patches.push(route.request().postDataJSON());
    return route.fulfill({ json: {} });
  });
  await page.getByLabel("Agent Name").fill(name);
  await page.locator("#description").fill(description + "X");
  const save = page.getByRole("button", { name: "Save Changes" });
  await save.click();
  await expect(page.getByText("Must be at most 2000 characters")).toBeVisible();
  expect(patches).toHaveLength(0);

  await page.locator("#description").fill(description);
  await save.click();
  await expect(page).toHaveURL(/\/agent\/market-analyst(\?|$)/);
  expect(patches).toMatchObject([{ name, description }]);
  expect(unmatched).toEqual([]);
});

test("toolset switches save the enabled toolsets", async ({ page, baseURL }) => {
  // Riddle Artist predates toolsets: its legacy image tool turns Image Generation on.
  const unmatched = await open(page, baseURL, "/agent/riddle-artist/edit", "Display name of the agent");
  const patches: Record<string, unknown>[] = [];
  await page.route("**/agents/riddle-artist", (route) => {
    if (route.request().method() !== "PATCH") return route.fallback();
    patches.push(route.request().postDataJSON());
    return route.fulfill({ json: {} });
  });
  await expect(page.getByRole("switch", { name: "Image Generation" })).toBeChecked();

  // Expanding a toolset only lists its tools.
  const video = page.getByRole("button", { name: "Video Generation" });
  await video.click();
  await expect(video).toHaveAttribute("aria-expanded", "true");
  await expect(page.getByText("Seedance 2.0 Mini", { exact: true })).toBeVisible();
  const videoSwitch = page.getByRole("switch", { name: "Video Generation" });
  await expect(videoSwitch).not.toBeChecked();
  // The input is visually hidden; users click the switch drawn by its label.
  await videoSwitch.locator("xpath=..").click();
  await expect(videoSwitch).toBeChecked();
  await expect(video).toHaveAttribute("aria-expanded", "true");

  await page.getByRole("button", { name: "Save Changes" }).click();
  await expect(page).toHaveURL(/\/agent\/riddle-artist(\?|$)/);
  expect(patches).toHaveLength(1);
  expect(patches[0].toolsets).toEqual(["image", "video"]);
  expect("tools" in patches[0]).toBe(false);
  expect(unmatched).toEqual([]);
});
