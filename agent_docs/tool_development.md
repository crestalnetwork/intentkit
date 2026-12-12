# Developing a tool

Start with an existing package under `server/toolsets`. Register a unique name and toolset through `tool.Register`. Check availability when a provider needs credentials. Use the request context for cancellation and the guarded HTTP client for user-supplied URLs. Keep data scoped to the requesting agent and team. Test selection, validation, failures and successful responses with local fixtures. Ensure the toolset is imported by the server and appears in the tool catalog.
