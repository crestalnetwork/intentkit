## IntentKit 4.0.9

- Save a model step and its token estimate together. Adding a user message also reads the prior thread state in the same database round trip.
- Share concurrent agent lookups, isolate unrelated conversation locks and avoid streaming queues for callers that wait for a complete reply. Streaming clients keep their existing behavior.
- Check both tool output and the final reply in the opt-in Go load test. Four local runs of 1,000 concurrent conversations with a simulated model averaged 28% fewer database operations and 23% fewer allocated bytes per run than v4.0.8. End-to-end p95 changed by about 10 ms with four seconds of simulated provider latency.

### Deployment

No schema or configuration changes are required from v4.0.8. For Docker Compose, use the attached `intentkit-compose-4.0.9.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
