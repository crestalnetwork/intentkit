# Operations

Run the [checks](test.md) before committing. Commit only with explicit approval. Use a one-line conventional commit with a lowercase subject.

For an authorized release, synchronize main, review the changes from the last tag and update release_notes.md and CHANGELOG.md. Use a semantic tag and pass release_notes.md to GitHub Releases. A published release builds the server image and the public release also builds the single-user frontend. Stable releases update latest and prod. Verify image digests, database migrations and service health. Keep deployment credentials and private history out of public snapshots.

Back up PostgreSQL, object storage and encryption keys. Rehearse `intentkit migrate` against a restored database with the new server before switching traffic. Use an empty database for a fresh installation. Existing Go databases and the v2.42.0 schema are supported. Earlier schemas must first be upgraded to a supported revision using the matching old release. Stop old workers and channel adapters before starting the new server. Keep the previous volumes until you have verified access and message history.
