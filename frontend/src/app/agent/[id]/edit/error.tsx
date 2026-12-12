"use client";

import { useEffect } from "react";
import Link from "next/link";
import { AlertCircle, ArrowLeft, RotateCcw } from "lucide-react";

import { Button } from "@/components/ui/button";
import { ErrorState } from "@/components/features/ErrorState";

export default function AgentEditError({
  error,
  reset,
}: {
  error: Error & { digest?: string };
  reset: () => void;
}) {
  useEffect(() => {
    console.error("Agent edit page error:", error);
  }, [error]);

  return (
    <ErrorState
      icon={AlertCircle}
      title="Failed to load agent"
      description={error.message || "The agent could not be found or an error occurred while loading."}
      actions={
        <>
          <Button variant="outline" onClick={() => reset()}>
            <RotateCcw className="mr-2 h-4 w-4" />
            Try again
          </Button>
          <Button asChild>
            <Link href="/agents">
              <ArrowLeft className="mr-2 h-4 w-4" />
              Back to Agents
            </Link>
          </Button>
        </>
      }
    />
  );
}
