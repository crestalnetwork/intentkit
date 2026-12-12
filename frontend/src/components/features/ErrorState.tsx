import { cn } from "@/lib/utils";

interface ErrorStateProps {
  icon: React.ComponentType<{ className?: string }>;
  title: string;
  description: React.ReactNode;
  // Error variant tints the icon red; "muted" is for not-found style states.
  tone?: "error" | "muted";
  actions?: React.ReactNode;
}

// Centred full-page state for errors and missing pages.
export function ErrorState({
  icon: Icon,
  title,
  description,
  tone = "error",
  actions,
}: ErrorStateProps) {
  return (
    <div className="container flex min-h-[60vh] flex-col items-center justify-center py-10">
      <div className="mx-auto max-w-md text-center">
        <div
          className={cn(
            "mx-auto mb-6 flex h-14 w-14 items-center justify-center rounded-full",
            tone === "error" ? "bg-destructive/10" : "bg-muted",
          )}
        >
          <Icon
            className={cn(
              "h-6 w-6",
              tone === "error" ? "text-destructive" : "text-muted-foreground",
            )}
          />
        </div>
        <h1 className="mb-2 text-2xl font-semibold tracking-tight">{title}</h1>
        <p className="mb-6 text-sm text-muted-foreground">{description}</p>
        {actions && <div className="flex justify-center gap-3">{actions}</div>}
      </div>
    </div>
  );
}
