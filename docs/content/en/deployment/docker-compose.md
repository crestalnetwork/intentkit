---
title: Docker Compose
weight: 1
---

Use Docker Compose 2.24 or later on a server with a DNS name and ports 80 and 443 available. Clone this repository and run the following in its root.

```sh
cp .env.example deployment/.env
cd deployment
chmod 600 .env
openssl rand -base64 32
```

Set `ENCRYPTION_KEYS` to `k1:` followed by the generated key. Back up this key separately. Set `APP_DOMAIN` to the hostname, `TLS_EMAIL` to a contact email, `BASIC_AUTH_USER` and `BASIC_AUTH_PASSWORD` to unique credentials and configure your model provider. Use a separate Compose project for a fresh installation.

```sh
docker compose -p intentkit4 up -d --wait
docker compose -p intentkit4 ps
```

Visit your HTTPS domain. Caddy protects the single-user UI, API and static files with Basic Auth. The server polls Telegram. External webhooks need a separate authenticated routing design. To update, back up the database, object storage and configuration, pull the images and rerun the same up command with the same project name.

## Upgrade

Back up PostgreSQL, object storage and encryption keys. Rehearse `intentkit migrate` against a restored database with the new server before switching traffic. Use an empty database for a fresh installation. Existing Go databases and the v2.42.0 schema are supported. Earlier schemas must first be upgraded to a supported revision using the matching old release. Stop old workers and channel adapters before starting the new server. Keep the previous volumes until you have verified access and message history.
