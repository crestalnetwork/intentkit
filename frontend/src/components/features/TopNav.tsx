"use client";

import Image from "next/image";
import Link from "next/link";
import { usePathname } from "next/navigation";
import { Menu } from "lucide-react";

import { cn } from "@/lib/utils";
import iconSvg from "@/app/icon.svg";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Button } from "@/components/ui/button";

// Each item is active when the pathname starts with any of its prefixes.
// Ten items do not fit a tablet-width bar, so the inline nav starts at `lg`
// and narrower screens get the hamburger menu.
const NAV_ITEMS = [
  { href: "/lead", label: "Lead", prefixes: ["/lead"] },
  { href: "/agents", label: "Agents", prefixes: ["/agents", "/agent/"] },
  { href: "/tasks", label: "Tasks", prefixes: ["/tasks"] },
  { href: "/timeline", label: "Timeline", prefixes: ["/timeline"] },
  { href: "/posts", label: "Posts", prefixes: ["/posts", "/post/"] },
  { href: "/discover", label: "Discover", prefixes: ["/discover"] },
  { href: "/links", label: "Links", prefixes: ["/links"] },
  { href: "/wallets", label: "Wallets", prefixes: ["/wallets"] },
  { href: "/memory", label: "Memory", prefixes: ["/memory"] },
  { href: "/skills", label: "Skills", prefixes: ["/skills"] },
];

export function TopNav() {
  const pathname = usePathname();
  const navItems = NAV_ITEMS.map((item) => ({
    ...item,
    active: item.prefixes.some((prefix) => pathname.startsWith(prefix)),
  }));

  return (
    <div className="mr-4 flex items-center">
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button variant="ghost" size="icon" className="-ml-2 lg:hidden">
            <Menu className="h-5 w-5" />
            <span className="sr-only">Open navigation</span>
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="start" className="w-48">
          {navItems.map((item) => (
            <DropdownMenuItem key={item.href} asChild>
              <Link
                href={item.href}
                className={cn(item.active && "bg-muted font-medium")}
              >
                {item.label}
              </Link>
            </DropdownMenuItem>
          ))}
        </DropdownMenuContent>
      </DropdownMenu>
      <Link className="mr-4 flex items-center gap-1" href="/">
        <Image src={iconSvg} alt="IntentKit" width={56} height={56} priority />
        <span className="hidden font-semibold tracking-tight sm:inline-block">
          IntentKit
        </span>
      </Link>
      <nav className="hidden items-center gap-1 text-sm font-medium lg:flex">
        {navItems.map((item) => (
          <Link
            key={item.href}
            href={item.href}
            className={cn(
              "rounded-md px-3 py-1.5 transition-colors",
              item.active
                ? "bg-muted text-foreground"
                : "text-muted-foreground hover:text-foreground",
            )}
          >
            {item.label}
          </Link>
        ))}
      </nav>
    </div>
  );
}
