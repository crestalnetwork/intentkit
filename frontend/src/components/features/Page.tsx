"use client";

import Link from "next/link";
import { ArrowLeft } from "lucide-react";

import { cn } from "@/lib/utils";
import { useDocumentTitle } from "@/hooks/useDocumentTitle";

// Three content widths shared by every page, so switching pages never
// makes the content column jump: card grids go wide, feeds/forms/detail
// pages use the reading column, small single-purpose pages go narrow.
const WIDTHS = {
  wide: "",
  default: "max-w-3xl",
  narrow: "max-w-lg",
} as const;

type PageWidth = keyof typeof WIDTHS;

interface PageContainerProps {
  width?: PageWidth;
  className?: string;
  children: React.ReactNode;
}

export function PageContainer({
  width = "default",
  className,
  children,
}: PageContainerProps) {
  return (
    <div className="container py-8">
      <div className={cn("mx-auto w-full", WIDTHS[width], className)}>
        {children}
      </div>
    </div>
  );
}

interface PageHeaderProps {
  title: React.ReactNode;
  description?: React.ReactNode;
  actions?: React.ReactNode;
  back?: { href: string; label: string };
  // Narrow-screen control left of the back link, e.g. a sidebar toggle,
  // that hides itself from `md` up.
  mobileLeading?: React.ReactNode;
  // Browser tab title; defaults to `title` when it is a plain string.
  documentTitle?: string;
  className?: string;
}

export function PageHeader({
  title,
  description,
  actions,
  back,
  mobileLeading,
  documentTitle,
  className,
}: PageHeaderProps) {
  // Effect-based on purpose: a React 19 <title> here loses to the <title>
  // that the root layout's metadata emits first in <head>.
  useDocumentTitle(documentTitle ?? (typeof title === "string" ? title : undefined));

  return (
    <div className={cn("mb-8", className)}>
      {(back || mobileLeading) && (
        <div className={cn("mb-4 flex items-center gap-2", !back && "md:hidden")}>
          {mobileLeading}
          {back && (
            <Link
              href={back.href}
              className="inline-flex items-center gap-1.5 text-sm text-muted-foreground transition-colors hover:text-foreground"
            >
              <ArrowLeft className="h-4 w-4" />
              {back.label}
            </Link>
          )}
        </div>
      )}
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="min-w-0">
          <h1 className="text-2xl font-semibold tracking-tight">{title}</h1>
          {description && (
            <p className="mt-1 text-sm text-muted-foreground">{description}</p>
          )}
        </div>
        {actions && <div className="flex shrink-0 items-center gap-2">{actions}</div>}
      </div>
    </div>
  );
}
