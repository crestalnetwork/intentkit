
"use client";

import Link from "next/link";
import { useQuery } from "@tanstack/react-query";
import { formatDistanceToNow } from "date-fns";
import { postApi } from "@/lib/api";
import { Badge } from "@/components/ui/badge";
import {
    Card,
    CardContent,
    CardDescription,
    CardHeader,
    CardTitle,
} from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import { FileText, Bot } from "lucide-react";
import { getImageUrl } from "@/lib/utils";
import { EmptyState, InlineError } from "@/components/features/InlineState";

interface PostListProps {
    agentId?: string;
}

export function PostList({ agentId }: PostListProps) {
    const {
        data: posts,
        isLoading,
        error,
        refetch,
    } = useQuery({
        queryKey: agentId ? ["posts", agentId] : ["posts"],
        queryFn: () => agentId ? postApi.getByAgent(agentId, 50) : postApi.getAll(50),
    });

    if (isLoading) {
        return (
            <div className="space-y-4">
                {[1, 2, 3].map((i) => (
                    <Skeleton key={i} className="h-[140px] rounded-lg" />
                ))}
            </div>
        );
    }

    if (error) {
        return (
            <InlineError title="Error loading posts" error={error}>
                <Button variant="link" onClick={() => refetch()}>
                    Try Again
                </Button>
            </InlineError>
        );
    }

    if (!posts?.length) {
        return (
            <EmptyState icon={FileText} title="No posts yet">
                Posts from your agents will appear here.
            </EmptyState>
        );
    }

    return (
        <div className="space-y-4">
            {/* Refresh button removed */}
            <div className="space-y-4">
                {posts.map((post) => (
                    <Link
                        key={post.id}
                        href={post.slug ? `/agent/${post.agent_id}/post/${post.slug}` : `/post/${post.id}`}
                        className="block h-full group"
                    >
                        <Card className="h-full transition-all hover:border-primary/50 hover:shadow-xs">
                            <CardHeader>
                                <div className="flex items-start justify-between">
                                    <div className="space-y-1">
                                        <CardTitle className="text-xl group-hover:text-primary">
                                            {post.title}
                                        </CardTitle>
                                        <CardDescription className="flex items-center gap-2">
                                            <Avatar className="h-4 w-4">
                                                <AvatarImage src={getImageUrl(post.agent_picture) || undefined} alt={post.agent_name || post.agent_id} className="object-cover" />
                                                <AvatarFallback className="bg-background">
                                                    <Bot className="h-4 w-4" />
                                                </AvatarFallback>
                                            </Avatar>
                                            <span>{post.agent_name || post.agent_id}</span>
                                            <span>•</span>
                                            <span>{formatDistanceToNow(new Date(post.created_at), { addSuffix: true })}</span>
                                        </CardDescription>
                                    </div>
                                </div>
                            </CardHeader>
                            <CardContent>
                                <div className="text-sm text-muted-foreground mb-4">
                                    {post.excerpt || "No excerpt available."}
                                </div>
                                {post.tags && post.tags.length > 0 && (
                                    <div className="flex flex-wrap gap-2">
                                        {post.tags.map((tag) => (
                                            <Badge key={tag} variant="secondary" className="text-xs">
                                                {tag}
                                            </Badge>
                                        ))}
                                    </div>
                                )}
                            </CardContent>
                        </Card>
                    </Link>
                ))}
            </div>
        </div>
    );
}
