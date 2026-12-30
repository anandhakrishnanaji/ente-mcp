# AGENTS.md

Guidance for AI coding agents (and humans) working on this repo. User-facing docs: [README.md](README.md), [INSTALL.md](INSTALL.md).

## What this is

A read-only MCP server for Ente Photos. Ente is end-to-end encrypted, so this program **is an Ente client**: it logs in with SRP, rebuilds the key chain, decrypts metadata into an in-memory index, and fetches and decrypts thumbnails and originals on demand. It talks to Ente's server ("museum") and an S3-compatible object store over HTTPS, and to the MCP client over stdio.

## Layout

| Path | What |
|---|---|
| `cmd/ente-mcp/main.go` | `login` and `serve` commands, env config |
| `cmd/ente-mcp/tools.go` | MCP tools (`ente_*`), error classification, downloads |
| `internal/ente/` | Ente API client, login, key chain, secrets file, live-photo unpacking |
| `internal/crypto/` | **Copied from Ente's CLI**: Argon2id, BLAKE2b KDF, secretbox, sealed box, secretstream |
| `internal/index/` | In-memory index, incremental sync, album access filters, queries, ranking by description |
| `internal/clip/` | CLIP tokenizer and text encoder in plain Go, for search by description. Runs one specific model file, pinned by checksum |
| `docs/step0-cli-summary.md` | Map of Ente's auth, crypto and API flow to CLI source lines |
| `scripts/integration.sh` | Integration test against a real server (needs `ente-mcp login`) |

## Hard rules

1. **Never write Ente crypto or API code from memory.** Port it from `github.com/ente-io/ente`: `cli/` first, `web/` where the CLI lacks something. Cite the source file and line in a comment (see existing `// ports cli/...` comments). The pinned upstream commit is `e84bd5f5`.
2. **Never log, print or return secrets.** That means passwords, keys, tokens and presigned or legacy URLs. Decrypted names or metadata may go only to tool results, never to stderr. Errors from `net/http` go through `stripURL`.
3. **Read-only.** No tool may create, modify or delete anything on the server. Any future write tool needs the maintainer's approval and must follow the conventions in "Writes" below. There will never be a delete tool.
4. **The auth token goes only to museum** (and to Ente's own download proxies on the hosted service). Never send it to the object store; `dropTokenOffHost` strips it on cross-host redirects.
5. **Downloads never overwrite** existing files (`moveUnique` uses hard links for this).
6. **Keep `internal/crypto/` as close to upstream as possible.** Additions go at the end, marked "Added for ente-mcp".
7. **License: AGPL-3.0.** Keep the "Copied from …" headers on ported files.

## Conventions

- Smallest change that fully solves the task; standard library first; no new dependency for a few lines.
- Tool names are `ente_<verb>_<noun>`. Tool errors start with a code: `AUTH_FAILED`, `NOT_FOUND`, `RATE_LIMIT`, `UPSTREAM_ERROR`, `TIMEOUT` or `VALIDATION` (see `classify`).
- Index queries return copies taken under the lock; never hand out `*Item` from the map.
- A known shortcut gets a comment of the form `shortcut: <the limit>, <when to upgrade>`.
- Writes (not implemented): destructive calls require `confirm: true`, and bulk calls default to `dry_run: true` and return what would change.

## Checks before you finish

```sh
gofmt -l .                      # must print nothing
go vet ./... && go vet -tags integration ./...
go test -race ./...             # offline; uses a fake museum, no credentials
ENTE_MCP_CLIP_DIR=<model dir> go test ./internal/clip   # after changing internal/clip; the model test is skipped without it
```

New behaviour needs a test. The fake museum in `cmd/ente-mcp/server_test.go` encrypts fixtures the way Ente clients do; extend it rather than mocking crypto.

`./scripts/integration.sh` hits a real server with real credentials. Run it only when the maintainer asks, and never paste its secrets or decrypted output anywhere.

## Don't

- Don't commit or release the CLIP model or its vocabulary. The model has its own Apple licence, so users download it themselves (INSTALL.md).
- Don't commit `out/`, `dist/`, secrets files, or anything decrypted.
- Don't add an HTTP transport without bearer-token auth and a localhost/tailnet-only default.
- Don't weaken `Access` filtering. Excluded and hidden albums must never be fetched.
