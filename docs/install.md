# Installing Keeps

Keeps runs as one container on a **Linux amd64** host. Other architectures (ARM, Raspberry Pi) are not supported.

You need Docker Engine with the Compose plugin, and an **HTTPS address** for Keeps (for example `https://keeps.example.com`). HTTPS is required: browsers only allow sign-in cookies and passkeys on secure addresses.

Pick one of three setups:

| You have…                                                     | Use                                                           |
| ------------------------------------------------------------- | ------------------------------------------------------------- |
| A reverse proxy on this host already (Caddy, nginx, Traefik…) | [A. Behind your proxy](#a-behind-your-existing-reverse-proxy) |
| A domain pointing at this host, and nothing on ports 80/443   | [B. Keeps with Caddy](#b-keeps-with-caddy-automatic-https)    |
| Your own trusted certificate files and no proxy               | [C. Direct TLS](#c-direct-tls-with-your-own-certificate)      |

## A. Behind your existing reverse proxy

1. Download `docker-compose.yml` and `.env.example` from the repository into a new folder, and rename `.env.example` to `.env`:

   ```bash
   curl -fLO https://raw.githubusercontent.com/aiulian25/keeps/main/docker-compose.yml
   ```

   ```bash
   curl -fL -o .env https://raw.githubusercontent.com/aiulian25/keeps/main/.env.example && chmod 600 .env
   ```

2. In `.env`, set `APP_ORIGIN` to the exact HTTPS address people will type, with no trailing slash:

   ```dotenv
   APP_ORIGIN=https://keeps.example.com
   ```

3. Point your proxy at `http://127.0.0.1:6030`. By default Keeps listens only on this host's loopback interface. Allow large uploads: backups can be several gigabytes. Keeps accepts a slow restore upload as long as data keeps arriving (it stops one that sends nothing for 2 minutes, or runs over 12 hours), and lets a backup download take as long; set your proxy's body size and upload/download timeouts to allow the same (for nginx: `client_max_body_size`, `client_body_timeout`, `proxy_read_timeout`, `proxy_send_timeout`).
4. Start Keeps:

   ```bash
   docker compose up -d
   ```

5. Find the one-time setup code in the logs:

   ```bash
   docker compose logs keeps | grep "setup code"
   ```

6. Open your address. Enter the setup code, a household name, a username and a password.

That's it. Nothing else needs configuring: Keeps generates its own secrets.

**If your proxy runs in a container or on another machine**, it cannot reach `127.0.0.1` on this host. Set `KEEPS_BIND_ADDRESS` in `.env` to this machine's LAN address and point the proxy there, or put both on a shared Docker network, point the proxy at `http://keeps:6030` and remove the `ports:` entry.

**Client IP addresses.** Keeps ignores `X-Forwarded-For` by default. If you want per-client rate limiting behind your proxy, set `KEEPS_TRUSTED_PROXIES` to the proxy's address, for example `KEEPS_TRUSTED_PROXIES=127.0.0.1`.

**Sign-in delays.** Keeps counts failed password attempts separately by username and client address. A fifth failure starts a one-second delay. Further failures double the delay up to five minutes. Each counter resets after 15 minutes without another failure following the end of its delay. A correct password clears that username’s counter. Anyone sharing the same client address still shares its delay.

## B. Keeps with Caddy (automatic HTTPS)

Use the files in `deploy/proxy/`. Caddy is an extra container: it obtains a certificate for your domain and forwards to Keeps.

1. Make sure your domain's DNS points at this host and that ports 80 and 443 are free.
2. Copy `deploy/proxy/compose.yaml`, `deploy/proxy/Caddyfile` and `deploy/proxy/.env.example` into a folder. Rename `.env.example` to `.env` and set `KEEPS_DOMAIN=keeps.example.com`.
3. Run `docker compose up -d`, then follow steps 5–6 of setup A.

## C. Direct TLS with your own certificate

Use `deploy/direct-tls/compose.yaml` with the `.env.example` from the repository root, renamed to `.env`. Keeps serves HTTPS itself on host port 443.

1. Put `fullchain.pem` and `privkey.pem` in a `certs` folder next to the compose file. They must be readable by user ID 74532 (`chmod 644`, or `chown 74532`).
2. Set `APP_ORIGIN` in `.env` to the hostname on the certificate.
3. Run `docker compose up -d`, then follow steps 5–6 of setup A.

Renew certificates by replacing the files, then run `docker compose restart keeps`.

## Passkeys and addresses

Set `APP_ORIGIN` to the browser origin only, without a path, trailing slash, query or fragment. Use a lowercase ASCII hostname. For an internationalized hostname, use its ASCII (Punycode) spelling. Keeps stops at startup and shows the corrected setting for a mixed-case or internationalized hostname so you can review the passkey identifier before changing it.

Keeps treats `https://keeps.example.com:443` as `https://keeps.example.com`. Keep a nondefault port such as `:8443` in the setting. In development only, `KEEPS_DEV_LOOPBACK=1` permits `http://localhost` and its default port 80 is omitted. An IPv6 address needs brackets, as in `https://[2001:db8::1]:8443`.

Passkeys belong to the hostname in `APP_ORIGIN`. Removing a default port leaves that identifier unchanged.

- They work at `https://keeps.example.com`.
- Keeps disables passkeys on IP addresses, including HTTPS. The only HTTP exception for passkeys is development on `localhost`.
- Before changing the hostname or correcting a previous passkey identifier, verify password access and any required second factor. A different relying party ID requires enrolling passkeys again. Keep the old deployment available during that transition if needed.

## Storage

All data lives in the `keeps_data` volume, mounted at `/data`. Keep it on local disk: the SQLite database must not live on SMB or NFS shares. Backups can go anywhere.

**Using a host folder instead of a named volume.** Keeps runs as user 74532 and never starts as root to fix permissions. Prepare the folder first:

```bash
sudo mkdir -p /srv/keeps-data
```

```bash
sudo chown 74532:74532 /srv/keeps-data
```

```bash
sudo chmod 700 /srv/keeps-data
```

Then replace `keeps_data:/data` with `/srv/keeps-data:/data`. If the folder isn't writable, Keeps stops with a message saying so. Don't use `chmod 777`.

## Backups

Back up from the app (**Account → Data → Back up now**), or from the host on a schedule. For scheduled backups, use an [age](https://age-encryption.org) public key so no passphrase is stored on the server:

```bash
docker compose run --rm keeps backup --recipient age1yourpublickey...
```

The file appears in `/data/backups` inside the volume. **Copy it to another machine or disk**: a backup on the same disk does not survive a disk failure. For example, a daily systemd timer or cron job could run the command above, then copy the newest file elsewhere with `rsync`.

To check a backup, replace `example.keeps.age` with your backup's filename.

```bash
docker compose run --rm -T keeps verify-backup /data/backups/example.keeps.age --passphrase-stdin < passphrase.txt
```

Use `--identity-file` instead if the backup was made with a key.

`verify-backup` checks every file against the backup's checksums, the database's integrity, and every photo and document the database refers to. It exits with an error for a wrong passphrase, a damaged backup, or a backup with missing or damaged files.

**Space for verification.** All three Compose recipes default to `TMPDIR=/data`. Allow free space on that local volume for the **extracted database** plus SQLite working space for each concurrent check. Keeps streams the attachments and extracts only the database into a private `keeps-verify-*` directory. It removes that directory on success or failure. Restore uses its own `/data/restore-staging` directory.

If your shell or `.env` specifies `TMPDIR`, it must point to a writable directory **inside the container**. To force the default or use an older Compose file, add `-e TMPDIR=/data` before `keeps` in the verification command. The container's `/tmp` holds only 64 MiB.

For a larger scratch disk, prepare a private local folder writable by user 74532, then add `-v /srv/keeps-scratch:/scratch -e TMPDIR=/scratch` before `keeps`. If space runs out, free space or select a larger folder and check the same backup again. An older image can report a full temporary directory as `backup_damaged`.

When running the updated CLI directly, an explicit `TMPDIR` takes priority over `KEEPS_DATA_DIR`. If neither is set, verification uses the system temporary directory.

`backup` and `verify-backup` say **complete** only when every referenced photo and document is in the file, and every original matches the size and SHA-256 recorded when it was uploaded. If some were missing from storage or damaged, they still keep or check the backup, list the missing files, and exit with an error, so a scheduled job notices.

**Backup limits.** Creating, verifying and restoring a backup use the same limits. The database, instance key, stored files and manifest together can contain up to 200 GiB across at most 1,000,000 entries. The manifest itself can be up to 64 MiB, each stored file up to 20 MiB, and the instance key must be exactly 32 bytes. A backup outside these limits cannot be used, even if you accept missing files.

Backups and exports from the app are written completely on the server before the download starts. They need free space in the data volume roughly the size of the backup, and each link expires 15 minutes after preparation finishes. Keeps removes the file when the transfer ends, even if it runs past expiry. While the server runs, it sweeps unused expired files within one additional minute. Startup and resume after restore also sweep abandoned files. Keeps logs cleanup failures and retries on the next sweep.

## Network hardening (recommended)

Keeps fetches public product pages when you paste a link. It refuses private and local addresses. You can also stop the container reaching your LAN at the network level, for example with firewall rules on the Docker bridge, so the app is never the weak point.

## Security defaults already in the compose file

The compose file already sets all of these; you don't need to change anything:

- runs as non-root user 74532
- read-only root filesystem
- all Linux capabilities dropped
- `no-new-privileges`
- memory, CPU and process limits
- no Docker socket
- no privileged mode

The image has no shell or package manager.

Rootless Docker is recommended where available. Keeps' own release checks have not yet been run on a rootless Docker host.

## Verifying release images

Each release image prints its own version:

```bash
docker run --rm --network none ghcr.io/aiulian25/keeps:<version> version
```
