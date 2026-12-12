"use client";

import { Timeline } from "@/components/features/Timeline";
import { PageContainer, PageHeader } from "@/components/features/Page";

export default function TimelinePage() {
    return (
        <PageContainer>
            <PageHeader
                title="Timeline"
                description="View recent agent activities and system events."
            />
            <Timeline />
        </PageContainer>
    );
}
