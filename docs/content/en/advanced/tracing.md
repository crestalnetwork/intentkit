---
title: OpenTelemetry and Logfire
weight: 3
---

To export logs, traces and runtime metrics to Logfire, set `LOGFIRE_TOKEN` to a project write token. The default endpoint is `https://logfire-us.pydantic.dev`. For EU projects set `OTEL_EXPORTER_OTLP_ENDPOINT=https://logfire-eu.pydantic.dev`. Restart the server and check for the service named `intentkit`.

A standard OTLP/HTTP collector also works. Leave the token unset and configure `OTEL_EXPORTER_OTLP_ENDPOINT` and optional `OTEL_EXPORTER_OTLP_HEADERS`. Leave both endpoint and token unset to disable export. Console logging stays enabled.

Traces include identifiers, duration, model, token usage and estimated cost. Prompt and response capture is off by default. Enabling `OTEL_CAPTURE_CONTENT=true` can expose personal or sensitive content. Tool arguments and results remain excluded from tool spans.

Each server process reports its own instance ID along with Go runtime and database pool metrics. When checking a rollout, filter by service version and count distinct instances reporting in the latest interval. An old and a new process can both appear during a rolling update.
