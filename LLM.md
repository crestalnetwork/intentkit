# IntentKit contributor guide

- The Go module lives in `server/`. Start with `cmd/intentkit` for wiring, `api` for local and team routes, `engine` for runs, `tool` and `toolsets` for tools, `channels` for adapters and `jobs` and `autonomous` for scheduling.
- Use `models` and Goose migrations under `db/migrations` for persistence. Do not add foreign key constraints. Keep agent and template fields in sync. Preserve rolling upgrades and restrict tool access to the user's selection.
- The Next.js single-user UI has its own guide in `frontend/AGENTS.md`. Keep shared APIs compatible with both modes. The Team UI is separate.
- Use English for code comments and search queries. Add or update regression tests. Run gofmt, go vet and relevant tests before committing.
- Do not use Apps integrations for this repository. Do not commit without explicit authorization.
- Do not create project documents, plans, READMEs or changelog drafts unless explicitly requested. Keep planning in chat.
- See `agent_docs/test.md`, `agent_docs/tool_development.md` and `agent_docs/ops_guide.md`.
