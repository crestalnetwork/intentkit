import type { AgentFormValues } from "./AgentForm";

/**
 * Normalise form state into an API payload.
 *
 * `undefined` means "the form never set this" and is always dropped. `null`
 * means "the user explicitly cleared it". PATCH leaves omitted fields
 * unchanged, so an explicit clear has to be sent.
 *
 * The two modes differ in how they treat emptiness:
 * - "create": drop empties so the server's own defaults apply.
 * - "edit":   keep empties so clearing a field actually clears it.
 *
 * Toolset and sub-agent names are de-duplicated either way.
 */
export function cleanAgentPayload(
    values: AgentFormValues,
    mode: "create" | "edit",
): Record<string, unknown> {
    const payload: Record<string, unknown> = {};

    for (const [key, value] of Object.entries(values)) {
        if (value === undefined) continue;

        if (value === null) {
            // An explicit clear. On create there is nothing to clear yet, and
            // the server's default should win.
            if (mode === "edit") payload[key] = null;
            continue;
        }

        if (Array.isArray(value)) {
            const unique = Array.from(new Set(value));
            if (unique.length === 0 && mode === "create") continue;
            payload[key] = unique;
            continue;
        }

        if (typeof value === "string" && value.trim() === "") {
            if (mode === "create") continue;
            payload[key] = "";
            continue;
        }

        payload[key] = value;
    }

    return payload;
}
