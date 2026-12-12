# Testing

From `server/`, run `go vet ./...` and `go test -race -count=1 ./...`. Set `INTENTKIT_TEST_PG` to a disposable PostgreSQL DSN with database creation privileges and `INTENTKIT_TEST_REDIS` to a dedicated Redis URL for integration coverage. Never point tests at a shared deployment. Live provider and load tests require explicit configuration.

In `frontend/`, run `npm ci`, `npm run lint`, `npm run typecheck` and `npm test`. Validate the local stack with `docker compose --env-file .env.example config -q` at the root.
