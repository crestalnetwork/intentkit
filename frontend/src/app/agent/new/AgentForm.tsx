"use client";

import { useEffect } from "react";
import { Button } from "@/components/ui/button";
import { Loader2 } from "lucide-react";
import {
    CheckboxField,
    FieldShell,
    Section,
    SelectField,
    TextAreaField,
    TextField,
} from "./fields";
import { ModelSelectField } from "./ModelSelectField";
import { PictureField } from "./PictureField";
import { SectionNav } from "./SectionNav";
import { SkillsField } from "./SkillsField";
import { StringArrayField } from "./StringArrayField";
import { ToolsField } from "./ToolsField";
import { useToolCatalog } from "@/hooks/useToolCatalog";
import {
    enabledToolsets,
    type ToolCatalog,
    type ToolsetSelection,
} from "@/lib/toolCatalog";

/**
 * The agent form.
 *
 * Every field is declared here by hand. This used to be generated from the
 * backend's JSON schema (`GET /schema/agent` + RJSF), which meant field labels,
 * help text and validation lived in the backend and had to be kept in sync with
 * a hand-maintained schema.json. Editing a field is now a single change in this
 * file, next to the backend model change it accompanies.
 *
 * The only runtime data still fetched is what genuinely varies per deployment:
 * the LLM list (`/metadata/llms`, inside ModelSelectField) and the toolset
 * catalog (`/metadata/tools`), plus the team's skills (`/skills`) for the
 * skills picker.
 *
 * Mirror the validation in server/agents/agents.go for immediate feedback.
 */

export interface AgentFormValues {
    name?: string;
    slug?: string;
    picture?: string;
    description?: string;
    model?: string;
    reasoning_effort?: string | null;
    system_prompt?: string;
    search_internet?: boolean;
    enable_activity?: boolean;
    enable_post?: boolean;
    toolsets?: string[];
    skills?: string[];
    sub_agents?: string[];
    sub_agent_prompt?: string;
}

/** Keys this form owns, used to project an API agent onto form state.
 *
 * `satisfies` makes this exhaustive: adding a field to AgentFormValues without
 * listing it here is a type error, rather than a field the edit form silently
 * drops. */
const FORM_KEYS = Object.keys({
    name: 0,
    slug: 0,
    picture: 0,
    description: 0,
    model: 0,
    reasoning_effort: 0,
    system_prompt: 0,
    search_internet: 0,
    enable_activity: 0,
    enable_post: 0,
    toolsets: 0,
    skills: 0,
    sub_agents: 0,
    sub_agent_prompt: 0,
} satisfies Record<keyof AgentFormValues, unknown>) as (keyof AgentFormValues)[];

/** The Go server clamps reasoning levels per model in server/llm/catalog.yaml. */
const REASONING_EFFORTS = [
    "none",
    "minimal",
    "low",
    "medium",
    "high",
    "xhigh",
    "max",
] as const;

// Level 1 (and, for sub-agent prompts, level 2) headings are reserved for our
// own prompt assembly. Keep these in sync with server/agents/agents.go. A
// bare "#" with no trailing space is a legal line, which is why the space is
// part of the pattern.
const LEVEL1_HEADING = /^# /m;
const LEVEL1_LEVEL2_HEADING = /^(# |## )/m;

const SLUG_PATTERN = /^[a-z]([a-z0-9-]*[a-z0-9])?$/;

/**
 * Project an API agent onto form state.
 *
 * Toolsets are read through the tool catalog, which maps the legacy `tools`
 * of agents that predate toolsets (see enabledToolsets). Without a catalog
 * the picker cannot render, so the field stays unset and saving leaves the
 * agent's toolsets alone.
 */
export function projectAgentToForm(agent: object, catalog?: ToolCatalog): AgentFormValues {
    const source = agent as Record<string, unknown>;
    const values: Record<string, unknown> = {};
    for (const key of FORM_KEYS) {
        if (key !== "toolsets" && key in source && source[key] !== null) {
            values[key] = source[key];
        }
    }
    if (catalog) {
        values.toolsets = enabledToolsets(catalog, source as ToolsetSelection);
    }
    return values as AgentFormValues;
}

// Go counts Unicode code points. String.length and HTML maxlength count
// UTF-16 code units, which would reject valid names containing emoji.
function exceedsLimit(text: string, limit: number): boolean {
    return text.length > limit && Array.from(text).length > limit;
}

export function validateAgentForm(
    values: AgentFormValues,
): Partial<Record<keyof AgentFormValues, string>> {
    const errors: Partial<Record<keyof AgentFormValues, string>> = {};

    if (!values.name?.trim()) {
        errors.name = "Agent name is required";
    } else if (exceedsLimit(values.name, 50)) {
        errors.name = "Must be at most 50 characters";
    }

    if (values.description && exceedsLimit(values.description, 2000)) {
        errors.description = "Must be at most 2000 characters";
    }

    if (values.slug) {
        if (values.slug.length < 2 || values.slug.length > 60) {
            errors.slug = "Must be between 2 and 60 characters";
        } else if (!SLUG_PATTERN.test(values.slug)) {
            errors.slug =
                "Must start with a letter and contain only lowercase letters, numbers and hyphens";
        }
    }

    if (values.system_prompt) {
        if (exceedsLimit(values.system_prompt, 200000)) {
            errors.system_prompt = "Must be at most 200000 characters";
        } else if (LEVEL1_HEADING.test(values.system_prompt)) {
            errors.system_prompt =
                "Level 1 headings (#) are not allowed. Use level 2+ headings (##, ###) instead.";
        }
    }

    if (values.sub_agent_prompt) {
        if (exceedsLimit(values.sub_agent_prompt, 20000)) {
            errors.sub_agent_prompt = "Must be at most 20000 characters";
        } else if (LEVEL1_LEVEL2_HEADING.test(values.sub_agent_prompt)) {
            errors.sub_agent_prompt =
                "Level 1 and 2 headings (# and ##) are not allowed. Use level 3+ headings (###, ####) instead.";
        }
    }

    return errors;
}

type FormSection = { id: string; title: string; fields: (keyof AgentFormValues)[] };

// Form sections in page order, with the fields each one holds.
const SECTION = {
    basic: { id: "section-basic", title: "Basic", fields: ["name", "slug", "picture", "description"] },
    llm: {
        id: "section-llm",
        title: "LLM",
        fields: [
            "model",
            "reasoning_effort",
            "system_prompt",
            "search_internet",
            "enable_activity",
            "enable_post",
        ],
    },
    tools: { id: "section-tools", title: "Tools", fields: ["toolsets", "skills", "sub_agents", "sub_agent_prompt"] },
} satisfies Record<string, FormSection>;
const SECTIONS: FormSection[] = Object.values(SECTION);

interface AgentFormProps {
    values: AgentFormValues;
    onChange: (values: AgentFormValues) => void;
    onSubmit: () => void;
    isSubmitting: boolean;
    submitLabel: string;
    /** Fields the server refuses to change after creation. */
    readOnlyFields?: (keyof AgentFormValues)[];
    errors: Partial<Record<keyof AgentFormValues, string>>;
}

export function AgentForm({
    values,
    onChange,
    onSubmit,
    isSubmitting,
    submitLabel,
    readOnlyFields = [],
    errors,
}: AgentFormProps) {
    const { data: catalog, error: toolCatalogError } = useToolCatalog();

    const isReadOnly = (key: keyof AgentFormValues) => readOnlyFields.includes(key);

    // A rejected save may flag a field far from the sticky save button;
    // bring the first one into view. Pages set `errors` only on submit.
    useEffect(() => {
        const first = SECTIONS.flatMap((s) => s.fields).find((f) => errors[f]);
        if (!first) return;
        // Field ids sit on the control itself or on a wrapper around it.
        const field = document.getElementById(first);
        const control = field?.matches("input, textarea, select, button")
            ? field
            : field?.querySelector<HTMLElement>(
                  "input:not([type=hidden]), textarea, select, button",
              );
        control?.focus({ preventScroll: true });
        field?.scrollIntoView({ behavior: "smooth", block: "center" });
    }, [errors]);

    const set = <K extends keyof AgentFormValues>(
        key: K,
        value: AgentFormValues[K],
    ) => onChange({ ...values, [key]: value });

    return (
        <form
            onSubmit={(e) => {
                e.preventDefault();
                onSubmit();
            }}
        >
            <SectionNav
                sections={SECTIONS}
                invalid={SECTIONS.filter((s) => s.fields.some((f) => errors[f])).map(
                    (s) => s.id,
                )}
            />

            <Section id={SECTION.basic.id} title={SECTION.basic.title}>
                <TextField
                    id="name"
                    label="Agent Name"
                    description="Display name of the agent"
                    placeholder="Enter agent name"
                    value={values.name ?? ""}
                    onChange={(v) => set("name", v)}
                    required
                    disabled={isSubmitting}
                    error={errors.name}
                />
                <TextField
                    id="slug"
                    label="Slug"
                    description="URL-friendly identifier. Must start with a letter. Lowercase letters, numbers, and hyphens only. Cannot be changed once set."
                    placeholder="e.g. my-agent"
                    value={values.slug ?? ""}
                    onChange={(v) => set("slug", v)}
                    maxLength={60}
                    disabled={isSubmitting || isReadOnly("slug")}
                    error={errors.slug}
                />
                <FieldShell id="picture" label="Picture" description="Picture of the agent">
                    <PictureField
                        id="picture"
                        value={values.picture ?? ""}
                        onChange={(v) => set("picture", v)}
                        disabled={isSubmitting}
                    />
                </FieldShell>
                <TextAreaField
                    id="description"
                    label="Description"
                    description="Short public summary of what the agent does, shown in agent listings and used to describe it when wired as a sub-agent. Not injected into the agent's own prompt."
                    placeholder="Introduce your agent"
                    value={values.description ?? ""}
                    onChange={(v) => set("description", v)}
                    rows={3}
                    disabled={isSubmitting}
                    error={errors.description}
                />
            </Section>

            <Section id={SECTION.llm.id} title={SECTION.llm.title}>
                <FieldShell
                    id="model"
                    label="AI Model"
                    description="Select the LLM for your agent. Note that each LLM has its specific advantages, behaviour and cost."
                >
                    <ModelSelectField
                        id="model"
                        value={values.model}
                        onChange={(v) => set("model", v)}
                        disabled={isSubmitting}
                    />
                </FieldShell>
                <SelectField
                    id="reasoning_effort"
                    label="Reasoning Effort"
                    description="How much thinking the model does before answering. Leave unset to use the model's recommended default; the value is automatically adapted to the levels the selected model supports. Higher effort improves hard-task quality but costs more and responds slower."
                    value={values.reasoning_effort ?? ""}
                    onChange={(v) => set("reasoning_effort", v || null)}
                    options={REASONING_EFFORTS.map((e) => ({ value: e, label: e }))}
                    placeholder="Model default"
                    disabled={isSubmitting}
                />
                <TextAreaField
                    id="system_prompt"
                    label="System Prompt"
                    description="Define the agent's purpose, personality, principles, knowledge, and behavior. Markdown is supported; organize sections with level 2+ headings (##, ###)."
                    placeholder="Enter the agent system prompt"
                    value={values.system_prompt ?? ""}
                    onChange={(v) => set("system_prompt", v)}
                    rows={12}
                    disabled={isSubmitting}
                    error={errors.system_prompt}
                />
                <CheckboxField
                    id="search_internet"
                    label="Internet Search"
                    description="Enable LLM native internet search for this agent"
                    checked={values.search_internet ?? true}
                    onChange={(v) => set("search_internet", v)}
                    disabled={isSubmitting}
                />
                <CheckboxField
                    id="enable_activity"
                    label="Activity Publishing"
                    description="Enable activity tools (create activity, recent activities)"
                    checked={values.enable_activity ?? true}
                    onChange={(v) => set("enable_activity", v)}
                    disabled={isSubmitting}
                />
                <CheckboxField
                    id="enable_post"
                    label="Post Publishing"
                    description="Enable post tools (create post, get post, recent posts)"
                    checked={values.enable_post ?? true}
                    onChange={(v) => set("enable_post", v)}
                    disabled={isSubmitting}
                />
            </Section>

            <Section id={SECTION.tools.id} title={SECTION.tools.title}>
                {toolCatalogError ? (
                    <p className="mb-4 text-sm text-destructive">
                        Could not load the tool catalog:{" "}
                        {(toolCatalogError as Error).message}
                    </p>
                ) : (
                    <FieldShell
                        id="toolsets"
                        label="Tools"
                        description="Toolsets the agent can use; enabling one gives the agent all of its tools. Choose carefully: excessive tools pollute the context and reduce the Agent's intelligence, so only enable the toolsets it needs."
                    >
                        <ToolsField
                            id="toolsets"
                            value={values.toolsets}
                            onChange={(v) => set("toolsets", v)}
                            catalog={catalog ?? {}}
                            disabled={isSubmitting}
                        />
                    </FieldShell>
                )}
                <FieldShell
                    id="skills"
                    label="Skills"
                    description="Team skills this agent can load on demand. Skills are created and edited by chatting with the team lead."
                >
                    <SkillsField
                        id="skills"
                        value={values.skills}
                        onChange={(v) => set("skills", v)}
                        disabled={isSubmitting}
                    />
                </FieldShell>
                <FieldShell
                    id="sub_agents"
                    label="Sub-Agents"
                    description="List of sub-agent IDs or slugs that this agent can call using the call_agent tool. Only listed agents can be called."
                >
                    <StringArrayField
                        id="sub_agents"
                        value={values.sub_agents}
                        onChange={(v) => set("sub_agents", v)}
                        disabled={isSubmitting}
                    />
                </FieldShell>
                <TextAreaField
                    id="sub_agent_prompt"
                    label="Sub-Agent Instructions"
                    description="Additional instructions for how the agent should use its sub-agents"
                    value={values.sub_agent_prompt ?? ""}
                    onChange={(v) => set("sub_agent_prompt", v)}
                    rows={6}
                    disabled={isSubmitting}
                    error={errors.sub_agent_prompt}
                />
            </Section>

            {/* Sticky so the save button stays reachable on this long form; the
                negative margins span the parent card's p-6 padding. */}
            <div className="sticky bottom-0 z-10 -mx-6 -mb-6 flex justify-end rounded-b-lg border-t bg-card/90 px-6 py-3 backdrop-blur-sm">
                <Button type="submit" disabled={isSubmitting}>
                    {isSubmitting && <Loader2 className="mr-2 h-4 w-4 animate-spin" />}
                    {submitLabel}
                </Button>
            </div>
        </form>
    );
}
