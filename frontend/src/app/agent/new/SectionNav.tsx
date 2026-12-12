"use client";

import { useEffect, useRef, useState } from "react";

import { cn } from "@/lib/utils";

interface NavSection {
    id: string;
    title: string;
}

// Sticky jump bar of a long form: highlights the section in view and marks
// the `invalid` ones. Keep `sections` stable (a module constant).
export function SectionNav({
    sections,
    invalid,
}: {
    sections: NavSection[];
    invalid: string[];
}) {
    const navRef = useRef<HTMLElement>(null);
    const [active, setActive] = useState(sections[0]?.id);

    useEffect(() => {
        const update = () => {
            // At the very bottom the last section counts, even when too
            // short to reach the bar.
            const atBottom =
                window.innerHeight + window.scrollY >=
                document.documentElement.scrollHeight - 2;
            // Otherwise the last section whose heading passed under the bar.
            const line = (navRef.current?.getBoundingClientRect().bottom ?? 0) + 16;
            let current = sections[0]?.id;
            for (const { id } of sections) {
                const top = document.getElementById(id)?.getBoundingClientRect().top;
                if (atBottom || (top !== undefined && top <= line)) current = id;
            }
            setActive(current);
        };
        update();
        window.addEventListener("scroll", update, { passive: true });
        window.addEventListener("resize", update);
        return () => {
            window.removeEventListener("scroll", update);
            window.removeEventListener("resize", update);
        };
    }, [sections]);

    return (
        <nav
            ref={navRef}
            aria-label="Form sections"
            className="sticky top-[calc(var(--site-header-h)+0.5rem)] z-10 mb-6 flex w-fit max-w-full gap-1 overflow-x-auto rounded-lg border bg-background/90 p-1 backdrop-blur-sm"
        >
            {sections.map((s) => (
                <a
                    key={s.id}
                    href={`#${s.id}`}
                    aria-current={active === s.id ? "location" : undefined}
                    onClick={(e) => {
                        e.preventDefault();
                        document
                            .getElementById(s.id)
                            ?.scrollIntoView({ behavior: "smooth", block: "start" });
                    }}
                    className={cn(
                        "inline-flex items-center gap-1.5 whitespace-nowrap rounded-md px-3 py-1.5 text-sm font-medium transition-colors",
                        active === s.id
                            ? "bg-muted text-foreground"
                            : "text-muted-foreground hover:text-foreground",
                    )}
                >
                    {s.title}
                    {invalid.includes(s.id) && (
                        <span className="h-1.5 w-1.5 rounded-full bg-destructive">
                            <span className="sr-only">(has errors)</span>
                        </span>
                    )}
                </a>
            ))}
        </nav>
    );
}
