## IntentKit 4.0.4

- OTLP now identifies each server process with a random instance ID so operators can distinguish replicas without exposing hostnames.
- Runtime metrics report heap memory, garbage collection cycles, PostgreSQL connection usage and cumulative wait time. Collection reads local counters without sending database queries.
- Run traces distinguish top-level agents from sub-agents. Cancellations have their own marker, while timeouts still count as failures.

### Deployment

No schema or configuration change is required from 4.0.3. Existing Logfire and OTLP settings apply. For Docker Compose, use the attached `intentkit-compose-4.0.4.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
