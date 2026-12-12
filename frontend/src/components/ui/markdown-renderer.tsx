"use client";

import { memo, useRef, useState } from "react";
import { Check, Copy } from "lucide-react";
import dynamic from "next/dynamic";
import type { Components } from "react-markdown";
import remarkGfm from "remark-gfm";
import remarkBreaks from "remark-breaks";
import { useCopyToClipboard } from "@/hooks/useCopyToClipboard";

// Lazy load ReactMarkdown (with the syntax highlighter) to avoid build
// issues with static export and keep it out of the pages' main bundles.
const ReactMarkdown = dynamic(() => import("./markdown-core"), { ssr: false });

// Common image file extensions for auto-preview (matched against URL pathname)
const IMAGE_EXTENSIONS = /\.(jpg|jpeg|png|webp|gif|bmp|ico|avif)$/i;

// Check if a URL points to an image based on its pathname
function isImageUrl(url: string): boolean {
  try {
    const pathname = new URL(url).pathname;
    return IMAGE_EXTENSIONS.test(pathname);
  } catch {
    return IMAGE_EXTENSIONS.test(url);
  }
}

// Check if a URL is an external http(s) link
function isExternalUrl(url: string): boolean {
  return /^https?:\/\//i.test(url);
}

interface MarkdownRendererProps {
  children: string;
  className?: string;
  components?: Components;
  enableBreaks?: boolean;
}

// Image preview component with error fallback using React state
function ImagePreview({ href, alt }: { href: string; alt: string }) {
  const [failed, setFailed] = useState(false);

  if (failed) {
    return (
      <a href={href} target="_blank" rel="noopener noreferrer">
        {alt || href}
      </a>
    );
  }

  return (
    <a href={href} target="_blank" rel="noopener noreferrer">
      {/* eslint-disable-next-line @next/next/no-img-element */}
      <img
        src={href}
        alt={alt}
        className="max-w-full max-h-80 rounded-md my-1 object-contain"
        loading="lazy"
        onError={() => setFailed(true)}
      />
    </a>
  );
}

// Fenced code block with a copy button; reads the rendered text on click so
// it copies exactly what is shown.
function CodeBlock(props: React.ComponentProps<"pre">) {
  const preRef = useRef<HTMLPreElement>(null);
  const { copied, copy } = useCopyToClipboard();
  return (
    <div className="group/code relative">
      <pre ref={preRef} {...props} />
      <button
        type="button"
        onClick={() => void copy(preRef.current?.innerText ?? "")}
        className="absolute right-2 top-2 inline-flex h-7 w-7 items-center justify-center rounded-md bg-white/10 text-zinc-300 opacity-0 transition-opacity hover:bg-white/20 hover:text-white focus-visible:opacity-100 group-hover/code:opacity-100 [@media(hover:none)]:opacity-100"
        title={copied ? "Copied" : "Copy code"}
      >
        {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
        <span className="sr-only">Copy code</span>
      </button>
    </div>
  );
}

// Default components with image preview for URLs and safe link handling
const defaultComponents: Components = {
  pre: ({ node, ...props }) => <CodeBlock {...props} />,
  img: ({ src, alt, ...props }) => (
    // eslint-disable-next-line @next/next/no-img-element
    <img
      src={src}
      alt={alt || ""}
      className="max-w-full max-h-80 rounded-md my-1 object-contain"
      loading="lazy"
      {...props}
    />
  ),
  a: ({ href, children, ...props }) => {
    // Auto-preview: if the URL points to a common image, render as image preview
    if (href && isImageUrl(href)) {
      const alt = typeof children === "string" ? children : href;
      return <ImagePreview href={href} alt={alt} />;
    }
    // Only open external http(s) links in new tab
    if (href && isExternalUrl(href)) {
      return (
        <a href={href} target="_blank" rel="noopener noreferrer" {...props}>
          {children}
        </a>
      );
    }
    return (
      <a href={href} {...props}>
        {children}
      </a>
    );
  },
};

// Memoized: chat pages re-render on every composer keystroke, and re-parsing
// every message's markdown each time makes typing lag in long threads.
export const MarkdownRenderer = memo(function MarkdownRenderer({
  children,
  className,
  components,
  enableBreaks = false,
}: MarkdownRendererProps) {
  const plugins = enableBreaks ? [remarkGfm, remarkBreaks] : [remarkGfm];
  return (
    <div className={className}>
      <ReactMarkdown
        remarkPlugins={plugins}
        components={{ ...defaultComponents, ...components }}
      >
        {children}
      </ReactMarkdown>
    </div>
  );
});
