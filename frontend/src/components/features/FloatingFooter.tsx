"use client";

import { usePathname } from "next/navigation";

import { config } from "@/lib/config";

// Full-viewport pages with the chat sidebar (sized to 100dvh minus the
// header) would gain a page-level scroll from an in-flow footer, so it is
// hidden there.
function isFullHeightPage(pathname: string): boolean {
  if (pathname === "/lead" || pathname.startsWith("/lead/")) return true;
  if (pathname === "/agent/new") return false;
  return /^\/agent\/[^/]+(\/(activities|posts|tasks))?$/.test(pathname);
}

// Version line below the page content. In normal flow (not fixed) so it never
// covers page content.
export function FloatingFooter() {
  const pathname = usePathname();
  if (isFullHeightPage(pathname)) return null;
  return (
    <footer className="container py-3 text-[10px] text-muted-foreground/50">
      IntentKit {config.version} &copy; {new Date().getFullYear()} Crestal
    </footer>
  );
}
