<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./assets/icon-dark.png" />
    <source media="(prefers-color-scheme: light)" srcset="./assets/icon.png" />
    <img src="./assets/icon.png" alt="TailCarry icon" width="96" />
  </picture>
</p>

# TailCarry

**English** | [简体中文](./README.zh-CN.md)

Send **files** and **text messages** directly between devices in your **Tailscale network (tailnet)** across macOS, Windows, and Linux. *(Formerly `tsdrop`.)*

- **Uses your existing Tailscale installation** — does not bundle or redistribute Tailscale.
- **Works across accounts and tagged devices** — transfers work between any devices in the same tailnet, including `tag:*` servers (unlike Taildrop, which is limited to a single user's devices).
- **Native Desktop App (`tailcarry-desktop`)** — pure-Go GPU desktop UI powered by [MyGo](https://mygo.run) (Metal on macOS, Direct3D 11 on Windows, no WebView/Electron), with system tray/menu bar persistence, native file drag-and-drop, clipboard screenshot paste, Tailscale Toolbox (Netcheck / Serve / SSH / WhoIs), and desktop notifications.
- **CLI & Local Web UI (`tailcarry`)** — single binary for headless Linux servers (auto-saves received files to `~/tailcarry-inbox/` and appends messages to `messages.log`) or desktop browser UI (`http://127.0.0.1:7798`).

## Download

Prebuilt binaries for macOS, Windows, and Linux are available on the [GitHub Releases](https://github.com/xcuYao/tailcarry/releases/latest) page:

- **Native Desktop**: `tailcarry-desktop-macos-arm64.dmg` (Apple Silicon), `tailcarry-desktop-macos-amd64.dmg` (Intel Mac), `tailcarry-desktop-windows-amd64.exe`
- **CLI / Web UI**: `tailcarry-darwin-*`, `tailcarry-linux-*`, `tailcarry-windows-amd64.exe`

## Quick Start

### 1. Native Desktop App (macOS / Windows)

Download and run **TailCarry** (`TailCarry.app` on macOS, `tailcarry-desktop-windows-amd64.exe` on Windows):
- Automatically listens on your Tailscale IP (`:7799`) and stays resident in the menu bar / system tray.
- Closing the window hides it to the tray so background receiving keeps working; right-click the tray icon to open the inbox or quit.
- Select a peer on the left, then drag & drop files, paste screenshots (`Ctrl/Cmd+V`), or type a message to send. Click a received file bubble to reveal it in Finder / Explorer.
- Default inbox directory: `~/Downloads/TailCarry/` (existing `tsdrop` users automatically retain their legacy `~/Downloads/tsdrop/` inbox and config).

### 2. CLI & Local Web UI (`tailcarry`)

macOS / Windows (opens the local web UI at `http://127.0.0.1:7798`):
```bash
./tailcarry serve --open
```

Linux (headless inbox mode, web UI disabled by default):
```bash
./tailcarry serve
```

### 3. Command-Line Usage (no local `serve` required to send)

```bash
# List tailnet devices and probe which ones are running TailCarry
tailcarry peers

# Send file(s) by short name, MagicDNS name, or Tailscale IP
tailcarry send my-nas ./report.pdf ./demo.zip

# Send a text message
tailcarry msg win-pc "Heading home"
echo "Build succeeded" | tailcarry msg my-mac -

# View or follow received files and messages (handy on Linux)
tailcarry inbox
tailcarry inbox -f
```

## Autostart Service (CLI / Linux Server)

```bash
# Install background service (macOS LaunchAgent / Linux systemd user / Windows Startup)
tailcarry service install

# Linux system-wide systemd service:
sudo tailcarry service install --system

# Uninstall
tailcarry service uninstall
```

## Flags

| Flag | Default | Description |
|---|---|---|
| `--inbox` | macOS/Win: `~/Downloads/TailCarry`<br>Linux: `~/tailcarry-inbox` | Directory for received files and `messages.log` |
| `--port` | `7799` | Peer transfer TCP port (bound to Tailscale IPs only) |
| `--ui` | macOS/Win: `127.0.0.1:7798`<br>Linux: `false` | Local web UI listen address (`tailcarry` CLI only) |
| `--allow` | empty (allow all peers in tailnet) | Comma-separated allowlist: peer names, `tag:server`, logins, or IPs |
| `--max-size` | `20GB` | Maximum single file size (`0` for unlimited) |

## Security & Tailscale ACLs

- **Authentication**: The receiver binds exclusively to Tailscale IPs, rejects non-Tailscale source addresses, and verifies the sender's identity via local `tailscale whois`. You can further restrict senders with `--allow`.
- **Integrity**: Files are streamed to a `.part` temporary file, verified with SHA-256 over HTTP trailers, sanitized against path traversal, and atomically renamed into the inbox.
- **Tailscale ACLs**: If you use custom ACLs in the Tailscale admin console, allow TCP port `7799`, for example:
  ```json
  {"action": "accept", "src": ["autogroup:member", "tag:home", "tag:server"], "dst": ["*:7799"]}
  ```
- **Custom Tailscale CLI path**: Set `TAILCARRY_TAILSCALE=/path/to/tailscale` (or legacy `TSDROP_TAILSCALE`) if the binary is not in a standard location.

## Building from Source

```bash
# Run tests
make test

# Cross-compile CLI / Web UI for all platforms (outputs to dist/)
make dist

# Cross-compile native desktop app (CGO_ENABLED=0)
make dist-desktop
```

## License

MIT License. See [LICENSE](./LICENSE).
