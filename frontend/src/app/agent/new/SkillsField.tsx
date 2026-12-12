"use client";

import { useQuery } from "@tanstack/react-query";
import { Loader2 } from "lucide-react";

import { skillApi } from "@/lib/api";

interface SkillsFieldProps {
    id: string;
    /** Enabled skill names -- the value stored on the agent. */
    value: string[] | undefined;
    onChange: (value: string[]) => void;
    disabled?: boolean;
}

/**
 * Checkbox picker over the team's skills.
 *
 * Names of deleted skills are never shown; the server drops them on save.
 */
export function SkillsField({ id, value, onChange, disabled }: SkillsFieldProps) {
    const { data: skills, isLoading, error } = useQuery({
        queryKey: ["skills"],
        queryFn: () => skillApi.list(),
    });

    if (isLoading) {
        return <Loader2 className="h-4 w-4 animate-spin text-muted-foreground" />;
    }
    if (error) {
        return (
            <p className="text-sm text-destructive">
                Could not load skills: {(error as Error).message}
            </p>
        );
    }
    if (!skills || skills.length === 0) {
        return (
            <p className="text-sm text-muted-foreground">
                This team has no skills yet. Ask the team lead in chat to create one.
            </p>
        );
    }

    const selected = new Set(value ?? []);

    const toggle = (name: string, enabled: boolean) => {
        const next = new Set(selected);
        if (enabled) {
            next.add(name);
        } else {
            next.delete(name);
        }
        // Always an array: the edit payload needs an explicit empty list to
        // clear the selection server-side.
        onChange(Array.from(next));
    };

    return (
        <div id={id} className="space-y-2 rounded-md border p-3">
            {skills.map((skill) => {
                const inputId = `${id}-${skill.name}`;
                return (
                    <label
                        key={skill.id}
                        htmlFor={inputId}
                        className="flex cursor-pointer items-start gap-2"
                    >
                        <input
                            type="checkbox"
                            id={inputId}
                            checked={selected.has(skill.name)}
                            disabled={disabled}
                            onChange={(e) => toggle(skill.name, e.target.checked)}
                            className="mt-1 h-4 w-4 shrink-0 rounded-sm border border-primary disabled:cursor-not-allowed disabled:opacity-50"
                        />
                        <span className="text-sm">
                            <span className="font-mono font-medium">{skill.name}</span>
                            <span className="block text-muted-foreground">
                                {skill.description}
                            </span>
                        </span>
                    </label>
                );
            })}
        </div>
    );
}
