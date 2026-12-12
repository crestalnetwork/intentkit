# Development

Use the Go toolchain specified by `server/go.mod`, Node 24, PostgreSQL 18 and Redis 8. For the container setup see the [quick start](README.md).

Run `docker compose up -d db rustfs` for the development database and file store. To run the server on the host, export the variables from a trusted configuration, including DB_PORT=15432 and DB_PASSWORD=postgres for the development database. From `server/`, run `go run ./cmd/intentkit migrate`, then `LISTEN=127.0.0.1:8000 go run ./cmd/intentkit -mode local`. The binary reads process environment and Docker secrets. Compose loads the env file for you.

Run `npm ci` and `npm run dev` in `frontend/`. See [tests](agent_docs/test.md) for integration tests. Use `make format`, `make lint`, `make test` and `make build` at the repository root.

Run `intentkit check` for ledger checks without alerts. Use `intentkit admin set-public-agent-limit TEAM LIMIT` to update one team's non-negative limit.
