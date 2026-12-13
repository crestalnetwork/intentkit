---
title: Configuration
weight: 2
---

Use the repository's `.env.example` to configure a model provider, storage and optional channels. Compose reads `.env`. The binary reads environment variables and mounted secrets under `/run/secrets`. A nonempty secret takes precedence. Keep the encryption key and its identifier across restarts. For a new key use a distinct identifier, prepend it to the comma-separated key list and keep older keys for reads.

Only enable `AWS_S3_BOOTSTRAP` for a dedicated local bucket. It grants anonymous object reads on newly created buckets. Do not expose the object store directly to the internet.
