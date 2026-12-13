## IntentKit 4.0.3

- The public Docker Compose images now run natively on Linux amd64 and arm64. This avoids the Go runtime crash reproduced when emulating the amd64 server on Apple Silicon.
- The memory tool now tells the model that a claim can contain up to 300 characters and supporting evidence up to 1500 characters. It reports when text was shortened and gives the actual length of an oversized claim so the model can revise it.
- Tool traces include the reason for memory refusals and the HTTP status of failed upstream tool requests in `intentkit.tool.error_code`. Tool inputs, responses and error messages stay out of these traces.

### Deployment

There are no new database migrations or configuration changes from 4.0.2. Existing memory entries and storage limits are unchanged. For Docker Compose, use the attached `intentkit-compose-4.0.3.tar.gz` and retain your project name, volumes, encryption keys and `.env`.

For older releases, follow the [v4 upgrade instructions](https://github.com/crestalnetwork/intentkit#upgrade-to-v4).
