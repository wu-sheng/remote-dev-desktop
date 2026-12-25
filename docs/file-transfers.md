# File transfers

File transfers move files between the browser and this machine without SSH, scp or a shared
drive. The user opens **File Transfers** in the desktop's top bar. Agents ask for files, offer
files or share a folder through MCP tools, and post a link that opens the transfer on the
desktop.

The feature needs the file gateway, an opt-in service. Without it, the panel says File Transfers
is not running and the agents' tools report that the service is not running.

- [Kinds of transfer](#kinds-of-transfer)
- [On the desktop](#on-the-desktop)
- [From an agent](#from-an-agent)
- [Storage](#storage)
- [Limits](#limits)
- [Expiry, revocation and cleanup](#expiry-revocation-and-cleanup)
- [Notifications in Slack](#notifications-in-slack)
- [Install](#install)
- [API](#api)
- [Trust boundary](#trust-boundary)

## Kinds of transfer

| Kind | Made by | What it is | Ends |
| --- | --- | --- | --- |
| `mount` | the browser (Shared folders) or an agent (`file_mount`) | a new, empty managed folder. `access` is `upload`, `download` or `both` and says what the browser may do | on Unmount, Delete or expiry |
| `upload` | an agent (`file_request_upload`), or the browser for legacy personal uploads | files sent from the browser. An agent's request is upload-only. A legacy personal upload is `both` or `upload` | when the user presses **Complete** |
| `download` | an agent only (`file_request_download`) | a snapshot of files copied from the agent's checkout. The browser can only download from it | after the desktop sends all files or the user presses **Done** |

A transfer has a status: `active`, `completed` or `unmounted`. An agent's download is
`staging` while the agent copies its files in. A staging snapshot is never shown in the
browser or in notifications.

## On the desktop

The Files menu shows the four newest waiting requests. File Transfers shows all waiting
requests and shared folders, newest first within each section. The session name has a
separate label. Times include seconds and the browser's local time zone. Downloads show
when the agent published the finished snapshot. Older records show creation time if the
publication time is unavailable. Upload requests show when the agent requested the files.

An agent's other transfers (its shared folders, completed requests and the like) are not in
the panel. They still open from their link and stay reachable through the agent's file tools.

A link `/desktop?transfer=<id>` opens one transfer. The id is 32 random lowercase hex
characters. The link has no `#` fragment, so it survives the sign-in page. **Copy link** on an
active transfer copies it.

**Upload files** picks files and puts them straight into a new shared folder (`mount`, access
`both`, default title and expiry), one folder per batch. **New folder** makes an empty shared
folder with options: an optional title (blank becomes "Shared folder"), the access from the web
(`both`, the default, `upload` or `download`), **Sensitive**, and **Expires in** (14 days by
default, at most 24 hours when sensitive). The browser never names a session or a path on the
machine. The gateway makes a new directory for every transfer.

Shared folders made in the browser belong to no session, live in
`~/.local/share/remote-dev-desktop/transfers/inbox/<id>`, and are never delivered to an agent.
To give one to an agent, **Copy folder path** copies the folder's absolute path and **Copy
path** beside each file copies that file's; paste it into the agent's session. Both are offered
while the folder is active or completed. Personal uploads made before (kind `upload`) are listed
under Shared folders too and keep working as before, Complete included.

- **Uploading.** Pick or drop files. A name that is already in the transfer is refused, and no
  file is ever overwritten. Up to 50 files go at a time. For more, put them in one `.zip`. The
  archive is stored as it is and never extracted.
- **Completing an upload.** **Complete** checks the file count (`min_files` to `max_files`)
  and the extensions, then makes the files read-only (files `0400`, folder `0500`) and stops
  uploads. For an agent's request, the agent then reads the files from disk. For a legacy
  personal upload, no agent is notified. With access `both`, its files can be downloaded before
  and after Complete. With `upload`, they cannot be downloaded from the web at all.
- **Downloading.** Pick files and download them one at a time, or as one ZIP that the gateway
  streams while it builds it. A snapshot of more than 50 files downloads as a ZIP only.
  With the desktop page open, the request leaves **Waiting for you** and the agent sees it
  completed once the desktop has sent every file. Separate downloads, ZIPs and resumed byte
  ranges count together. This confirms streaming, without verifying a save on your device.
  If the page closes or loses its connection, the next desktop load or Files refresh
  checks for completed downloads and retries the acknowledgment. Use **Done** if the
  desktop service restarted or the receipt expired. Files stay available by link until
  deletion or expiry.
  **Download** opens a standard attachment link so the browser or its configured
  download manager handles the transfer. Single files support resuming with byte ranges.
- **Shared folders** stay active until **Unmount**, Delete or expiry. Choose **Unmount**
  beside a folder in the list or inside its detail view to stop sharing and keep its files
  until expiry. Unmounted folders disappear from the list. To restore one, choose
  **Show unmounted folders**, open the folder and choose **Mount again** for a new link.
  The old link stays disabled.
- **Delete** removes a transfer and its files at once, including one an agent made.

Files are always served as attachments (`Content-Disposition: attachment`, a sandboxing CSP,
`nosniff`). There are no previews.

## From an agent

The MCP server agents already run for `code_view_link` (`desktop-server mcp`, registered as
`desktop-code-view`) also serves the file tools. Each call works for the agent's own AoE
session. The session is found as for `code_view_link` and checked against aoe's records on
every call. It must exist and not be archived. No tool takes a session, and no tool takes a
destination path.

| Tool | Arguments | What it does |
| --- | --- | --- |
| `file_request_upload` | `title`, and optional `message`, `min_files` (default 1), `max_files` (default 50, at most 200), `extensions`, `sensitive`, `ttl_hours` | asks the user for files and returns the link to post |
| `file_request_download` | `title`, `root`, `files` (1 to 200), and optional `message`, `sensitive`, `ttl_hours` | copies the files as they are now into a snapshot and returns its link |
| `file_mount` | `title`, and optional `access` (default `both`), `message`, `sensitive`, `ttl_hours`; or `id` alone | makes a shared folder, or mounts an unmounted one again under a new id |
| `file_unmount` | `id` | stops the folder's link. The files stay until it expires |
| `file_list` | none | this session's transfers, with ids, links, status and files |
| `file_request_status` | `id` | the status, the directory and each file's path |
| `file_request_cancel` | `id` | deletes the transfer and its files |
| `file_link` | `id` | the desktop link to post |

Example: ask for two CSV files, kept for three days.

```json
{"title": "Q3 sales exports", "message": "The two CSV exports from the billing console.",
 "min_files": 2, "max_files": 2, "extensions": [".csv"], "ttl_hours": 72}
```

The tool returns the transfer with its `link`, such as
`https://remotedev.ws/desktop?transfer=3f9c…`, and its `directory`. After the user presses
Complete, `file_request_status` gives each file's `path`. The tools never return file
contents. The agent reads the files from their paths.

Example: offer two files of the current checkout.

```json
{"title": "Build report", "root": ".", "files": ["out/report.html", "out/summary.txt"]}
```

- `root` is a worktree or project directory of the session, absolute or relative to the
  agent's working directory, accepted as `code_view_link` accepts it. A session launched in
  the home directory may also name a project directory under it.
- `files` are regular files inside `root`, relative to it or absolute. Symlinks, directories,
  devices, FIFOs, sockets and anything under `.git` are refused. Each file name must be
  distinct, because a download is a flat set of files.
- The tool copies every file into a staging snapshot, checks each size and then publishes the
  snapshot. If any step fails, it deletes the snapshot and reports the error. This call may
  take up to 30 minutes.
- For a shared folder, files the agent puts into the returned `directory` are offered to the
  user, and files the user uploads appear there. Only regular, single-link files with valid
  names directly in the folder count. Subdirectories, symlinks and hard links are ignored.

Agents use the tools only when the user asks to send or receive files.

## Storage

The gateway keeps everything under one directory,
`~/.local/share/remote-dev-desktop/transfers`. Every directory there has mode `0700` and every
file `0600`.

```
inbox/<id>/              the browser's shared folders (and legacy personal uploads)
sessions/<session>/<id>/ an agent session's transfers
partial/<random>.part    uploads still being received
meta/<id>.json           each transfer's record, written atomically
```

- An upload is written to `partial/`, synced, then hard-linked into its transfer under its
  final name. The link fails if the name exists, so nothing is overwritten. A file appears
  only when it is complete.
- File names are flat. The gateway refuses empty names, `.`, `..`, `.git`, names with `/` or
  `\`, surrounding spaces, control, format (bidi) or line-separator characters, invalid
  UTF-8, and names longer than 255 bytes. Dotfiles such as `.env` are allowed.
- Every path below the root is opened without following symlinks. A file is served only when
  it is a regular file with a single link, so a symlink or a hard link placed into a transfer
  is never listed or served.
- Records live on disk, so a gateway restart keeps every transfer. Uploads and downloads that
  are in progress during a restart are cut off.

## Limits

| Limit | Value |
| --- | --- |
| Size of one file | 5 GiB |
| Free space kept on the filesystem | 5 GiB. An upload that would go below it is refused with `507` |
| Ordinary transfers streaming at once | 4. A streamed ZIP counts as one. A full pool returns `429` with `Retry-After` |
| Single-file range reads | 16 separate slots across clients. A full pool returns `429` with `Retry-After` |
| Files in an upload request or shared folder | `max_files`, at most 50 files. A request may set `max_files` above 50 only if it accepts `.zip`. Then one archive completes it |
| Files in a download snapshot | 200. Above 50, ZIP download only |
| Expiry | 336 hours (14 days) by default and at most, counted from creation. A sensitive transfer gets at most 24 hours, 24 by default |
| Unpublished staging snapshot | removed by cleanup after one hour |

There is no total storage quota beyond the free-space reserve. Cleanup and expiry keep the
storage in check.

## Expiry, revocation and cleanup

- **Expiry.** An expired transfer answers `410` at once and drops out of every list. Its
  files stay on disk until the next cleanup.
- **Revocation.** Delete in the browser or `file_request_cancel` removes the transfer and its
  files at once. Unmount stops a folder's link and keeps its files. Mount again gives the
  folder a new id, and the old id never works again.
- **Cleanup** removes expired transfers, staging snapshots older than an hour, abandoned
  partial uploads and storage entries that have no record. It skips a transfer with a
  download or upload in progress and counts it as `skipped_active`. The gateway does not clean
  up on its own. Schedule the command once a day:

  ```sh
  ~/.local/bin/file-gateway cleanup --dry-run   # counts only, removes nothing
  ~/.local/bin/file-gateway cleanup             # removes
  ```

  The command asks the running gateway, on its socket, to clean its own storage root. It
  prints one JSON object of aggregate counts, for example
  `{"expired":2,"orphans":0,"partial_files":1,"skipped_active":0,"stale_staging":0}`, with
  `"dry_run":1` for a dry run. It never prints names, titles or paths, so its output is safe
  to log. It exits non-zero when the gateway is not running.

  The repository installs no schedule. One way is a user crontab entry (`crontab -e`):

  ```
  17 4 * * * $HOME/.local/bin/file-gateway cleanup
  ```

  Cron has no `XDG_RUNTIME_DIR`. The command then uses `/run/user/<uid>/remote-dev-desktop/files.sock`,
  which is where the gateway listens under systemd.

## Notifications in Slack

The optional [AoE Channels](aoe-channels.md) plugin, from v0.8.0, polls the gateway's
`GET /control/events`. It tells the requesting session when the user completes an upload or
download. It sends Slack reminders for requests still waiting, following its
[adaptive delivery](aoe-channels.md#auto-and-leaving). The plugin deduplicates the events
itself.

Each event has only `id`, `session_id`, `kind`, `status`, `created_at` and `sensitive`. It
covers unexpired agent upload and download requests that are `active` or `completed`.
Events never carry titles, messages, file names or paths, so the plugin cannot put any of them
into Slack. Shared folders, legacy personal uploads and staging snapshots produce no events.
Without the plugin, the agent learns of completion with `file_request_status`.

## Install

On the VM that runs aoe and desktop-server:

```sh
make install-file-gateway     # builds bin/file-gateway, installs ~/.local/bin/file-gateway,
                              # creates the storage directory (0700), and enables and
                              # (re)starts file-gateway.service
make install                  # desktop-server with the transfers module and the file tools
scripts/register-code-view-mcp.py   # checks the installed binary offers the file tools
scripts/check-boot.sh               # checks file-gateway.service and its /healthz
```

`file-gateway.service` is a user service. With lingering enabled
(`loginctl enable-linger "$USER"`), it starts at boot. It runs with a 512 MiB memory limit, no
swap, Unix sockets only and a system-call filter. `make install` never restarts it. Reinstalling
it keeps the stored transfers but cuts off any transfer that is streaming.

The gateway listens only on `$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock`, or
`/run/user/<uid>/remote-dev-desktop/files.sock` without `XDG_RUNTIME_DIR`. The socket has mode
`0600` in a `0700` directory. The gateway refuses connections from any other user. A lock
file keeps a second instance from taking the socket over. `--root` and `--socket` move the
storage and the socket. desktop-server's `--file-socket` must then name the same socket. No
HAProxy change is needed: `/desk-api/` already goes to desktop-server behind the sign-in.

Check it:

```sh
curl -fsS --unix-socket "$XDG_RUNTIME_DIR/remote-dev-desktop/files.sock" http://file-gateway/healthz
curl -fsS http://127.0.0.1:8090/desk-api/healthz    # modules include "transfers"
```

## API

### Browser API, through desktop-server

desktop-server's `transfers` module proxies `/desk-api/transfers` to the socket. It streams
uploads and downloads in both directions. It checks every path segment and rebuilds the path
and the ZIP query. It passes on only the headers a call needs, never cookies, authorization or
`X-File-Session`. Every change needs `X-Desk-Request: 1` and this site's exact `Origin`. A read
from another site, a demo's subdomain included, is refused. Download managers still need a
valid desktop sign-in. A link alone grants no access. Generated ZIPs cannot be resumed.

`P` is `/desk-api/transfers`. Errors are `{"error": "…"}`.

| Call | Answer |
| --- | --- |
| `GET P` | `{"transfers": [Transfer, …]}`, newest first |
| `POST P` with a Create | the new Transfer (`201`) |
| `GET P/{id}` | a Transfer |
| `PUT P/{id}/files/{name}` with the raw file and its `Content-Length` | the updated Transfer |
| `HEAD P/{id}/files/{name}` | size, `Accept-Ranges: bytes` and a version `ETag` |
| `GET P/{id}/files/{name}` | the file as an attachment. A single byte range returns `206` when satisfiable. Use `If-Range` with the ETag to resume. A stale validator returns the entire file with `200` |
| `GET P/{id}/zip?name=a&name=b` | a streamed ZIP of those files. Without `name`, all files |
| `DELETE P/{id}/files/{name}` | the updated Transfer. Uploads and folders only, while active |
| `GET P/{id}/delivery` | Desktop only. Returns `{"served":true}` when the proxy has streamed all files in the agent snapshot. This read never completes a transfer. The desktop keeps up to 256 recent receipts in memory for up to 24 hours since their last download |
| `POST P/{id}/complete` | the Transfer: Complete for an upload, Done for a download |
| `POST P/{id}/unmount`, `POST P/{id}/mount` | the Transfer. Mount returns a new id |
| `DELETE P/{id}` | `{"ok": true}` |

`{name}` is the file name with `encodeURIComponent`. A Create is `{"title", "kind",
"access", "sensitive"?, "message"?, "min_files"?, "max_files"?, "extensions"?, "ttl_hours"?}`.
The browser can create `mount` and `upload` only; the panel makes only `mount`, and `upload`
stays for legacy personal uploads. `title` must not be blank; the panel fills in a default. An
upload's `access` is `upload` or `both`.

A personal transfer (no `session_id`) that is `active` or `completed` also carries
`shared_path`, the absolute path of its folder. No other transfer has it.

A Transfer, in snake_case with times in Unix milliseconds:

```json
{"id": "3f9c…", "title": "Q3 sales exports", "kind": "upload", "access": "upload",
 "sensitive": false, "status": "active", "created_at": 1765597559377, "expires_at": 1765856759377,
 "session_id": "cd7e1d58e4ae4170", "session_title": "billing", "message": "…",
 "min_files": 2, "max_files": 2, "extensions": [".csv"],
 "files": [{"name": "july.csv", "size": 18234, "modified_at": 1765597601000}]}
```

### Private API, on the socket only

These routes are not reachable through desktop-server.

| Call | What it does |
| --- | --- |
| `GET /healthz` | `{"ok": true}` |
| `GET, POST /control/transfers`, `GET, DELETE /control/transfers/{id}`, `PUT …/{id}/files/{name}`, `POST …/{id}/complete`, `…/unmount`, `…/mount` | the agent API used by the MCP tools. Each call needs `X-File-Session: <AoE session id>` and sees only that session's transfers. Its Transfers add `directory`, the absolute path of the transfer's folder |
| `POST /control/cleanup` (`?dry_run=1` to count only) | aggregate counts: `expired`, `stale_staging`, `partial_files`, `orphans`, `skipped_active` |
| `GET /control/events` | `{"events": [{"id", "session_id", "kind", "status", "created_at", "sensitive"}]}`, for AoE Channels |

## Trust boundary

- The browser side is as safe as the rest of the desktop. HAProxy signs the user in, and
  desktop-server checks the origin. The gateway has no network listener.
- The socket trusts every process of this Unix user. The gateway checks only the shape of
  `X-File-Session`, not whether the session exists. The MCP tools check the session against
  aoe's records, but any process of the user can call the socket directly with any session id.
  Session scoping prevents one agent from changing another session's transfers by mistake. It
  does not separate agents from each other. Run only trusted agents under this account.
- Read-only files after Complete stop an agent from changing them by accident. A
  process of the same user can still change modes, so this is not protection against a
  hostile process.
- Agents read and write their transfers' directories directly on disk. Nothing scans uploaded
  files. Treat received files, archives in particular, as untrusted input.
- The gateway and desktop-server never log file names or titles. API errors are fixed texts.
  The cleanup command prints counts only.
