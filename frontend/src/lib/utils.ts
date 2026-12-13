import { clsx, type ClassValue } from "clsx";
import { twMerge } from "tailwind-merge";

import { config } from "./config";

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}

/**
 * Resolve an image path to a full URL.
 *
 * - If the value is already an absolute URL (starts with "http"), return it as-is.
 * - Resolve object keys against the configured CDN or the single-user gateway.
 * - Returns `null` for falsy inputs so callers can safely use it in
 *   conditional rendering (e.g. `getImageUrl(agent.picture) ?? fallback`).
 */
export function getImageUrl(path: string | null | undefined): string | null {
  if (!path) return null;

  // Already an absolute URL — nothing to do.
  if (path.startsWith("http://") || path.startsWith("https://")) {
    return path;
  }

  const cdnBase = config.awsS3CdnUrl;
  if (!cdnBase) {
    // The published image uses the same-origin /static/ bucket on every page.
    return path.startsWith("/") ? path : `/static/${path}`;
  }

  // Avoid double slashes when joining.
  const base = cdnBase.endsWith("/") ? cdnBase.slice(0, -1) : cdnBase;
  const rel = path.startsWith("/") ? path.slice(1) : path;
  return `${base}/${rel}`;
}

const agentAvatarCache = new Map<string, string>();

export const cacheAgentAvatar = (
  agentId: string,
  picture?: string | null,
) => {
  if (!agentId) return;
  const resolved = getImageUrl(picture);
  if (resolved) {
    agentAvatarCache.set(agentId, resolved);
  } else {
    agentAvatarCache.delete(agentId);
  }
};

export const getCachedAgentAvatar = (agentId: string) =>
  agentAvatarCache.get(agentId) ?? null;
