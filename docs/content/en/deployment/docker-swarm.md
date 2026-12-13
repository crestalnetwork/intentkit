---
title: Team deployment
weight: 2
---

Use the server image with `-mode team` behind your own gateway. Configure Supabase authentication, shared PostgreSQL, Redis, storage and consistent encryption keys. Mount secrets on every replica. Keep the local unauthenticated API off public networks. The scheduler and channels run inside the server.

On port 8000, check `/health` for liveness and verify that each new task returns HTTP 200 from `/ready` before sending traffic to it. A dependency outage can make every replica temporarily unready. Check the database, Redis and object storage before restarting tasks.

Back up PostgreSQL, object storage and encryption keys. Rehearse `intentkit migrate` against a restored database with the new server before switching traffic. Use an empty database for a fresh installation. Existing Go databases and the v2.42.0 schema are supported. Earlier schemas must first be upgraded to a supported revision using the matching old release. Stop old workers and channel adapters before starting the new server. Keep the previous volumes until you have verified access and message history.
