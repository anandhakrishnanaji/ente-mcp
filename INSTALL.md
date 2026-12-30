# Installing ente-mcp

ente-mcp runs on your own machine as a process started by your MCP client (Claude Code, Claude Desktop, …). There's nothing to install on the Ente server.

## 1. Get the binary

### Option A: release binary

Download the archive for your platform from [Releases](https://github.com/anandhakrishnanaji/ente-mcp/releases/latest):

| Platform | Archive |
|---|---|
| Linux x86-64 / ARM64 | `ente-mcp_<version>_linux_amd64.tar.gz` / `_linux_arm64.tar.gz` |
| macOS Intel / Apple silicon | `ente-mcp_<version>_darwin_amd64.tar.gz` / `_darwin_arm64.tar.gz` |
| Windows x86-64 / ARM64 | `ente-mcp_<version>_windows_amd64.zip` / `_windows_arm64.zip` |

Check it against `checksums.txt` from the same release, then unpack it and put `ente-mcp` somewhere on your `PATH`:

```sh
sha256sum --ignore-missing -c checksums.txt     # macOS: shasum -a 256 --ignore-missing -c checksums.txt
tar xzf ente-mcp_*_linux_amd64.tar.gz
install -m 755 ente-mcp ~/.local/bin/
```

The binaries aren't signed. On macOS, if Gatekeeper blocks the binary, run `xattr -d com.apple.quarantine ente-mcp` once.

### Option B: build with Go

You need Go 1.26 or newer; an older `go` downloads 1.26 automatically.

```sh
go install github.com/anandhakrishnanaji/ente-mcp/cmd/ente-mcp@latest    # installs to $(go env GOPATH)/bin
```

## 2. Choose an account

The program stores your account's **master key**, which can decrypt everything that account can see. We recommend a **dedicated Ente account**:

1. Create a second Ente account in any Ente app.
2. From your main account, share only the albums you want the AI to see with that account.
3. Log in to ente-mcp with the dedicated account.

If you use your main account instead, limit what's exposed with `ENTE_MCP_ALBUMS` or `ENTE_MCP_EXCLUDE_ALBUMS` (step 4).

## 3. Log in

```sh
ente-mcp login                                          # hosted Ente (api.ente.com)
ENTE_API=https://museum.example.com ente-mcp login      # self-hosted: your museum URL, as in the Ente CLI's endpoint.api
```

It asks for your email, password (hidden), and any email code, TOTP or passkey step. Then it saves a secrets file, sealed under a random device key kept in your OS keyring:

| OS | Secrets file | Device key |
|---|---|---|
| Linux | `~/.config/ente-mcp/secrets.json` | GNOME Keyring / KWallet (Secret Service) |
| macOS | `~/Library/Application Support/ente-mcp/secrets.json` | Keychain |
| Windows | `%AppData%\ente-mcp\secrets.json` | Credential Manager |

**Machines without a keyring** (headless servers, containers): set `ENTE_MCP_DEVICE_KEY_FILE` to a path for the device key, outside the secrets directory. Set it for both `login` and your MCP client. A copied secrets file is only protected if this key file isn't copied with it.

`ENTE_MCP_SECRETS` overrides the secrets file location.

## 4. Add it to your MCP client

**Claude Code:**

```sh
claude mcp add --scope user ente -- ente-mcp
```

To limit which albums are exposed, pass the variables with `-e` (repeat it for each one):

```sh
claude mcp add --scope user -e ENTE_MCP_EXCLUDE_ALBUMS="Documents,IDs" ente -- ente-mcp
```

**Claude Desktop.** Edit `~/Library/Application Support/Claude/claude_desktop_config.json` on macOS, or `%APPDATA%\Claude\claude_desktop_config.json` on Windows, then restart Claude Desktop:

```json
{
  "mcpServers": {
    "ente": {
      "command": "/full/path/to/ente-mcp",
      "env": { "ENTE_MCP_EXCLUDE_ALBUMS": "Documents" }
    }
  }
}
```

**Other clients:** register a stdio server whose command is the full path to `ente-mcp` with no arguments.

| Variable | Effect |
|---|---|
| `ENTE_MCP_ALBUMS` | Expose only these albums (comma-separated ids or names, case-insensitive) |
| `ENTE_MCP_EXCLUDE_ALBUMS` | Never expose these albums |
| `ENTE_MCP_INCLUDE_HIDDEN=1` | Also expose Ente hidden albums (excluded by default) |
| `ENTE_MCP_DOWNLOAD_DIR` | Default folder for `ente_download_file` (default `~/Downloads/ente-mcp`) |
| `ENTE_MCP_CLIP_DIR` | Turns on search by description; see below |

## 5. Check it works

Ask your client: *"Use ente_status, then show me my albums."*

`ente_status` reports whether the server is reachable and how far the first sync has got. On a large library the first sync can take a while, and other tools wait for it to finish.

## Optional: search by description

`ente_search_description` finds photos by what they show, such as "waterfall" or "beach at sunset". It compares your phrase with the image analysis Ente's apps already stored, encrypted, on your server. Your phrase is processed on your machine and isn't sent to the Ente server.

1. **Turn on machine learning** in an Ente mobile or desktop app, and let it finish indexing.
2. **Download the two model files** (70 MB) that Ente's apps use, into a folder of your choice:

   - `https://models.ente.com/mobileclip_s2_text_opset18_quant.onnx`
   - `https://models.ente.com/bpe_simple_vocab_16e6.txt`

   The model is Apple's MobileCLIP-S2. It isn't part of ente-mcp and has its own licence (`LICENSE_MODELS` in Apple's `ml-mobileclip` repository), which allows non-commercial research use only. Check that it covers your use.
3. **Set `ENTE_MCP_CLIP_DIR`** to the full path of that folder in your MCP client, the same way as the variables above, then restart the client.

ente-mcp checks both files against Ente's checksums. The first search also fetches about 9 KB per photo, which took 23 seconds for 3,800 photos on a home server. Later searches take about half a second on a laptop. With that library, ente-mcp used about 230 MB of memory in total.

## Upgrade

Replace the binary, or run `go install …@latest` again. Your login carries over.

## Log out or uninstall

1. In any Ente app, end the session under **Settings → Security → Active sessions**. This revokes the token on the server.
2. Delete the secrets file (paths in step 3) and the `ente-mcp` / `device-key` entry from your OS keyring, or the `ENTE_MCP_DEVICE_KEY_FILE`.
3. Remove it from your client: `claude mcp remove ente`, or delete the entry from the Claude Desktop config.
4. Delete the binary.

## Troubleshooting

| Symptom | Fix |
|---|---|
| `no secrets at …: run ente-mcp login first` | Run `ente-mcp login`, with the same `ENTE_MCP_SECRETS` / `ENTE_MCP_DEVICE_KEY_FILE` your client uses |
| `has mode 644; run: chmod 600 …` | Run the `chmod` it prints; the file must not be readable by others |
| `reading device key from OS keyring` | No keyring is running (common on headless Linux): set `ENTE_MCP_DEVICE_KEY_FILE` and log in again |
| Tools return `AUTH_FAILED` | The session was ended or expired: run `ente-mcp login` again |
| `NOT_FOUND` on downloads from a self-hosted server | Your museum may be very old; update `ghcr.io/ente/server` |
| `ente_search_description` isn't offered | Set `ENTE_MCP_CLIP_DIR` and restart your MCP client |
| `the search model … can't be loaded` | Check that both files are in `ENTE_MCP_CLIP_DIR`; on a checksum mismatch, download them again. Then restart |
| Search by description reports `not_indexed` files | Open an Ente app with machine learning on and let it finish indexing |
| An album is missing | Check `ENTE_MCP_ALBUMS` / `ENTE_MCP_EXCLUDE_ALBUMS`, and whether it's a hidden album |
