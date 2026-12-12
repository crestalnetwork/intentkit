"use client";
import React, { useId, useState } from "react";
import { ChevronDown, ChevronRight } from "lucide-react";

import type { ToolInfo } from "@/lib/toolCatalog";

interface ToolsetCardProps {
    title: string;
    description?: string;
    iconUrl?: string;
    /** Tools by name, listed read-only when expanded; the switch covers all of them. */
    tools: Record<string, ToolInfo>;
    enabled: boolean;
    onToggle: (enabled: boolean) => void;
    disabled?: boolean;
}

export function ToolsetCard({
    title,
    description,
    iconUrl,
    tools,
    enabled,
    onToggle,
    disabled,
}: ToolsetCardProps) {
    const [isExpanded, setIsExpanded] = useState(false);
    const id = useId();
    const bodyId = `${id}-body`;

    return (
        <div className="border rounded-lg bg-card shadow-xs overflow-hidden">
            {/* Header: the disclosure button and the switch are siblings, so
                flipping the switch never expands the card. */}
            <div className="flex items-center gap-3 pr-4 hover:bg-muted/50 transition-colors">
                <button
                    type="button"
                    aria-expanded={isExpanded}
                    aria-controls={isExpanded ? bodyId : undefined}
                    aria-labelledby={`${id}-title`}
                    aria-describedby={description ? `${id}-description` : undefined}
                    onClick={() => setIsExpanded(!isExpanded)}
                    className="flex min-w-0 flex-1 cursor-pointer items-center gap-3 py-3 pl-4 text-left"
                >
                    <span className="text-muted-foreground" aria-hidden="true">
                        {isExpanded ? (
                            <ChevronDown className="h-4 w-4" />
                        ) : (
                            <ChevronRight className="h-4 w-4" />
                        )}
                    </span>
                    {iconUrl && (
                        <img
                            src={iconUrl}
                            alt=""
                            className="h-6 w-6 rounded object-contain"
                        />
                    )}
                    <span className="min-w-0">
                        <span id={`${id}-title`} className="block font-semibold text-sm">
                            {title}
                        </span>
                        {description && (
                            <span
                                id={`${id}-description`}
                                className={`text-xs font-normal text-muted-foreground ${
                                    isExpanded ? "block" : "line-clamp-1"
                                }`}
                            >
                                {description}
                            </span>
                        )}
                    </span>
                </button>
                <label className="relative inline-flex shrink-0 items-center cursor-pointer">
                    <input
                        type="checkbox"
                        role="switch"
                        aria-label={title}
                        className="sr-only peer"
                        checked={enabled}
                        disabled={disabled}
                        onChange={(e) => onToggle(e.target.checked)}
                    />
                    <div className="w-9 h-5 bg-input rounded-full peer peer-checked:after:translate-x-full peer-checked:bg-primary after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white peer-checked:after:bg-primary-foreground after:rounded-full after:h-4 after:w-4 after:transition-all peer-focus-visible:ring-2 peer-focus-visible:ring-ring peer-focus-visible:ring-offset-2 peer-disabled:cursor-not-allowed peer-disabled:opacity-50"></div>
                </label>
            </div>

            {/* Expanded Content */}
            {isExpanded && Object.keys(tools).length > 0 && (
                <ul
                    id={bodyId}
                    className="grid gap-3 px-4 pb-4 pt-2 border-t bg-muted/30"
                >
                    {Object.entries(tools).map(([name, tool]) => (
                        <li key={name} className="min-w-0">
                            <p className="text-xs font-semibold">{tool.title || name}</p>
                            {tool.description && (
                                <p className="text-xs font-normal text-muted-foreground line-clamp-1">
                                    {tool.description}
                                </p>
                            )}
                        </li>
                    ))}
                </ul>
            )}
        </div>
    );
}
