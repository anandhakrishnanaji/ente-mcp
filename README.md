# ente-mcp

![ente-mcp demo: searching, viewing thumbnails and downloading a photo from Claude Code](launch/demo.gif)

*Demo uses a made-up library on a fake local server, not real photos.*

A read-only [MCP](https://modelcontextprotocol.io) server for [Ente Photos](https://ente.com). It lets Claude, or any MCP client, browse albums, search, look at thumbnails and download originals from your Ente library. It works with both hosted Ente and self-hosted servers.

> **Unofficial.** This project is not affiliated with or endorsed by Ente. The crypto and API code is ported from Ente's official CLI, `github.com/ente-io/ente`, [`cli/`](https://github.com/ente-io/ente/tree/main/cli), at commit `e84bd5f5`. Each ported function names its source.

## How it works

Ente is end-to-end encrypted: the server only stores ciphertext. ente-mcp therefore acts as a full Ente client on your machine.

1. **Login** (`ente-mcp login`) runs Ente's SRP login, with email code, TOTP and passkey support. It derives your keys from your password and saves them to a local secrets file, sealed under a device key in your OS keyring.
2. **Metadata sync.** At startup the server fetches the encrypted metadata of every visible file (title, date, location, caption) and decrypts it into an **in-memory index**. After that it fetches only changes, via Ente's `sinceTime` diff cursors, at most once a minute.
3. **Content is fetched only when asked for.** Thumbnails and original files are downloaded and decrypted only when a tool asks for that one file. Thumbnails stay in memory, and originals are written only where `ente_download_file` saves them. Nothing else is written to disk, and nothing is cached in plaintext.

It runs locally as a stdio process started by your MCP client. It opens no network port.

## Quick start

```sh
go install github.com/anandhakrishnanaji/ente-mcp/cmd/ente-mcp@latest   # or grab a binary from Releases
ente-mcp login                                    # hosted Ente; self-hosted: ENTE_API=https://museum.example.com ente-mcp login
claude mcp add --scope user ente -- ente-mcp      # Claude Code
```

See **[INSTALL.md](INSTALL.md)** for release binaries, Claude Desktop and other clients, machines without a keyring, upgrading, logging out and troubleshooting.

> **Which account?** The program stores the master key of the account it logs in as. A **dedicated Ente account** with only chosen albums shared to it is the safest setup. With your main account, use `ENTE_MCP_ALBUMS` / `ENTE_MCP_EXCLUDE_ALBUMS` to limit what the model can see.

Example prompts:

- *Show me photos from Goa in December 2024.*
- *What's in my "Wedding" album? Show me a few thumbnails.*
- *Download the sunset photo from that trip to ~/Desktop.*
- *How many photos did I take each year?*

## Tools

| Tool | What it does |
|---|---|
| `ente_list_albums` | Visible albums: owned and shared-with-you, with file counts |
| `ente_list_files` | Newest first; filter by `album_id`, `date_from`/`date_to` (YYYY-MM-DD, inclusive); paginated with `limit`/`cursor` |
| `ente_search` | Text match on file name, caption and album name; date range; location via `near_lat`/`near_lng`/`radius_km` (the model supplies a place's coordinates) |
| `ente_search_description` | Finds photos by what they show ("waterfall", "beach at sunset"), best match first, with the same filters as `ente_search`. Off until you [download the search model](INSTALL.md#optional-search-by-description). |
| `ente_get_file_info` | Taken-at date, GPS, size, type, albums and all decrypted metadata |
| `ente_get_thumbnail` | Decrypted thumbnail as image content, so the model can see it |
| `ente_download_file` | Decrypted original saved to `dest_path`. Live photos become an image and a video. It never overwrites a file and adds `-1`, `-2` … instead. |
| `ente_stats` | Counts by year and type, how many files have a location, date range |
| `ente_status` | Server reachability, account, index sync state |

There are no write or delete tools.

Errors start with a code the model can act on: `AUTH_FAILED` (run `ente-mcp login` again), `NOT_FOUND`, `RATE_LIMIT`, `UPSTREAM_ERROR`, `TIMEOUT` or `VALIDATION`.

## Configuration

| Variable | Used by | Default |
|---|---|---|
| `ENTE_API` | `login` | `https://api.ente.com`; set your museum URL if you self-host. It's saved in the secrets file. |
| `ENTE_EMAIL`, `ENTE_PASSWORD` | `login` | prompted interactively, with the password hidden |
| `ENTE_MCP_SECRETS` | both | `<user config dir>/ente-mcp/secrets.json` |
| `ENTE_MCP_DEVICE_KEY_FILE` | both | unset, so the device key lives in the OS keyring. On machines without a keyring, set a path (mode 600, kept away from the secrets file). |
| `ENTE_MCP_ALBUMS` | serve | all albums; otherwise a comma-separated list of album ids or names (case-insensitive) to expose |
| `ENTE_MCP_EXCLUDE_ALBUMS` | serve | none; album ids or names that are never exposed |
| `ENTE_MCP_INCLUDE_HIDDEN` | serve | unset, so Ente hidden albums are excluded; `1` includes them |
| `ENTE_MCP_DOWNLOAD_DIR` | serve | `~/Downloads/ente-mcp` |
| `ENTE_MCP_CLIP_DIR` | serve | unset, so search by description is off; otherwise the folder holding the [search model](INSTALL.md#optional-search-by-description) |

## Security

- **Secrets file.** It's sealed (XSalsa20-Poly1305) under a random device key kept in the OS keyring: GNOME Keyring or KWallet, macOS Keychain, or Windows Credential Manager. It's written with mode 600, and the server refuses to start if the file is readable by others. A copied secrets file is useless on its own. Malware running as you can still read the keyring.
- **Album filters.** Excluded and hidden albums are never fetched or decrypted, so nothing from them reaches the model. Filters limit what the model sees, not what the key can open.
- **Logging.** No credentials are hardcoded or logged. stderr gets counts and errors only, never keys, tokens, names or metadata.
- **URLs.** The auth token is never sent to the object store, and is dropped on redirects to other hosts. Presigned and legacy URLs are kept out of error messages.
- **Revoking access.** End the session under Settings → Security → Active sessions in any Ente app, and delete the secrets file.

To report a vulnerability, open a GitHub security advisory rather than a public issue.

## Development

```sh
go test -race ./...          # offline: CLI crypto vectors, key chain, secrets, fake-museum end-to-end
./scripts/integration.sh     # against your server over real stdio (needs `ente-mcp login`)
```

The integration test prints only counts and image dimensions, and deletes what it downloads. Contributors, human or AI, should read [AGENTS.md](AGENTS.md). [docs/step0-cli-summary.md](docs/step0-cli-summary.md) maps Ente's auth, crypto and API flow to the CLI source.

Releases are built by GoReleaser when a `v*` tag is pushed.

## Compatibility and known gaps

- **Self-hosted Ente** is tested against a current `ghcr.io/ente/server`. Museums older than the `/files/*/v3` endpoints fall back to the legacy download paths.
- **Hosted Ente** (`api.ente.com`) uses the same download proxies as the official CLI and web app, but **has not been tested yet**. Reports are welcome.
- **No camera or EXIF fields:** Ente's metadata doesn't include them.
- **No place names:** search works on coordinates; there's no reverse geocoding, and Ente location tags are not decrypted yet.
- **Full re-sync on every start:** the index lives only in memory, so a large library is re-synced each time the server starts.
- **Search by description** needs a model you download yourself, and only finds photos that an Ente app with machine learning turned on has already analysed. Its image data is re-fetched after each restart (about 9 KB per photo), so the first search is slower.
- **Not yet supported:** people and face search.

## License

AGPL-3.0, the same as the Ente code it is ported from. See [LICENSE](LICENSE).
