"use client";
import { useQuery } from "@tanstack/react-query";
import { AdvancedSection } from "./AdvancedSection";
import { ToolsetCard } from "./ToolsetCard";
import { config } from "@/lib/config";
import { walletApi } from "@/lib/api";

import type { ToolCatalog, ToolsetCatalogEntry } from "@/lib/toolCatalog";

interface ToolsFieldProps {
    id: string;
    /** Enabled toolset names -- the value stored on the agent. */
    value: string[] | undefined;
    onChange: (value: string[]) => void;
    /** Toolset catalog from GET /metadata/tools. */
    catalog: ToolCatalog;
    disabled?: boolean;
}

/**
 * Toolset picker for the agent form.
 *
 * Each toolset has one switch that enables all of its tools; the tools are
 * only listed for information. The catalog comes from GET /metadata/tools.
 */
export function ToolsField({
    id,
    value,
    onChange,
    catalog,
    disabled,
}: ToolsFieldProps) {

    // Web3 toolsets are only selectable when the team owns at least one wallet.
    const { data: wallets } = useQuery({
        queryKey: ["wallets"],
        queryFn: () => walletApi.listWallets(),
    });
    const hasWallets = (wallets?.length ?? 0) > 0;

    const selected = new Set(value ?? []);

    const handleToggle = (name: string, enabled: boolean) => {
        const next = new Set(selected);
        if (enabled) {
            next.add(name);
        } else {
            next.delete(name);
        }
        // Always an array, never undefined: the edit payload needs an explicit
        // empty list to clear the selection server-side.
        onChange(Array.from(next));
    };

    // Sort by title; web3 toolsets go into a collapsible "Web3 Tools" group,
    // which is hidden entirely until the team owns a wallet
    const sortedToolsets = Object.entries(catalog).sort(
        ([keyA, a], [keyB, b]) =>
            (a.title || keyA).localeCompare(b.title || keyB)
    );
    const regularToolsets = sortedToolsets.filter(
        ([, entry]) => entry["x-web3"] !== true
    );
    const web3Toolsets = sortedToolsets.filter(
        ([, entry]) => entry["x-web3"] === true
    );
    const hasWeb3Selection = web3Toolsets.some(([name]) => selected.has(name));

    const renderToolset = ([name, entry]: [string, ToolsetCatalogEntry]) => {
        // Build icon URL: relative paths get API base prefix, absolute URLs pass through
        const rawIcon = entry["x-icon"];
        const iconUrl = rawIcon
            ? rawIcon.startsWith("/")
                ? `${config.apiBaseUrl}${rawIcon}`
                : rawIcon
            : undefined;

        return (
            <ToolsetCard
                key={name}
                title={entry.title || name}
                description={entry.description}
                iconUrl={iconUrl}
                tools={entry.tools ?? {}}
                enabled={selected.has(name)}
                onToggle={(enabled) => handleToggle(name, enabled)}
                disabled={disabled}
            />
        );
    };

    return (
        <div id={id} className="space-y-4">
            {regularToolsets.map(renderToolset)}
            {hasWallets && web3Toolsets.length > 0 && (
                <AdvancedSection
                    title="Web3 Tools"
                    defaultOpen={hasWeb3Selection}
                    bodyClassName="space-y-4"
                >
                    {web3Toolsets.map(renderToolset)}
                </AdvancedSection>
            )}
        </div>
    );
}
