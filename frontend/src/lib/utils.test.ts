import { afterEach, expect, it, vi } from "vitest";

afterEach(() => {
  vi.unstubAllEnvs();
  vi.resetModules();
});

it("resolves uploaded avatars through the single-user gateway on nested pages", async () => {
  vi.stubEnv("NEXT_PUBLIC_AWS_S3_CDN_URL", "");
  const { getImageUrl } = await import("./utils");
  expect(getImageUrl("avatars/one.png")).toBe("/static/avatars/one.png");
  expect(getImageUrl("/static/avatars/one.png")).toBe("/static/avatars/one.png");
  expect(getImageUrl("/logo.png")).toBe("/logo.png");
  expect(getImageUrl(null)).toBeNull();
});

it("keeps the configured CDN and absolute image URLs", async () => {
  vi.stubEnv("NEXT_PUBLIC_AWS_S3_CDN_URL", "https://cdn.example.org/files/");
  const { getImageUrl } = await import("./utils");
  expect(getImageUrl("avatars/one.png")).toBe("https://cdn.example.org/files/avatars/one.png");
  expect(getImageUrl("/avatars/two.png")).toBe("https://cdn.example.org/files/avatars/two.png");
  expect(getImageUrl("https://other.example.org/pic.png")).toBe("https://other.example.org/pic.png");
});
