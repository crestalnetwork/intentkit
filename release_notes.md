## IntentKit 4.0.8

- Each native release build now boots the server image by digest on a private Compose network before publishing tags. It exercises readiness, upload and retrieval, streamed agent and lead chats, tool execution, memory across chats, migration and ledger checks with an offline model.
- Public builds also start the matching frontend and Caddy, verify the embedded version, test authenticated TLS routes, and fetch JavaScript and CSS. Both CPU architectures must pass before the stable tags move.
- Compose files pin PostgreSQL, Redis, Caddy and RustFS by multi-platform digest where used. RustFS is fixed at 1.0.7. Release and verification workflows pin the GitHub Actions they run by commit.

### Deployment

No IntentKit schema change is required from 4.0.7. If you used `rustfs/rustfs:latest`, check your installed version and test the pinned image against a backup before replacing your storage container. Keep a copy of the original Compose file and storage volume until you verify reads and writes. For Docker Compose, use the attached `intentkit-compose-4.0.8.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
