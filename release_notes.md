## IntentKit 4.0.12

- Agents now receive the arrival time at the end of each new user message in their model context. It includes the date, weekday, time zone, UTC offset and Unix timestamp in seconds. Chats use the user's saved time zone when available. Scheduled tasks and chats without a valid time zone use UTC.
- Keep the original time across tool calls and follow-up messages. Chat history shown to users keeps their original text. Earlier messages keep their existing context.
- Remove the built-in `current_time` tool. Agents can answer time questions directly from the latest message.

### Deployment

No database or environment changes are required from v4.0.11. If a custom prompt tells the agent to call `current_time`, remove that instruction. For Docker Compose, use the attached `intentkit-compose-4.0.12.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
