# IntentKit

IntentKit runs AI agents that chat, call tools, collaborate and perform scheduled work. The Go server handles HTTP, agent execution, maintenance and Telegram, WeChat, Slack and Lark connections. PostgreSQL holds application state. Redis coordinates replicas and S3-compatible storage holds files.

## Try it locally

From the repository root, run `cp .env.example .env`. Set a model provider key in `.env`, for example `OPENROUTER_API_KEY`. Protect the file with `chmod 600 .env`.

```sh
docker compose up -d --build --wait
curl -fsS http://localhost:8000/ready
```

Open [localhost:3000](http://localhost:3000). The local API has no authentication. Keep the published ports on loopback. Use `docker compose down` to stop the services and retain their volumes.

## Deploy on a single server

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

## Upgrade to v4

Back up PostgreSQL, object storage and encryption keys. Rehearse `intentkit migrate` against a restored database with the new server before switching traffic. Use an empty database for a fresh installation. Existing Go databases and the v2.42.0 schema are supported. Earlier schemas must first be upgraded to a supported revision using the matching old release. Stop old workers and channel adapters before starting the new server. Keep the previous volumes until you have verified access and message history.

## Team deployments

Run `intentkit -mode team` with your authentication settings and a shared database and Redis instance. The UI in this repository targets one user. The Team UI is maintained separately.

## Observability

To export logs, traces and runtime metrics to Logfire, set `LOGFIRE_TOKEN` to a project write token. The default endpoint is `https://logfire-us.pydantic.dev`. For EU projects set `OTEL_EXPORTER_OTLP_ENDPOINT=https://logfire-eu.pydantic.dev`. Restart the server and check for the service named `intentkit`.

A standard OTLP/HTTP collector also works. Leave the token unset and configure `OTEL_EXPORTER_OTLP_ENDPOINT` and optional `OTEL_EXPORTER_OTLP_HEADERS`. Leave both endpoint and token unset to disable export. Console logging stays enabled.

Traces include identifiers, duration, model, token usage and estimated cost. Prompt and response capture is off by default. Enabling `OTEL_CAPTURE_CONTENT=true` can expose personal or sensitive content. Tool arguments and results remain excluded from tool spans.

See [development](DEVELOPMENT.md), [contributing](CONTRIBUTING.md) and the [MIT license](LICENSE).
