# Keeps API v1

The web app and any future client (for example a Linux desktop app) use the same JSON API under `/api/v1` on the configured `APP_ORIGIN`.

## Stability promise

Within `v1`, changes are additive only: new endpoints, new optional request fields and new response fields. Clients must ignore response fields they do not know. Removing or renaming anything requires `/api/v2`.

## Conventions

- **Requests and responses** use JSON (`Content-Type: application/json`) for backup and export preparation and other ordinary API calls. Uploads use `multipart/form-data`. Successful file downloads return binary or text content.
- **Unknown request fields are rejected** with `400 invalid_request`, so a client can never set ownership or role fields by accident.
- **Errors** always have this shape:

  ```json
  {
    "code": "invalid_item",
    "message": "Check the highlighted fields.",
    "fields": { "name": "Enter a name." }
  }
  ```

  `code` is stable and meant for programs; `message` is plain English for people; `fields` is present for field-level problems.

- **Password length** requires at least 10 Unicode code points and at most 1,024 UTF-8 bytes. Both `password_too_short` and `password_too_long` identify `newPassword` for account password changes and host recovery. Setup length errors and an incorrect current password identify `password`.
- **Session expiry** on a protected request is indicated by `401 unauthenticated`. A `401 invalid_credentials` or `401 passkey_rejected` rejects the submitted proof. Keep the current screen open and allow another attempt.
- **Authentication** is a server-side session cookie (`__Host-keeps_session`, `HttpOnly`, `Secure`, `SameSite=Lax`).
- **CSRF**: every `POST`, `PUT`, `PATCH` and `DELETE` needs:
  - an `Origin` header exactly equal to `APP_ORIGIN`, and
  - an `X-CSRF-Token` header with the token from `GET /api/v1/session`.
- **Recent confirmation**: some endpoints need the user to have confirmed their identity within the last 10 minutes (`POST /api/v1/account/reauthenticate`). Otherwise they return `403 reauthentication_required`. These are marked † below.
- **Concurrency**: `PUT /api/v1/items/{id}` requires `If-Match: "<revision>"`. A stale revision returns `409 edit_conflict`.
- **Save retries** on `POST /api/v1/items` and `POST /api/v1/imports/{id}/save` accept an optional `Idempotency-Key` header. Generate a fresh key for each intended save and reuse it if the response is lost.
  - Keys are case-sensitive and can be 1–255 bytes. Omit the header or leave it empty to disable replay. Longer keys return `400 invalid_idempotency_key` without truncation.
  - A key is scoped to the household, user and operation. Manual creation and each import draft have separate scopes. Within a scope the first successful save wins. A retry returns `201` with that item's current data, even after a restart or draft cleanup. The request body cannot overwrite it.
  - Keys remain reserved for the account's lifetime. Permanent deletion returns `410 idempotency_result_gone` on retry, even if another item takes the same ID. Keys recorded before schema 10 also return `410` because their original operation and item cannot be verified. For manual saves this includes matches against an old 100-byte prefix. Check the inventory before starting a new save.
  - Saving a completed import again with a different or missing key returns `409 import_already_saved` while the draft exists and `404` after cleanup.
- **Money** is a decimal string plus an ISO 4217 code, for example `{ "amount": "79.00", "currency": "GBP" }`. Unknown is `null`, never `0`. Use a dot for decimals. A comma is accepted only as a thousands separator in an amount that also has a decimal dot (`1,234.50`); other commas (`79,99`, `1,234`) are refused with a `pricePaid` field error rather than guessed.
- **Dates**: `{ "value": "2024-03-12", "precision": "date" }` or `{ "value": "2024-03-12T14:30", "precision": "datetime" }`. Unknown is `null`.

## Health (no authentication, no data)

| Method | Path       | Purpose                                           |
| ------ | ---------- | ------------------------------------------------- |
| GET    | `/healthz` | Liveness: `ok`                                    |
| GET    | `/readyz`  | Readiness: database open and data volume writable |

## Setup and sign-in (public, origin-checked)

| Method | Path                              | Purpose                                                                                                           |
| ------ | --------------------------------- | ----------------------------------------------------------------------------------------------------------------- |
| GET    | `/api/v1/bootstrap`               | `{claimed, passkeysAvailable}`                                                                                    |
| POST   | `/api/v1/bootstrap`               | Claim the instance: `{setupCode, householdName, username, password}`. Returns `410 setup_code_used` once claimed. |
| POST   | `/api/v1/sessions`                | Password sign-in: `{username, password}` → `{awaitingSecondFactor}`                                               |
| POST   | `/api/v1/sessions/second-factor`  | `{code}` or `{recoveryCode}` completes a pending sign-in                                                          |
| POST   | `/api/v1/sessions/passkey/begin`  | Starts a discoverable passkey login → `{challengeId, options}`                                                    |
| POST   | `/api/v1/sessions/passkey/finish` | `{challengeId, credential}`                                                                                       |
| POST   | `/api/v1/recover`                 | `{code, newPassword}` using a code from `keeps recover-admin`                                                     |

## Session and account

| Method | Path                                | Purpose                                                                   |
| ------ | ----------------------------------- | ------------------------------------------------------------------------- |
| GET    | `/api/v1/session`                   | Current account, including `csrfToken`                                    |
| GET    | `/api/v1/about`                     | `{version}`: the running Keeps release, or `dev` for a local build        |
| DELETE | `/api/v1/session`                   | Sign out                                                                  |
| GET    | `/api/v1/sessions`                  | Active sessions                                                           |
| DELETE | `/api/v1/sessions/{id}`             | Sign out one session                                                      |
| POST   | `/api/v1/sessions/revoke-others`    | Sign out every other session                                              |
| GET    | `/api/v1/account`                   | Same as `GET /session`                                                    |
| PATCH  | `/api/v1/account`                   | `{displayName?, theme?, householdName?, currency?}`                       |
| POST   | `/api/v1/account/reauthenticate`    | `{password, code?, recoveryCode?, forTotpDisable?}`                       |
| POST   | `/api/v1/account/password`          | `{password, newPassword, code?, recoveryCode?}`; signs out other sessions |
| POST   | `/api/v1/account/totp` †            | Begin authenticator setup → `{secret, uri, qrCode}`                       |
| POST   | `/api/v1/account/totp/confirm` †    | `{code}` → `{recoveryCodes}` (shown once)                                 |
| DELETE | `/api/v1/account/totp` †            | Turn off with `{code}` or `{recoveryCode}` (see below)                    |
| POST   | `/api/v1/account/recovery-codes` †  | New recovery codes (old ones stop working)                                |
| POST   | `/api/v1/account/passkeys/begin` †  | Begin passkey registration                                                |
| POST   | `/api/v1/account/passkeys/finish` † | `{challengeId, name, credential}`                                         |
| PATCH  | `/api/v1/account/passkeys/{id}`     | `{name}`                                                                  |
| DELETE | `/api/v1/account/passkeys/{id}` †   | Remove a passkey                                                          |

### Selecting a passkey or session

Each passkey in the account response and each entry in `GET /api/v1/sessions` includes an opaque `generation` string alongside its numeric `id`. Keep them together when selecting a row. Send the selected generation as a single quoted `If-Match` header when renaming or removing a passkey or deleting one session. For example, a response containing `"generation":"0123456789ABCDEF0123456789ABCDEF"` requires `If-Match: "0123456789ABCDEF0123456789ABCDEF"`. The generation identifies the enrollment or session and stays stable through renames and normal use.

Older clients that omit this header receive HTTP 428 (`generation_required`). Reload the web app or update the API client. A stale, missing or unowned entry returns HTTP 404 (`not_found`), as does a wildcard. Refresh the list and ask the user to select again. Never automatically retry against another generation at the same ID. Storage errors return HTTP 500 (`internal_error`) and can be retried with the original selection. Authentication, CSRF and recent confirmation requirements still apply.

Migration 0013 assigns generations to existing entries on upgrade, including older restored databases. It preserves numeric IDs, credential bytes and session references.

### Session rotation for authenticator changes

Successful authenticator confirmation, removal and recovery-code regeneration replace the caller’s cookie and return the matching CSRF value in the `X-CSRF-Token` response header. Use that pair for subsequent writes. These three operations end every previous full session and pending password login for the same user. Starting setup alone does not rotate the session. Rotation preserves the existing absolute expiry and recent-confirmation deadline.

Confirmation and regeneration return plaintext recovery codes only in the successful response. Display them immediately. If a later account refresh fails, retry only the refresh. Repeating regeneration invalidates the codes just issued.

### Turning off an authenticator

All sign-in methods, including passkeys, require recent confirmation and proof of the current authenticator or an unused recovery code. Send one fresh code in the DELETE body. A rejected code returns `400 invalid_code` and leaves enrollment intact.

If confirmation has expired, reauthenticate with the password, one factor and `forTotpDisable: true`. Then send `{}` to DELETE. This avoids submitting the code twice. Using the final recovery code at sign-in or reauthentication also enables this path. The account field `totpDisableVerified` indicates when this session can use `{}`. The proof expires with the ten-minute confirmation window and is tied to the session, confirmation timestamp and current enrollment. A new confirmation supersedes it. Successful removal deletes the enrollment and recovery codes and ends other sessions.

## Items

Items with `deletedAt` are read-only until restored. Direct reads, history,
previews and downloads remain available. Clients should offer Restore and
hide edit controls. A stale replacement still returns 409 `edit_conflict`.
Reload the item and check `deletedAt` before retrying. With the current
revision, replacement returns 404, as do valid requests to change parts,
units, file links or the primary photo of a deleted item.

Files linked only to deleted items reject renames and bookmark changes
with 404. Shared files and purchase details remain shared and can still
change through active items. Restore advances the revision and enables
edits again. Permanent deletion removes item access and releases exclusive
files immediately from the API. Physical cleanup follows the existing
storage grace period.

| Method | Path                                            | Purpose                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| ------ | ----------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| GET    | `/api/v1/items`                                 | List. Query: `q, room, category, tag, collection, condition, inWarranty=1, unassigned=1, hasReceipt=1, priceKnown=1, deleted=1, sort=newest\|purchased\|name, cursor, limit` → `{items, total, nextCursor}`                                                                                                                                                                                                                                                |
| GET    | `/api/v1/items/totals`                          | Price-paid totals per currency (never summed across currencies)                                                                                                                                                                                                                                                                                                                                                                                            |
| GET    | `/api/v1/items/room-costs`                      | Price paid × quantity per room, across all rooms, and for items not in a room: `{rooms: {<id>: {totals, pricedItems, unpricedItems}}, allRooms, unassigned}`; totals are per currency, never summed across currencies                                                                                                                                                                                                                                      |
| POST   | `/api/v1/items`                                 | Create; only `name` is required. Response includes `possibleDuplicates`. Optional `measurements`: `{width, height, depth, lengthUnit (mm                                                                                                                                                                                                                                                                                                                   | cm  | m   | in  | ft), weight, weightUnit (g | kg  | lb  | oz), fitNote}`with values as decimal strings above 0, kept exactly; a unit is required for any value given, and all-blank clears them. With`purchaseId`, the item joins that purchase: blank `seller`, `orderReference`and`purchaseDate` keep the stored values, and stated ones replace them for every item sharing it. Editing an item that already belongs to the purchase (`PUT`) replaces its facts, including clearing them. An unknown purchase returns 404 `purchase_not_found`. |
| GET    | `/api/v1/items/{id}`                            | Full item (`ETag` = revision)                                                                                                                                                                                                                                                                                                                                                                                                                              |
| PUT    | `/api/v1/items/{id}`                            | Replace all editable fields (`If-Match` required)                                                                                                                                                                                                                                                                                                                                                                                                          |
| GET    | `/api/v1/items/{id}/history`                    | Change history                                                                                                                                                                                                                                                                                                                                                                                                                                             |
| DELETE | `/api/v1/items/{id}`                            | Move to Recently deleted                                                                                                                                                                                                                                                                                                                                                                                                                                   |
| POST   | `/api/v1/items/{id}/parts`                      | Record a compatible part or consumable: `{name, partNumber, note, sourceUrl}` (name required; `sourceUrl` is an http(s) reference, never fetched). Parts appear in the item as `parts`.                                                                                                                                                                                                                                                                    |
| PUT    | `/api/v1/items/{id}/parts/{partId}`             | Replace a recorded part                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| DELETE | `/api/v1/items/{id}/parts/{partId}`             | Remove a recorded part                                                                                                                                                                                                                                                                                                                                                                                                                                     |
| POST   | `/api/v1/items/{id}/units`                      | Identify one unit of an item bought as several: `{label, serialNumber}` (at least one). Units appear in the item as `units`, in the order added, and are found by search. The item keeps its quantity, price, purchase and receipts. Refused with `all_units_identified` once every unit of the quantity is identified, or `too_many_units` past 100. Lowering an item's quantity below its identified units returns `quantity_below_units` on `quantity`. |
| PUT    | `/api/v1/items/{id}/units/{unitId}`             | Replace a unit's label and serial number                                                                                                                                                                                                                                                                                                                                                                                                                   |
| DELETE | `/api/v1/items/{id}/units/{unitId}`             | Remove an identified unit                                                                                                                                                                                                                                                                                                                                                                                                                                  |
| POST   | `/api/v1/items/{id}/restore`                    | Restore from Recently deleted                                                                                                                                                                                                                                                                                                                                                                                                                              |
| DELETE | `/api/v1/trash/{id}`                            | Permanently delete an item that is already in Recently deleted                                                                                                                                                                                                                                                                                                                                                                                             |
| POST   | `/api/v1/items/{id}/attachments`                | `{attachmentIds}`: invoices attach to the item's purchase, so they are shared with other items from the same purchase                                                                                                                                                                                                                                                                                                                                      |
| DELETE | `/api/v1/items/{id}/attachments/{attachmentId}` | Detach a file                                                                                                                                                                                                                                                                                                                                                                                                                                              |
| PUT    | `/api/v1/items/{id}/primary-photo`              | `{attachmentId}`                                                                                                                                                                                                                                                                                                                                                                                                                                           |

### Current field sources

The full item returns `fieldSources` for current values with a recorded origin. A missing key means the origin is unknown. The source of an entry in `/items/{id}/history` describes that save as a whole.

For a reviewed import, `name`, `description`, `brand`, `model` and `seller` can be `import` when the saved value matches the suggestion. Show `listing.sourceHost` and `listing.retrievedAt` for those fields when available. A correction is `user`. Later edits update only changed fields. When a shared seller changes, siblings record a user change without borrowing the other item's listing. A blank seller inherited on joining a purchase has no new attribution. The listing price never supplies `pricePaid`.

### Joining a purchase

An item with only a name or price paid has `purchaseId: 0`. Adding a seller, order reference, purchase date or invoice establishes a purchase. Only offer sharing when the item has a positive purchase ID.

When creating another item from that purchase, send both `purchaseId` and the exact `purchaseCreatedAt` string from the item detail. This timestamp identifies when Keeps created the purchase record and is separate from the editable purchase date. An absent purchase or mismatched timestamp returns `404 purchase_not_found` before any changes. Keep the draft and let the user decide whether to save separately. Only after that choice should a client remove both fields or send a zero ID without the timestamp.

Existing clients can still join by ID alone. An ID alone cannot distinguish a deleted purchase from a new one that reused the same number.

## Rooms, categories, tags, collections

`{kind}` is `rooms`, `categories`, `tags` or `collections`.

Item and preset saves trim group names and collapse runs of whitespace before enforcing the 80-character limit. Tags and collections each allow up to 50 distinct nonblank names, ignoring case. Validation errors identify `room`, `category`, `tags` or `collections` on the item or preset. Standalone group requests use `name`.

Renaming or deleting a group advances each member item's revision once, including when a deletion moves items to another room or category. An open item form with the old revision receives `409 edit_conflict`. Reload the item and reapply the intended changes to its current groups. Resubmitting the same name after whitespace cleanup or changing only a room's description or photo leaves item revisions unchanged.

| Method | Path                         | Purpose                                                                                 |
| ------ | ---------------------------- | --------------------------------------------------------------------------------------- |
| GET    | `/api/v1/groups/{kind}`      | `[{id, name, itemCount, thumbnailIds}]`; rooms also include `description` and `photoId` |
| POST   | `/api/v1/groups/{kind}`      | `{name}`; rooms also accept optional `description` and `photoId`                        |
| PATCH  | `/api/v1/groups/{kind}/{id}` | `{name?}`; rooms also accept `description?` and `photoId?` (`0` removes the photo)      |
| DELETE | `/api/v1/groups/{kind}/{id}` | Optional `?reassignTo=<id>` (rooms and categories). Items are never deleted.            |

## Files

### Resuming file selections

An upload returns an opaque `token` alongside its numeric `id`. Keep both with the file's name and kind. The token identifies that upload even if the file is renamed. The same bytes uploaded again receive a different token. For shop photos, match each selected candidate's `imageIds` to the import draft's `images` metadata.

On resume, read `GET /api/v1/attachments/{id}/metadata` and compare the returned token with the original. If the file is missing, the token differs or the draft has no token, ask the user to remove the reference and choose the file again. Retry temporary errors without discarding selections. For a preview, append `&token=<original token>` to the variant URL. A mismatch returns 404.

On item creation, item update or import save, send the item field `attachmentTokens` in the same order as `attachmentIds`, including when moving the main photo first. The server checks them in the save transaction. A missing file, a mismatched token or a different array length returns `400 attachment_not_found` and rolls back the save. Retain the draft and retry after resolving the affected rows. Older clients can still send IDs alone, which cannot detect ID reuse after upload cleanup.

### File endpoints

| Method | Path                                              | Purpose                                                                                                                                                                                                                                                                                                                                                  |
| ------ | ------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| POST   | `/api/v1/attachments`                             | `?kind=photo\|invoice\|document`, multipart field `file`. JPEG, PNG, WebP or PDF, up to 20 MB.                                                                                                                                                                                                                                                           |
| GET    | `/api/v1/attachments/{id}`                        | `?variant=original\|preview\|thumbnail`. Originals and PDFs are always downloads.                                                                                                                                                                                                                                                                        |
| GET    | `/api/v1/attachments/{id}/metadata`               | Current file metadata with its upload token, scoped to the signed-in household. No file bytes.                                                                                                                                                                                                                                                           |
| PATCH  | `/api/v1/attachments/{id}`                        | `{filename}`                                                                                                                                                                                                                                                                                                                                             |
| GET    | `/api/v1/attachments/{id}/bookmarks`              | Named pages of a document: `[{id, page, label}]`, ordered by page                                                                                                                                                                                                                                                                                        |
| POST   | `/api/v1/attachments/{id}/bookmarks`              | `{page, label}`: name a page (label up to 120 characters; page from 1). The viewer flags bookmarks beyond the file's page count.                                                                                                                                                                                                                         |
| DELETE | `/api/v1/attachments/{id}/bookmarks/{bookmarkId}` | Remove a bookmark                                                                                                                                                                                                                                                                                                                                        |
| GET    | `/api/v1/documents`                               | Invoices and documents across items, one row per item a file belongs to: `?q=`. Without `paged`, the original array of up to 500 rows, newest first. With `?paged=1` (and `cursor` from the previous page): `{documents, total, nextCursor}`, 100 per page, in a stable order (time, then attachment, then item); a bad cursor returns `invalid_cursor`. |

## Link import

Each draft candidate represents one product and at most one offer. Products appear first with their first priced offer (otherwise their first offer), followed by the remaining offers in product and source order. Alternatives for a product share its optional one-based `productNumber` within the draft and its image IDs. Older drafts may omit this number. A missing price is `null` and missing seller or availability is an empty string.

Send the selected candidate’s **zero-based array index** as `candidate` when saving. The listing snapshot uses that candidate’s price. Include the reviewed seller in `item.seller` and leave `item.pricePaid` unset unless the user entered it.

| Method | Path                        | Purpose                                                                                                                                                           |
| ------ | --------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| POST   | `/api/v1/imports`           | `{url}` → draft `{id, state}`. Unusable links fail immediately (`invalid_url`, `not_public`, `private_document_link`).                                            |
| POST   | `/api/v1/imports/page`      | `{url, title, metaTags, structuredData}` read by the "Add to Keeps" browser button from the page the user is viewing; no request is made to the shop for the page |
| GET    | `/api/v1/imports/{id}`      | Draft with `state` (`queued`, `running`, `done`, `failed`, `cancelled`, `saved`), `errorCode`, `candidates`                                                       |
| DELETE | `/api/v1/imports/{id}`      | Cancel                                                                                                                                                            |
| POST   | `/api/v1/imports/{id}/save` | `{candidate, item}`: creates the item. Listing data is stored separately from the price paid.                                                                     |

## Presets

| Method | Path                   | Purpose                                                                                                                                                                                                               |
| ------ | ---------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| GET    | `/api/v1/presets`      | Saved starting details for new items: `[{id, name, room, category, tags, collections, condition, notes, missing}]`. `missing` names groups that don't exist (yet or any more); saving an item with them creates them. |
| POST   | `/api/v1/presets`      | `{name, room, category, tags, collections, condition, notes}`. Only these fields: never serial numbers, prices, purchases or files. A name is required and unique; at least one detail must be filled.                |
| DELETE | `/api/v1/presets/{id}` | Delete a preset                                                                                                                                                                                                       |

## Data

### Download a backup or export

1. Send a JSON `POST` to `/api/v1/backups` or `/api/v1/exports` with the session cookie, `Origin` and `X-CSRF-Token`. A successful request returns `200` with JSON metadata. Review any missing files before continuing.
2. Before handing the file to a browser, check `GET {downloadUrl}/status`. This optional check leaves the link available. If confirmation has expired, reauthenticate and repeat the check using the same link. If the file expired or was already used, prepare a new one.
3. Stream `GET {downloadUrl}` as an attachment. Both GETs require the session cookie and recent confirmation. Neither needs a CSRF token. The file GET is single-use, so use the status endpoint for availability checks.

Earlier v1 documentation incorrectly suggested submitting a `csrfToken` form field. URL-encoded forms cannot prepare a backup or export. Send the token in the header and only the fields listed below in the JSON body.

### Data endpoints

| Method | Path                              | Purpose                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                    |
| ------ | --------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| POST   | `/api/v1/exports` †               | `{format: "csv" \| "archive"}`. Prepares the whole file first, then returns `{downloadUrl, expiresAt, filename, complete, missingFiles}`. The archive holds `items.json` (items, plus `groups`: every room with description and `photoFile`, category, tag and collection, including empty ones), `files/` (originals, each once) and `checksums.sha256`; it leaves out Recently deleted, history, unlinked uploads and credentials. A file missing from storage fails the archive with `export_file_missing`; a full disk returns 507 `not_enough_space`. |
| POST   | `/api/v1/backups` †               | `{passphrase}`. Prepares the encrypted backup (`.keeps.age`) first, then returns the same shape. `complete: false` lists each `missingFiles` entry as `{filename, copy, items}`; the backup is still offered, for recovery.                                                                                                                                                                                                                                                                                                                                |
| GET    | `/api/v1/downloads/{id}/status` † | Checks the owner and file without consuming the link. Returns 204 with no body, 403 `reauthentication_required` (confirm and check again), or 404 `download_expired` (prepare again). The check reserves five seconds of headroom before either deadline. `expiresAt` is the UTC RFC 3339 deadline for the actual download.                                                                                                                                                                                                                                |
| GET    | `/api/v1/downloads/{id}` †        | Fetches a prepared file once, as an attachment. It expires after 15 minutes; afterwards `download_expired`.                                                                                                                                                                                                                                                                                                                                                                                                                                                |
| POST   | `/api/v1/restore` †               | Multipart: `passphrase` and optionally `acceptIncomplete=1`, then `file`. A backup with missing files is refused with 409 `backup_incomplete` and `details.missingFiles` unless accepted. Signs everyone out.                                                                                                                                                                                                                                                                                                                                              |

## Notes for native clients

Sessions are cookie-based and tied to the browser. A future desktop client should not embed passwords. It should pair with the server through the system browser and keep a device token in the OS keyring. That pairing flow is deliberately not part of v1; see the decision record `docs/decisions/0005-native-clients.md` in the planning folder.
