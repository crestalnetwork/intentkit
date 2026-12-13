---
title: Architecture
weight: 1
---

IntentKit runs the HTTP API, agent engine, channel adapters, schedules and maintenance jobs in one Go server. The single-user Next.js interface connects to the local API. Team mode checks identity and team membership and uses a separately maintained frontend.

## How a conversation runs

![A user sends a message to a model. It can take an action, read the result and repeat until it can reply.](agent.webp)

1. The server locks the conversation and loads its history and agent settings.
2. The engine builds the prompt and offers tools allowed by the agent's selection and the current run.
3. When the model calls a tool, the engine feeds its result back to the model. Each completed step stores the messages and token estimate together.
4. Streaming clients receive updates during the run. Callers that wait for completion receive the saved messages.

## Shared state

PostgreSQL stores agent settings, chat history, model context, memory and scheduled work. S3-compatible storage holds attachments. Replicas share Redis for locks, rate limits and cancellation. Use the same encryption keys on every replica.

## Health and telemetry

Use `/health` for process liveness and `/ready` before routing traffic. Readiness checks PostgreSQL and any configured Redis and object store. It returns HTTP 503 if a dependency is unavailable. The check does not call a model or upload a file.

See [OpenTelemetry and Logfire](../tracing/) for traces, logs and runtime metrics.
