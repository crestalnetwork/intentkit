## IntentKit 4.0.2

- The Go server waits for PostgreSQL on startup and stops an upgrade if a legacy database has an ambiguous migration history.
- Invalid replacement requests leave agent settings intact. Agents keep the selected provider when several providers share a model ID.
- The single-user frontend handles fragmented chat streams, shows API errors, resolves uploaded avatars and counts Unicode characters consistently with the Go API.
- PDF exports preserve line breaks, tabs, backslashes and trailing letters.
- HTTP traces include the route, method and response status. Server failures link to their logs, and credential-like values in request identifiers are redacted.

### Deployment

Upgrade the Go server and single-user frontend together to `4.0.2`. There are no new database migrations from 4.0.1. For Docker Compose, use the attached `intentkit-compose-4.0.2.tar.gz` and keep your existing project name, volumes, encryption keys and `.env`.

If multiple providers shared a model ID, review the provider on existing agents. Previously stored short IDs keep their original resolution order. Select the intended provider again if needed.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
