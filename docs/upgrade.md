# Upgrading Keeps

The compose files run one exact release, pinned by version and digest (`ghcr.io/aiulian25/keeps:<version>@sha256:<digest>`). The same file always runs the same image, so you can always tell which one is deployed and go back to it. Keeps never updates itself.

1. **Back up first**: **Account → Data → Back up now**, or run `docker compose run --rm keeps backup ...` (see install.md).
2. In `.env`, set `KEEPS_IMAGE` to the release you want from the [list below](#releases):

   ```dotenv
   KEEPS_IMAGE=ghcr.io/aiulian25/keeps:<version>@sha256:<digest>
   ```

   Downloading the newest `docker-compose.yml` instead works too: it pins the newest release.

3. Pull and restart:

   ```bash
   docker compose pull
   ```

   ```bash
   docker compose up -d
   ```

4. Check the logs, then sign in. **Account → Data → About Keeps** shows the version:

   ```bash
   docker compose logs keeps
   ```

Before changing the database layout, Keeps saves a copy in `/data/backups/pre-migration-<version>-<time>.db`.

**Schema 10 changes save retries.** Earlier versions stored keys without enough information to verify the original item. The upgrade preserves existing items and reserves old keys. If a pending save returns `410 idempotency_result_gone`, check your inventory before starting another save. See the [API guide](api.md) for key limits and retention. Rolling back to an earlier schema requires a pre-upgrade backup.

**Schema 11 refreshes seller search.** The upgrade corrects outdated seller names in the search index for active items. It leaves the purchases, item revisions and other search fields unchanged.

## Rolling back

Keeps refuses to open a database written by a newer version. It will not run an old binary on a newer schema. To go back:

1. Set `KEEPS_IMAGE` in `.env` back to the release you had, from the list below, and run `docker compose up -d`.
2. If the newer release changed the database (the list says so), restore the backup you made before upgrading first (see recovery.md).

## Following every 0.x release

To get each new 0.x release with a plain `docker compose pull`, opt in to the moving tag in `.env`:

```dotenv
KEEPS_IMAGE=ghcr.io/aiulian25/keeps:0
```

The same command can then run different images on different days. Note the version under **Account → Data** before each upgrade, so you know which release to return to.

## Releases

| Version | Image                                                                                                   | Database change |
| ------- | ------------------------------------------------------------------------------------------------------- | --------------- |
| 0.5.0   | `ghcr.io/aiulian25/keeps:0.5.0@sha256:ac9954963e2b33e3036ca3ba935c71bcd98a78b8295054f9bf55b2f18903128b` | Yes             |
| 0.4.1   | `ghcr.io/aiulian25/keeps:0.4.1@sha256:34af5beaf1fd60cd14d6c536ce488e6451fd0dcded8bb101da6c091b87e0c849` | No              |
| 0.4.0   | `ghcr.io/aiulian25/keeps:0.4.0@sha256:fd25cb7de732a0b647854f0331a657955504d9d72486703e1e8a97cdecc21808` | No              |
| 0.3.0   | `ghcr.io/aiulian25/keeps:0.3.0@sha256:701647bb957181eb0c15875817f7e205638d891490176a3f116f1d0d79b618b7` | No              |
| 0.2.0   | `ghcr.io/aiulian25/keeps:0.2.0@sha256:1669a6028afe827f808f0fc47b536989cb0a6421491d313dcf6981d6633a02ec` | Yes             |
| 0.1.1   | `ghcr.io/aiulian25/keeps:0.1.1@sha256:8abfbd79f8f802d0b5f1ad966b4f81b47e59d312f3967b4574af25f77ecead6b` | No              |
| 0.1.0   | `ghcr.io/aiulian25/keeps:0.1.0@sha256:991758ec3eb673a2cc1db8f9fbdaccb875a98d4889d4da076b2c198f115bc367` | First release   |
