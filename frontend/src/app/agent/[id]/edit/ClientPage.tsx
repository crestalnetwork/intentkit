"use client";
import { useState } from "react";
import { useRouter, useParams } from "next/navigation";
import { useQuery } from "@tanstack/react-query";
import { agentApi } from "@/lib/api";
import {
    AgentForm,
    AgentFormValues,
    projectAgentToForm,
    validateAgentForm,
} from "../../new/AgentForm";
import { cleanAgentPayload } from "../../new/formUtils";
import { toast } from "@/hooks/use-toast";
import { useAgentSlugRewrite } from "@/hooks/useAgentSlugRewrite";
import { useToolCatalog } from "@/hooks/useToolCatalog";
import { PageContainer, PageHeader } from "@/components/features/Page";

export default function EditAgentPage() {
    const router = useRouter();
    const params = useParams();
    const agentId = params.id as string;

    const [isSubmitting, setIsSubmitting] = useState(false);
    const [error, setError] = useState<string | null>(null);
    const [errors, setErrors] = useState<
        Partial<Record<keyof AgentFormValues, string>>
    >({});

    const {
        data: agent,
        isLoading: isAgentLoading,
        error: agentError,
    } = useQuery({
        queryKey: ["agent-editable", agentId],
        queryFn: () => agentApi.getEditableById(agentId),
        enabled: !!agentId,
    });

    useAgentSlugRewrite(agentId, agent?.slug);

    const resolvedId = agent?.id;

    const [values, setValues] = useState<AgentFormValues>({});

    // Seeding also waits for the tool catalog, which maps the agent's tools
    // onto toolsets (see projectAgentToForm).
    const { data: toolCatalog, isLoading: isCatalogLoading } = useToolCatalog();

    // Seed form state once the agent has loaded (and again if it reloads).
    // Syncing during render — guarded by the last applied source — avoids an
    // effect's extra commit + cascading render.
    const [loadedAgent, setLoadedAgent] = useState<unknown>(undefined);
    if (!isCatalogLoading && loadedAgent !== agent) {
        setLoadedAgent(agent);
        if (agent) {
            setValues(projectAgentToForm(agent, toolCatalog));
        }
    }

    const handleSubmit = async () => {
        const found = validateAgentForm(values);
        setErrors(found);
        if (Object.keys(found).length > 0) return;

        setIsSubmitting(true);
        setError(null);
        try {
            await agentApi.patch(resolvedId || agentId, cleanAgentPayload(values, "edit"));
            toast({
                title: "Agent updated",
                description: "Your agent has been updated successfully.",
                variant: "success",
            });
            router.push(`/agent/${agentId}`);
        } catch (err) {
            console.error("Error updating agent:", err);
            setError(err instanceof Error ? err.message : "Failed to update agent");
        } finally {
            setIsSubmitting(false);
        }
    };

    if (isAgentLoading || isCatalogLoading) {
        return (
            <PageContainer>
                <div className="flex justify-center">
                    <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-foreground" />
                </div>
            </PageContainer>
        );
    }

    if (agentError) {
        return (
            <PageContainer>
                <div className="text-destructive">
                    Error loading data: {(agentError as Error)?.message}
                </div>
            </PageContainer>
        );
    }

    return (
        <PageContainer>
            <PageHeader
                title="Edit Agent"
                description="Modify your agent configuration."
                back={{ href: "/agents", label: "Back to Agents" }}
            />

            <div className="bg-card rounded-lg border shadow-xs p-6">
                {error && (
                    <div className="bg-destructive/10 text-destructive p-3 rounded-md mb-4 text-sm">
                        {error}
                    </div>
                )}
                <AgentForm
                    values={values}
                    onChange={setValues}
                    onSubmit={handleSubmit}
                    isSubmitting={isSubmitting}
                    submitLabel={isSubmitting ? "Saving..." : "Save Changes"}
                    readOnlyFields={["slug"]}
                    errors={errors}
                />
            </div>
        </PageContainer>
    );
}
