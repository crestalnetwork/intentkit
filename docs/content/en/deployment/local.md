---
title: Local Preview
weight: 0
---

From the repository root, run `cp .env.example .env`. Set a model provider key in `.env`, for example `OPENROUTER_API_KEY`. Protect the file with `chmod 600 .env`.

```sh
docker compose up -d --build --wait
curl -fsS http://localhost:8000/ready
```

Open [localhost:3000](http://localhost:3000). The local API has no authentication. Keep the published ports on loopback. Use `docker compose down` to stop the services and retain their volumes.
