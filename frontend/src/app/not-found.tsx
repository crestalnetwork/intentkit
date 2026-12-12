import Link from "next/link";
import { Home, Search } from "lucide-react";

import { Button } from "@/components/ui/button";
import { ErrorState } from "@/components/features/ErrorState";

export default function NotFound() {
  return (
    <ErrorState
      icon={Search}
      tone="muted"
      title="Page not found"
      description="The page you're looking for doesn't exist or has been moved."
      actions={
        <Button asChild>
          <Link href="/">
            <Home className="mr-2 h-4 w-4" />
            Back to home
          </Link>
        </Button>
      }
    />
  );
}
