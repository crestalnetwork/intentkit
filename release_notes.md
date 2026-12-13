## IntentKit 4.0.5

- `GET /ready` returns 200 when PostgreSQL and any configured Redis and S3 services respond, or 503 when a dependency is unavailable. Both API modes expose the same response without connection details.
- Concurrent probes share a check with a two-second deadline. Results are cached for two seconds. Server logs record dependency failures and recovery without exposing raw errors.
- `/health` remains a lightweight liveness endpoint. Routine probes stay out of request traces.

### Deployment

No schema or configuration change is required from 4.0.4. Readiness uses `HeadBucket` for object storage. Verify that the storage credentials allow this operation before using `/ready` to gate traffic. For Docker Compose, use the attached `intentkit-compose-4.0.5.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
