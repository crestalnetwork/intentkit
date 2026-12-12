"use client";

import { useState, useEffect, useMemo } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  ArrowLeft,
  Pencil,
  MoreVertical,
  Archive,
  Bell,
  BellOff,
} from "lucide-react";
import Link from "next/link";
import { useParams, useRouter } from "next/navigation";
import { Button } from "@/components/ui/button";
import {
  cacheAgentAvatar,
  getCachedAgentAvatar,
  getImageUrl,
} from "@/lib/utils";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { agentApi, agentChatSession, subscriptionApi } from "@/lib/api";
import { ChatSidebar } from "@/components/features/ChatSidebar";
import { ChatLayout } from "@/components/features/chat/ChatLayout";
import { toast } from "@/hooks/use-toast";
import { useAgentSlugRewrite } from "@/hooks/useAgentSlugRewrite";
import { useChatSession } from "@/hooks/useChatSession";
import { useChatUrl } from "@/hooks/useChatUrl";
import { useDocumentTitle } from "@/hooks/useDocumentTitle";
import { ChatComposer } from "@/components/features/chat/ChatComposer";
import { ChatMessageList } from "@/components/features/chat/ChatMessage";
import {
  ChatEmptyState,
  ChatHeader,
  ChatPane,
} from "@/components/features/chat/ChatPane";
import { agentMetaLine, canEditAgent } from "@/lib/agentMeta";
import { useToolsetTitles } from "@/hooks/useToolCatalog";
import { InlineError } from "@/components/features/InlineState";

export default function AgentChatPage() {
  const params = useParams();
  const router = useRouter();
  const queryClient = useQueryClient();
  const agentId = params.id as string;

  const {
    data: agent,
    isLoading: isLoadingAgent,
    error: agentError,
  } = useQuery({
    queryKey: ["agent", agentId],
    queryFn: () => agentApi.getById(agentId),
    enabled: !!agentId,
  });

  useAgentSlugRewrite(agentId, agent?.slug);

  // The real agent ID for API calls (agentId from params may be a slug after URL rewrite)
  const resolvedId = agent?.id;

  const api = useMemo(
    () => (resolvedId ? agentChatSession(resolvedId) : null),
    [resolvedId],
  );
  const url = useChatUrl(`/agent/${agentId}`);
  const session = useChatSession({
    api,
    url,
  });

  // Archive dialog
  const [showArchiveDialog, setShowArchiveDialog] = useState(false);
  const [isArchiving, setIsArchiving] = useState(false);

  useEffect(() => {
    if (!agentId) return;
    cacheAgentAvatar(agentId, agent?.picture);
  }, [agentId, agent?.picture]);

  useDocumentTitle(agent?.name || agent?.id);
  const toolsets = useToolsetTitles(agent);

  // Subscription hooks must be before early returns to maintain consistent hook order
  const isPublicAgent = agent?.visibility != null && agent.visibility >= 20;
  const canEdit = canEditAgent(agent);
  const isOwnAgent = canEdit;

  const { data: subscriptions = [] } = useQuery({
    queryKey: ["subscriptions"],
    queryFn: subscriptionApi.list,
    enabled: isPublicAgent && !isOwnAgent,
  });
  const isSubscribed = subscriptions.some((s: { agent_id: string }) => s.agent_id === agent?.id);

  const [showSubscribeDialog, setShowSubscribeDialog] = useState(false);

  const subscribeMutation = useMutation({
    mutationFn: () => subscriptionApi.subscribe(agent!.id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["subscriptions"] });
      setShowSubscribeDialog(false);
    },
  });
  const unsubscribeMutation = useMutation({
    mutationFn: () => subscriptionApi.unsubscribe(agent!.id),
    onSuccess: () => {
      queryClient.invalidateQueries({ queryKey: ["subscriptions"] });
      setShowSubscribeDialog(false);
    },
  });

  if (!agentId) {
    return (
      <div className="container py-10">
        <InlineError
          title="No agent ID provided"
          message="Please go back and select an agent to chat with."
        >
          <Button asChild variant="outline" className="mt-4">
            <Link href="/agents">
              <ArrowLeft className="mr-2 h-4 w-4" />
              Back to Agents
            </Link>
          </Button>
        </InlineError>
      </div>
    );
  }

  if (isLoadingAgent) {
    return (
      <div className="container py-10">
        <div className="animate-pulse space-y-4">
          <div className="h-8 w-1/3 bg-muted rounded" />
          <div className="h-[500px] bg-muted rounded" />
        </div>
      </div>
    );
  }

  if (agentError || !agent) {
    return (
      <div className="container py-10">
        <InlineError title="Error loading agent" error={agentError} message="Agent not found">
          <Button asChild variant="outline" className="mt-4">
            <Link href="/agents">
              <ArrowLeft className="mr-2 h-4 w-4" />
              Back to Agents
            </Link>
          </Button>
        </InlineError>
      </div>
    );
  }

  const displayName = agent.name || agent.id;
  const cachedAvatar = getCachedAgentAvatar(agentId) ?? getImageUrl(agent.picture);
  const chatAgent = { name: displayName, avatarUrl: cachedAvatar };
  const meta = agentMetaLine(agent, toolsets);

  return (
    <ChatLayout
      sidebar={
        <ChatSidebar
          agentId={agentId}
          activeTab="chat"
          threads={session.threads}
          currentThreadId={session.currentThreadId}
          isNewThread={session.isNewThread}
          onSelectThread={session.selectThread}
          onNewThread={session.newThread}
          onUpdateTitle={session.updateTitle}
          onDeleteThread={session.deleteThread}
          isLoading={session.isLoadingThreads}
          enableActivity={agent?.enable_activity !== false || agent?.enable_post !== false}
          enablePost={agent?.enable_post !== false}
        />
      }
    >
      <ChatPane
        header={
          <ChatHeader
            agent={chatAgent}
            title={displayName}
            badge={
              isPublicAgent ? (
                <Badge variant="secondary" className="text-[10px] font-normal">
                  Public
                </Badge>
              ) : null
            }
            subtitle={meta.text}
            subtitleTitle={meta.title}
            renderIdentity={(identity) => (
              <Link
                href={`/agent/${agentId}/activities`}
                className="min-w-0"
                title={agent.description || undefined}
              >
                {identity}
              </Link>
            )}
            actions={
              <>
                {canEdit && (
                  <>
                    <Button variant="outline" size="sm" asChild>
                      <Link href={`/agent/${agentId}/edit`} title="Edit agent">
                        <Pencil className="h-4 w-4 sm:mr-2" />
                        <span className="sr-only sm:not-sr-only">Edit</span>
                      </Link>
                    </Button>
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button variant="outline" size="icon" className="h-9 w-9">
                          <MoreVertical className="h-4 w-4" />
                          <span className="sr-only">More actions</span>
                        </Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem
                          onClick={() => setShowArchiveDialog(true)}
                          className="text-destructive focus:text-destructive"
                        >
                          <Archive className="mr-2 h-4 w-4" />
                          Archive
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </>
                )}
                {isPublicAgent && !isOwnAgent && (
                  <Button
                    variant={isSubscribed ? "secondary" : "outline"}
                    size="sm"
                    onClick={() => setShowSubscribeDialog(true)}
                  >
                    {isSubscribed ? (
                      <>
                        <BellOff className="h-4 w-4 sm:mr-2" />
                        <span className="sr-only sm:not-sr-only">Subscribed</span>
                      </>
                    ) : (
                      <>
                        <Bell className="h-4 w-4 sm:mr-2" />
                        <span className="sr-only sm:not-sr-only">Subscribe</span>
                      </>
                    )}
                  </Button>
                )}
              </>
            }
          />
        }
        scroller={session.scroller}
        error={session.error}
        onDismissError={session.dismissError}
        footer={
          <ChatComposer
            value={session.draft}
            onChange={session.setDraft}
            onSubmit={session.submitDraft}
            onStop={session.stopGeneration}
            isSending={session.isSending}
            placeholder={`Message ${displayName}…`}
          />
        }
      >
        <ChatMessageList
          messages={session.messages}
          agent={chatAgent}
          onSendMessage={session.sendMessage}
          isSending={session.isSending}
          empty={
            <ChatEmptyState
              agent={chatAgent}
              title={displayName}
              description={agent.description}
            />
          }
        />
      </ChatPane>

      {/* Archive Confirmation Dialog */}
      <AlertDialog
        open={showArchiveDialog}
        onOpenChange={setShowArchiveDialog}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Archive Agent</AlertDialogTitle>
            <AlertDialogDescription>
              Are you sure you want to archive this agent? Archived agents
              will be hidden from the agent list.
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={isArchiving}>
              Cancel
            </AlertDialogCancel>
            <AlertDialogAction
              disabled={isArchiving}
              onClick={async (e) => {
                e.preventDefault();
                setIsArchiving(true);
                try {
                  await agentApi.archive(resolvedId!);
                  await queryClient.invalidateQueries({
                    queryKey: ["agents"],
                  });
                  toast({
                    title: "Agent archived",
                    description: "The agent has been archived.",
                    variant: "success",
                  });
                  router.push("/agents");
                } catch (err) {
                  toast({
                    title: "Error",
                    description:
                      err instanceof Error
                        ? err.message
                        : "Failed to archive agent",
                    variant: "destructive",
                  });
                  setShowArchiveDialog(false);
                } finally {
                  setIsArchiving(false);
                }
              }}
              className="bg-destructive text-destructive-foreground hover:bg-destructive/90"
            >
              {isArchiving ? "Archiving..." : "Archive"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>

      {/* Subscribe/Unsubscribe Confirmation Dialog */}
      <AlertDialog
        open={showSubscribeDialog}
        onOpenChange={setShowSubscribeDialog}
      >
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {isSubscribed ? "Unsubscribe from Agent" : "Subscribe to Agent"}
            </AlertDialogTitle>
            <AlertDialogDescription>
              {isSubscribed
                ? "After unsubscribing, this agent's posts and activities will no longer appear in your Timeline and Posts. Your agents will no longer be able to call this agent."
                : "After subscribing, this agent's posts and activities will appear in your Timeline and Posts. Your agents will be able to call this agent as a sub-agent."}
            </AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction
              onClick={() =>
                isSubscribed
                  ? unsubscribeMutation.mutate()
                  : subscribeMutation.mutate()
              }
              disabled={subscribeMutation.isPending || unsubscribeMutation.isPending}
            >
              {isSubscribed ? "Unsubscribe" : "Subscribe"}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </ChatLayout>
  );
}
