## IntentKit 4.0.10

- Refresh the Go architecture and deployment guides. The local quick start now waits for the services and checks `/ready` before the first conversation.
- Replace obsolete implementation notes with the current behavior for scheduling, accounting, tools and data compatibility. Existing databases keep the same migration path.
- Verify the running Go entrypoint in the release tests. Documentation builds now pin the search bundle and render without network access after downloading verified modules.

### Deployment

No database or environment changes are required from v4.0.9. For Docker Compose, use the attached `intentkit-compose-4.0.10.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
