## IntentKit 4.0.7

- The new `search_memory` tool can retrieve up to five active findings by phrase for the current team's subject facts or the current scheduled task's tracking topics. It excludes evidence, personal and channel memory, and findings at or before the most recent statement on the topic.
- Summaries reserve space for up to twelve recent statements within the same fifty-entry limit. Older findings use shorter evidence excerpts. When a claim exceeds 300 characters within the existing grace period, its ending is kept if the evidence field has room.
- Overlapping rebuilds of the same memory snapshot share one model call. An empty model response leaves the existing summary and new entries available for recovery. Prompt reads use a consistent snapshot and Redis invalidates the other replicas' caches.
- Tool spans report synthesis outcomes, prompt lengths and clipping counts without memory content.

### Deployment

No schema or configuration change is required from 4.0.6. Existing entries remain unchanged. Replicas use the configured Redis to coordinate rebuilds and invalidate cached memory. Single-instance deployments can continue without Redis. For Docker Compose, use the attached `intentkit-compose-4.0.7.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
