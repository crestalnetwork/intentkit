## IntentKit 4.0.11

- Keep the original conversation when a history or progress summary is incomplete, empty or longer than its source. Split oversized messages across summary calls and preserve recent tool calls together with their results.
- Keep context estimates accurate when a provider omits input counts, a run ends after a tool result or the next request is cancelled after compaction.
- Read each requested webpage afresh. Skip model cleanup for short, plain content and reuse successful extractions only within the same run. Limit cleanup input to 100,000 bytes or less for smaller model windows and mark truncated pages.
- Use stable, team-scoped conversation keys for OpenAI and OpenCode Go and keep dynamically discovered tools in a consistent order. Model selection, tool permissions and unit prices are unchanged.
- Report model usage by purpose and webpage extraction outcomes in telemetry without adding page text, URLs or raw cache keys.

### Deployment

No database or environment changes are required from v4.0.10. Existing OpenAI and OpenCode Go conversations may need to warm their provider cache on the first request after upgrading. For Docker Compose, use the attached `intentkit-compose-4.0.11.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
