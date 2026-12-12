import { expect, test } from "@playwright/test";

import { open } from "./support";

test.skip(({ isMobile }) => isMobile, "covered by the desktop project");

test("theme toggle switches to dark and remembers it", async ({ page, baseURL }) => {
  const unmatched = await open(page, baseURL, "/agents", "Release Scribe");
  const html = page.locator("html");
  await expect(html).not.toHaveClass(/\bdark\b/);

  await page.getByRole("button", { name: "Theme" }).click();
  await page.getByRole("menuitemradio", { name: "Dark" }).click();
  await expect(html).toHaveClass(/\bdark\b/);

  await page.reload();
  await expect(html).toHaveClass(/\bdark\b/);
  expect(unmatched).toEqual([]);
});
