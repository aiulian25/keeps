# Getting back in and recovering data

## Lost your authenticator?

1. On the sign-in page, enter your username and password.
2. At the code step, choose **Use a recovery code instead**.
3. Enter one of the recovery codes you saved. Each code works once.

Go to **Account → Security → Turn off**. Choose **Use a recovery code instead** and enter a different unused code. If you just signed in with your last code, confirm removal in that same session within ten minutes. Keeps remembers that verification for this step. Do not enter the used code again.

Set up the new authenticator and save the new recovery codes. The old codes no longer work.

## Lost everything (password, authenticator and recovery codes)

Whoever controls the server can reset the administrator. You don't need a shell inside the container.

1. Stop Keeps:

   ```bash
   docker compose stop keeps
   ```

2. Ask for a recovery code. The first run prints the instance fingerprint and changes nothing:

   ```bash
   docker compose run --rm keeps recover-admin
   ```

3. Run it again with that fingerprint to confirm:

   ```bash
   docker compose run --rm keeps recover-admin --confirm-instance <fingerprint>
   ```

4. Start Keeps:

   ```bash
   docker compose start keeps
   ```

5. Open `https://<your address>/recover`. Enter the code and choose a new password. The code works once and expires after 15 minutes.

Recovery signs everyone out and removes the authenticator, recovery codes and passkeys. Set them up again under **Account → Security**.

This relies on control of the server. Anyone who can run Docker commands on the host can do it, so protect host access.

## Setup code expired before you finished setup

```bash
docker compose run --rm keeps bootstrap-code
```

This works only before the administrator is created.

## Restoring a backup

**From the app**: **Account → Data → Restore**. Choose the `.keeps.age` file and enter its passphrase.

Keeps checks the whole file before changing anything. If the file is damaged, from a newer version, or the passphrase is wrong, nothing changes.

The browser upload has a separate 200 GiB limit that includes encryption, archive headers and the upload form. If a verified backup is too large to upload, use the stopped-server procedure below. Both restore methods enforce the same [backup limits](install.md#backups).

After a successful browser or command-line restore, everyone is signed out. Prepare any outstanding backup or export downloads again because their old links expire on restore. Start sign-in or passkey setup again. Unfinished passkey requests and administrator reset codes from the backup are discarded. If you need an administrator reset, request a new code on the host.

**Account history returns to the backup date.** Sign in with the password, passkeys and authenticator enrolled then. A password or passkey replaced or removed since that date may work again. Saved authenticator recovery codes also return to their earlier usage state. A code spent after the backup may be usable again, and newer sets may no longer work. Review your account and replace any credentials or recovery codes you no longer trust.

**On a new or broken server** (Keeps stopped):

```bash
docker compose stop keeps
```

```bash
docker compose run --rm -T -v "$PWD/keeps-backup.keeps.age:/restore.keeps.age:ro" keeps restore /restore.keeps.age --passphrase-stdin < passphrase.txt
```

Check the result before restarting. If the command failed, follow [A restore went wrong](#a-restore-went-wrong) below.

```bash
docker compose start keeps
```

Use `--identity-file` for backups made with an age key.

**A backup with missing files.** If a photo or document was already missing from storage when the backup was made, the backup can't contain it. Keeps lists each one (file name and item) and asks before restoring: in the app, choose **Restore without them**; on the command line, add `--accept-incomplete`. Everything else is restored, so keep incomplete backups rather than deleting them. A file can also be **damaged**: still there, but no longer matching the size and checksum recorded when it was uploaded (disk or storage errors). Keeps reports damaged files the same way, by name and item, keeps their bytes in the backup in case they're still useful, and asks before restoring. A damaged original can only be put right from an older backup that still has the good copy, or by uploading the file again.

After a successful restore, the command prints the exact path of a new `rollback-<time>-<random>` folder inside the data volume. It holds the previous data if there was an earlier installation. On a new server it may contain only empty folders. Each restore makes its own folder and leaves older ones alone. Once you have checked the restore, delete that folder to free space.

Passkeys only work if Keeps is still served from the same hostname as when they were added.

## A restore went wrong

If opening the restored database, signing everyone out or recording the restore fails after replacement, Keeps tries to put the previous installation back and checks that it opens.

**Command-line restore**

- **Previous data put back and checked** means the restore failed but Keeps reopened your previous installation. You can restart it with that data.
- **No previous database** means there was no installation to put back. The restored database, key and files remain in the data directory, but the restore did not finish and old sessions may remain. Keep Keeps stopped. Preserve the entire volume and the original backup. Resolve the reported error and retry with a verified backup in a separate empty volume.
- **Do not start Keeps** also applies if the previous data is incomplete or Keeps cannot confirm recovery. Copy the whole volume before making changes. Inspect both printed paths. Some or all of the previous files may already have moved back to the data directory, so the rollback folder alone may be incomplete. Keep the database, key and files from the same installation together. If in doubt, restore a verified backup into a separate empty volume.

**Browser restore**

**The browser closed or lost its connection during a restore.** Until the file is fully checked, nothing changes. Once replacement starts, the running server finishes the restore or tries to put the previous data back even if the page closes. If the server also stopped, check the logs for **recovery needed** before trying again.

### Recovery needed after a restore or restart

Before moving any files, Keeps writes `restore-pending.json` at the top of the data volume. It clears that record only after the restore completes or the previous installation is back and opens successfully. If the process stops in between, startup and commands that could change the data refuse to proceed. A damaged or unreadable record also blocks startup. Older `rollback-*` folders alone do not block startup.

1. **Keep the service stopped.** Disable automatic restarts and scheduled commands. Preserve the original encrypted backup and copy the entire volume, including the pending record, before moving anything. Work on a separate copy.
2. Read the CLI error or server logs. They list the live data directory and, when recorded, the exact rollback and staging directories for this attempt. Check where `keeps.db`, its `-wal` and `-shm` files, `keys/instance.key` and `blobs/` survived. A folder can be empty or hold only some components. A file listed as present may still belong to a different installation. Never choose a rollback by timestamp alone.
3. **If the set is uncertain, use a verified backup on a separate empty volume** using the stopped-server procedure above. This also completes sign-out if an interrupted restore left old sessions in the replacement database. Keep the affected volume untouched. Do not bypass the record to start an unconfirmed replacement.
4. **Only if you have verified the complete previous installation**, place that matching database, any associated SQLite sidecars, key directory and blobs together at the top of the offline working copy. Keep unrelated sidecars separate. Validate the database and matching files before allowing writes. If the record is unreadable or you cannot identify the matching set, use step 3.
5. To acknowledge that manual recovery, with Keeps still stopped, move the working copy's `restore-pending.json` to a new, unused name such as `restore-pending.json.reviewed`. Retain it with the recovery evidence. This permits startup on that copy. It does not repair or validate files. Start Keeps on the recovered copy, check sign-in, items and documents, and only then resume scheduled work. If a check fails, stop and return to step 3.

Keep the untouched volume and backup until you have verified recovery. Inspecting the files and preserving their original relationships matters even if the database opens.
