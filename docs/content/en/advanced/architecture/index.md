---
title: Architecture
weight: 1
---

The Go server hosts the API, agent engine, channels, background tasks and maintenance jobs. PostgreSQL stores agents, chats, tool selections and scheduled work. Redis coordinates cancellation, limits and locks across replicas. S3-compatible storage holds attachments. The single-user Next.js interface connects to local mode. Team mode verifies user identity and team membership.
