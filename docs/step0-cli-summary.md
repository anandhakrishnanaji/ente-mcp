# Step 0: how the Ente CLI does auth, crypto and API

Source: `github.com/ente-io/ente` at commit `e84bd5f550152f93743f4e42988761abca41b5ec` (2026-12-13), folder `cli/` (v0.3.0).
Paths below are relative to `cli/` unless they start with `web/`.

## 1. Login (auth)

Entry point: `pkg/account.go:21` `AddAccount`.

1. `GET /users/srp/attributes?email=` returns `srpUserID, srpSalt, kekSalt, memLimit, opsLimit, isEmailMFAEnabled` (`internal/api/login.go:9`, `internal/api/login_type.go:10`).
   - A 404 means the account has no SRP set up, so the CLI falls back to email OTP (`pkg/account.go:41-49`).
2. **SRP path** (the default, used when SRP exists and email MFA is off), in `pkg/sign_in.go:17`:
   - `keyEncKey = Argon2id(password, kekSalt, opsLimit, memLimit/1024 KiB, threads 1, 32 bytes)` (`internal/crypto/crypto.go:34`)
   - `loginKey = BLAKE2b-KDF(keyEncKey, ctx "loginctx", id 1, 32 bytes)[:16]` (`crypto.go:49-75`)
   - SRP-6a with the 4096-bit group from `github.com/kong/go-srp`. Identity is the `srpUserID` string, and the secret is `loginKey`.
   - `POST /users/srp/create-session {srpUserID, srpA}` returns `{sessionID, srpB}` (`login.go:30`)
   - `POST /users/srp/verify-session {srpUserID, sessionID, srpM1}` returns an `AuthorizationResponse` (`login.go:57`)
3. **Email OTP path**: `POST /users/ott {email, purpose:"login"}`, then `POST /users/verify-email {email, ott}` (`login.go:86,112`).
4. **Second factor**, if the response asks for one:
   - TOTP: `twoFactorSessionID` is set, so the CLI calls `POST /users/two-factor/verify {sessionID, code}` (`sign_in.go:123`, `login.go:139`).
   - Passkey: `passkeySessionID` is set, so the CLI opens `{accountsUrl}/passkeys/verify?...` in a browser and then polls `GET /users/two-factor/passkeys/get-token?sessionID=` (`sign_in.go:141`, `login.go:166`).
5. **Decrypting the account secrets** happens in `sign_in.go:54` `decryptAccSecretInfo`. The response carries `keyAttributes` and `encryptedToken`.
   - `masterKey = secretbox_open(encryptedKey, keyDecryptionNonce, keyEncKey)`. On the OTP path, `keyEncKey` is derived again from the password with `keyAttributes.kekSalt/memLimit/opsLimit`.
   - `secretKey = secretbox_open(encryptedSecretKey, secretKeyDecryptionNonce, masterKey)`
   - `token = sealed_box_open(encryptedToken, publicKey, secretKey)`. The result must be `"auth-token"` plus 32 bytes (`internal/api/client.go:103`).
6. **Using the token**: every request sends `X-Auth-Token: base64url(token)` and `X-Client-Package: io.ente.photos` (`pkg/sync.go:85`, `internal/api/client.go:46-53,90`).
   - The CLI stores master key, secret key and token in BoltDB. They are encrypted under a 32-byte device key kept in the OS keyring, or in a mode-600 file at `ENTE_CLI_SECRETS_PATH` (`pkg/account.go:86`, `pkg/secrets/secret.go`).

**Answer to the plan's open question:** SRP is the default. The email-OTP path is used only when the account has no SRP attributes (404) or has email MFA on. Both paths need the password, because the master key is wrapped with the password-derived KEK.

## 2. Crypto primitives

All of these are in `internal/crypto/`, using only `golang.org/x/crypto` and `minio/blake2b-simd`, with no cgo or libsodium.

| Primitive | Ente usage | Code |
|---|---|---|
| Argon2id | password to KEK | `crypto.go:34` |
| BLAKE2b KDF (libsodium `crypto_kdf`) | KEK to SRP login key | `crypto.go:54` |
| secretbox (XSalsa20-Poly1305) | master key, secret key, collection key (owned), file key, collection name | `crypto_native.go:61` |
| sealed box (X25519) | auth token, **shared collection key** | `crypto_native.go:79` |
| secretstream XChaCha20-Poly1305 (hand-ported libsodium) | file metadata, magic metadata, thumbnail (one chunk), file body (4 MiB chunks) | `stream.go`, `crypto_native.go:26,98` |

Known-answer test vectors are in `internal/crypto/crypto_test.go`.

## 3. Key chain to the data

- **Collection key**, in `pkg/secrets/key_holder.go:49`:
  - Owned (`collection.owner.id == userID`): `secretbox_open(encryptedKey, keyDecryptionNonce, masterKey)`
  - Shared with me: `sealed_box_open(encryptedKey, publicKey, secretKey)`. There is no nonce on this path.
- **Album name** = `secretbox_open(encryptedName, nameDecryptionNonce, collectionKey)`. Very old collections have a plaintext `name` instead (`pkg/mapper/photo.go:17-40`).
- **File key** = `secretbox_open(file.encryptedKey, file.keyDecryptionNonce, collectionKey)` (`photo.go:75-83`). The key is wrapped per collection: the same file is re-wrapped in each album it belongs to.
- **File metadata** = `secretstream_pull(metadata.encryptedData, metadata.decryptionHeader, fileKey)`, which gives JSON: `title, creationTime (µs), modificationTime, latitude, longitude, fileType (0 image, 1 video, 2 live photo), hash` (`photo.go:100-108`, `pkg/model/remote.go`).
  - Public magic metadata (same scheme) overrides `editedName, editedTime, caption, lat, long` (`remote.go:112-181`).

## 4. API endpoints the spike and Phase 1 need

| Purpose | Call | Code |
|---|---|---|
| Collections | `GET /collections/v2?sinceTime=` returns `{collections:[...]}` | `internal/api/collection.go:8` |
| Files in a collection | `GET /collections/v2/diff?collectionID=&sinceTime=` returns `{diff:[...], hasMore}`. Loop until `hasMore` is false. | `collection.go:26`, `pkg/remote_sync.go:92` |
| Removed file | `isDeleted` or `file.encryptedData == "-"` | `internal/api/file_type.go:20` |
| File body | `GET /files/download/v3/{id}` returns `{url}` (a presigned S3/MinIO URL), then a plain GET. Self-hosted servers skip the `files.ente.com` proxy. | `internal/api/files.go:24-73` |
| Thumbnail | **The CLI does not handle thumbnails.** From `web/packages/base/file-download.ts:39-58`: `GET /files/thumbnail/v3/{id}` returns `{url}`, then GET it. The legacy `/files/preview/{id}?token=` is the fallback. Decrypt with one secretstream pull using `thumbnail.decryptionHeader` and the file key (`web/packages/gallery/services/download-core.ts:174-179`, `web/packages/base/crypto/libsodium.ts:212`). | |

The endpoint is configured with `endpoint.api` in `~/.ente/config.yaml` (`main.go:64,106`). The spike takes the same value from `ENTE_API`.

## 5. Port decisions

- `internal/crypto` is copied from the CLI almost unchanged, because Go cannot import another module's `internal/` packages. The `utils/encoding` import is swapped for the standard library, and the copy keeps AGPL-3.0 headers and the pinned commit.
- The HTTP client uses `net/http` rather than resty. Every endpoint and JSON shape is taken from the files above.
- The spike persists nothing: it logs in fresh on every run and keeps keys in memory only. The secrets file comes in Phase 1.
