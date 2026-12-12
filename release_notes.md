## IntentKit 4.0.0

- One Go server now runs chat, background tasks and channel connections. Single-user Docker Compose remains available with the open-source web UI.
- Recover saved replies after an interrupted connection and export posts as text PDFs. A pending reply returns a conflict to avoid duplicate actions.
- Export logs, traces and metrics through OpenTelemetry, with optional Logfire integration and content capture off by default.
- Tool selections survive upgrades. Existing conversations and agent settings are migrated during setup.

### Breaking changes

Use the `intentkit-server` image. The pip distribution, separate workers, legacy channel images, internal core API and Langfuse settings are retired. Legacy Casino, HTTP, GitHub and XMTP integrations are unavailable. Review tool availability before upgrading. The server no longer charges agent service fees.

Back up PostgreSQL, object storage and encryption keys. Rehearse `intentkit migrate` against a restored database with the new server before switching traffic. Use an empty database for a fresh installation. Existing Go databases and the v2.42.0 schema are supported. Earlier schemas must first be upgraded to a supported revision using the matching old release. Stop old workers and channel adapters before starting the new server. Keep the previous volumes until you have verified access and message history.
