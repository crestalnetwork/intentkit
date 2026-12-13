## IntentKit 4.0.6

- Webpage rendering shares account pacing across replicas through Redis. Cancelled waiters no longer reserve future calls. Without Redis, the reader keeps the local limit.
- The reader respects `Retry-After` and retries a limited set of transient failures within a two-minute budget. Blocked URLs and cancelled requests stay out of the renderer. Other tools do not gain automatic retries.
- Webpage traces include fetch, wait and rendering times and attempt counts without page data. Oversized upstream error pages preserve their HTTP status and retry guidance.

### Deployment

No schema or configuration change is required from 4.0.5. Replicas using the same Cloudflare account should share Redis. During a rolling update, earlier replicas still use their local limit. For Docker Compose, use the attached `intentkit-compose-4.0.6.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
