interface InlineErrorProps {
  title: string;
  error?: unknown;
  // Shown when there is no error message to show (e.g. a missing resource).
  message?: string;
  children?: React.ReactNode;
}

// In-page box for a failed load; full-page errors use ErrorState.
export function InlineError({
  title,
  error,
  message = "Please try again later.",
  children,
}: InlineErrorProps) {
  return (
    <div className="rounded-lg border border-destructive/50 bg-destructive/10 p-4 text-center text-destructive">
      <p className="font-medium">{title}</p>
      <p className="mt-1 text-sm">
        {error instanceof Error ? error.message : message}
      </p>
      {children}
    </div>
  );
}

interface EmptyStateProps {
  icon: React.ComponentType<{ className?: string }>;
  title?: string;
  children: React.ReactNode;
}

// Placeholder for a list with nothing in it yet.
export function EmptyState({ icon: Icon, title, children }: EmptyStateProps) {
  return (
    <div className="flex flex-col items-center justify-center py-12 text-center text-muted-foreground">
      <Icon className="mb-4 h-12 w-12 opacity-20" />
      {title && <h3 className="text-lg font-semibold">{title}</h3>}
      <p className="text-sm">{children}</p>
    </div>
  );
}
