## IntentKit 4.0.1

- Single-user installations can read attachments behind Basic Auth. The gateway now keeps login credentials out of upstream requests.
- Search waits for canceled embedding requests to finish when an index is empty or unavailable.
- Fresh checkouts generate Next.js types before validation. Channel and index regression tests cover asynchronous cleanup.

### Deployment

The Go server and single-user frontend use version `4.0.1`. No new database migration is required from 4.0.0. For single-user deployments, use the attached `intentkit-compose-4.0.1.tar.gz` and retain your existing project name, volumes, encryption keys and `.env`. Recreate Caddy if you still use the original 4.0.0 gateway.

For older releases, follow the v4 upgrade instructions in the [README](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
