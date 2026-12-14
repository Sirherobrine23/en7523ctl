# en7523ctl

`en7523ctl` is a Go utility for maintaining the Airoha kernel and U-Boot patch series and running a multi-port UART log collector with an SSH console server.

The project has two independent areas:

- **Kernel/U-Boot migration tools**: import and export a single patch series as numbered OpenWrt patches.
- **Serial daemon/client**: reconnect to USB serial adapters, keep persistent UART logs, split logs immediately at EN7523 boot boundaries, expose shared consoles over SSH/Web/MCP, and let any local `en7523ctl` process act as a Docker-like client of the daemon.

The serial daemon does not require Git. Git is only required by the migration commands.

## Features

### Kernel, U-Boot and OpenWrt migration

- Uses the native `git` executable for clone, fetch, switch, reset, apply, commit, format-patch, and push operations.
- Applies mailboxes with `git am -3` first.
- Falls back to checked `git apply --index -p1`, then three-way application, for patches without mail headers or blob IDs.
- Uses only `airoha_all` for the kernel. Generic and target base patches are marked by a `<version>-openwrt` tag, without creating a separate base branch.
- Imports U-Boot from the package version tag, marking base patches with a `<version>-openwrt` tag and applying project patches on a configurable series branch (default `airoha_all` for imports). Exports use the current branch when none is configured.
- Preserves author, date, message, trailers and binary payloads. Exports first-parent diffs, including merge resolutions, with no Git version signature or text blob indices. Renames become delete/add diffs for the OpenWrt `patch` workflow.
- Numbers one series as `<group>-<sequence padded to four digits>-airoha_all-<subject>.patch`; the kernel group follows existing base patches, and U-Boot uses group `1000`.
- Recognizes legacy generated filenames only to import them into the single series and remove stale exports. Topic branches are never traversed.
- Refuses imports into dirty checkouts or unfinished Git operations; validates and generates exports before replacing old files.
- Supports the stable and testing kernel versions selected by the Airoha OpenWrt target.
- Handles patch installation across different filesystems. If a direct rename from `/tmp` to the OpenWrt tree fails with `EXDEV`, the exporter copies into a temporary file in the destination directory, syncs it, and performs a local atomic rename.

### UART daemon and SSH server

- Supports multiple serial ports.
- Accepts exact device paths or glob patterns such as `/dev/serial/by-id/usb-*_USB_Serial-*`.
- Automatically reconnects after unplug/replug or serial errors.
- Supports configurable baud rate, data bits, parity, stop bits, timeout, and read-only mode.
- Maintains an in-memory ring buffer for each UART.
- Maintains one per-boot log and one global append-only log for each UART.
- Maintains one daemon-wide NDJSON global log with one JSON object per UART line.
- Delays creation of a new log until at least 10 bytes are received or a newline is observed.
- Provides public-key-only SSH authentication.
- Supports interactive PTY sessions, CR/LF handling, echo, Backspace, Ctrl-C, Ctrl-D, and Ctrl-U.
- Allows multiple simultaneous writable CLI/SSH/Web/MCP console sessions; writes are serialized at the UART boundary.
- Provides Docker-like client commands over the daemon HTTP/WebSocket API, so relative firmware paths are resolved in the client's current working directory instead of the daemon's working directory.

### Web terminal and MCP server

- Serves a self-contained browser UART terminal from the same serial hub used by SSH.
- Uses `github.com/coder/websocket` for the interactive browser terminal. Binary WebSocket frames carry raw UART bytes in both directions.
- Browser, SSH, HTTP, and MCP interactive writes are shared. The only exclusive UART write lock is held while XMODEM/YMODEM is actively transferring a file.
- Sends XMODEM (128-byte or 1K) and YMODEM files from the browser and receives XMODEM/YMODEM files back to the browser.
- Exposes an MCP Streamable HTTP endpoint for agents. The MCP tools support port discovery, cursor-based incremental reads, shared writes, write-and-read exchanges, and prompt/substring waiting.
- Uses monotonic UART byte cursors so agents can resume reads without replaying previous output and detect when old data fell out of the ring buffer.
- Refuses unauthenticated non-loopback HTTP listeners; configure `web.token` before binding the web/MCP server outside localhost.

### TFTP server

- Sends images to a bootloader and receives dumps written back by the device.
- Finds a requested file anywhere below the served directories, so `tftpboot openwrt.bin` works without the client knowing the layout.
- Stores uploads in a separate directory that is also part of the lookup path.
- Stages uploads in a temporary file and installs them with an atomic rename.
- Negotiates `blksize`, `timeout`, and `tsize`, and refuses filenames that leave the served directories.
- Runs either the built-in engine or `github.com/pin/tftp/v3`.

## Requirements

- Go 1.23 or newer.
- Git in `PATH` for `migrate`, `export`, and `sync-kernels`.
- Permission to open the configured TTY devices.
- systemd for the optional user service.

On Debian and Ubuntu, USB serial devices are commonly assigned to `dialout`. On Arch Linux they may be assigned to `uucp`. Check the actual device group with:

```sh
stat -c '%A %U %G %n' /dev/ttyUSB0
```

Add the current account to the required group, then log out and back in:

```sh
sudo usermod -aG dialout "$USER"
```

## Build

```sh
go mod download
go test ./...
go build -trimpath -o en7523ctl ./cmd/en7523ctl
```

Install the binary for the current user:

```sh
install -Dm0755 en7523ctl "$HOME/.local/bin/en7523ctl"
```

Ensure `~/.local/bin` is in `PATH` when invoking the binary manually.

## Commands

```text
en7523ctl [--config file.json] <command>

migrate | main      import the kernel or U-Boot patch series
export              export the kernel or U-Boot series to OpenWrt patches
sync-kernels        synchronize airoha_all and its base tag from origin
serve               run the serial collector and SSH server
ports | ps          list UARTs from the running daemon
console             attach this terminal to a daemon-managed UART
xmodem-send         send a local file through the daemon with XMODEM
xmodem-receive      receive XMODEM into the client's current directory
ymodem-send         send a local file through the daemon with YMODEM
ymodem-receive      receive YMODEM into the client's current directory
serial              run direct serial file transfers (bypass the daemon)
tftp                run only the TFTP server
keygen [path]       generate an Ed25519 SSH host key
help                show command help
```

Examples:

```sh
en7523ctl migrate
en7523ctl migrate --from-openwrt
en7523ctl export
en7523ctl sync-kernels
en7523ctl serve
en7523ctl serial xmodem-send en7523 firmware.bin --1k
en7523ctl serial ymodem-send en7523 firmware.bin
en7523ctl serve
en7523ctl serve --no-tftp
en7523ctl serve --web --mcp
en7523ctl tftp --root /srv/tftp --upload-dir /srv/tftp/uploads --writable
```

### Docker-like daemon client

When `serve` is running with the Web API enabled, the same `en7523ctl` binary can be used as a thin client from any working directory. The daemon keeps ownership of the serial device; the client only sends UART bytes or uploads/downloads transfer data over HTTP/WebSocket.

The default client endpoint is `http://127.0.0.1:8080`. Override it with `--host/-H` or `EN7523CTL_HOST`; use `--token` or `EN7523CTL_TOKEN` when `web.token` is configured.

```sh
# shell A: long-running daemon
en7523ctl --config ~/.config/en7523ctl/config.json serve

# shell B: work directly from the directory containing the image
cd /mnt/Data/airoha_en7523/openwrt/bin/targets/airoha/en7523
en7523ctl ports
en7523ctl console en7523
en7523ctl xmodem-send en7523 ./openwrt-airoha-en7523-tplink_xx230v-v1-recovery.fip --1k
en7523ctl ymodem-send en7523 ./bootext.ram
```

The path after the port name is opened by the **client process**, before the bytes are uploaded to the daemon. Therefore `./bootext.ram`, `../image.bin`, shell-expanded globs, and other relative paths are relative to the client shell's PWD. The daemon never needs the source file to exist in its own filesystem.

Enable shell completion after installing the updated binary:

```sh
# zsh (~/.zshrc)
source <(en7523ctl completion zsh)

# bash (~/.bashrc, with bash-completion installed)
source <(en7523ctl completion bash)

# fish
en7523ctl completion fish > ~/.config/fish/completions/en7523ctl.fish
```

The four XMODEM/YMODEM client commands and their aliases complete daemon port names first, then local file paths. `ymodem-receive` completes directories only. Paths are resolved in the client shell's current directory; nested paths and `~/` are supported. Port lookup has a one-second timeout so an unavailable daemon does not stall completion.

Both send commands accept `--pre-send` and `--post-send` to write commands to the UART before and after the transfer. They also work with `serial xmodem-send` and `serial ymodem-send` in direct mode. These are UART commands; they are not executed by the client's shell. A carriage return (`\r`, Enter) is appended unless the command already ends in `\r` or `\n`. `--post-send` runs only after a successful transfer. In daemon mode the commands and transfer share the exclusive UART lock, and the UART reader is opened before `--pre-send` so an immediate handshake is captured. Update and restart the daemon to use these options.

```sh
en7523ctl xmodem-send en7523 ./firmware.bin \
  --pre-send "xmdm a1000000 {fileSizeHex}" \
  --post-send "go a1000000"
```

Both command templates support the following placeholders. Unknown placeholders are rejected before sending UART bytes.

| Placeholder     | Value                                                      |
| --------------- | ---------------------------------------------------------- |
| `{fileSize}`    | Local file size in bytes, decimal                          |
| `{fileSizeHex}` | Local file size in lowercase hexadecimal, without `0x`     |
| `{fileName}`    | Local filename without its directory                       |
| `{remoteName}`  | Name sent in the YMODEM header (local filename for XMODEM) |

Receive commands behave the same way in the opposite direction:

```sh
# defaults to ./xmodem-receive.bin
en7523ctl xmodem-receive en7523

# explicit local path
en7523ctl xmodem-receive en7523 ./flash-dump.bin

# YMODEM preserves the transmitted filename and defaults to the current dir
en7523ctl ymodem-receive en7523

en7523ctl -H http://serial-host:8080 --token "$EN7523CTL_TOKEN" ports
```

`en7523ctl console <port>` uses the same raw WebSocket byte transport as the browser terminal. UART RX is broadcast to all attached clients and normal writes are shared. `Ctrl-]` detaches only the local CLI client. XMODEM/YMODEM remains the only operation that takes the exclusive transfer lock.

The existing `en7523ctl serial ...` commands are intentionally retained as **direct** mode for recovery/debugging when no daemon is running; they open the configured TTY themselves.

## Configuration

The following configuration is suitable for the user service included in this repository. Its paths are relative to the user's home directory because the service sets `WorkingDirectory=%h`.

Create the directories:

```sh
mkdir -p "$HOME/.config/en7523ctl"
mkdir -p "$HOME/.local/state/en7523ctl"
```

Create `~/.config/en7523ctl/config.json`:

```json
{
  "migration": {
    "root_dir": "/mnt/Data/airoha_en7523",
    "kernel_repository": "https://sirherobrine23.com.br/airoha_en7523/kernel.git",
    "kernel_repository_upstream": "https://github.com/gregkh/linux.git",
    "main_kernel": "linux",
    "openwrt": "openwrt",
    "u_boot": "u-boot",
    "u_boot_repository_upstream": "https://github.com/u-boot/u-boot.git",
    "u_boot_branch": "",
    "patcher_source": 0,
    "ignore_generic": false,
    "push": false,
    "manual_shell": true
  },
  "daemon": {
    "listen": "0.0.0.0:2222",
    "host_key": ".config/en7523ctl/ssh_host_ed25519_key",
    "authorized_keys": ".ssh/authorized_keys",
    "user": "serial",
    "log_dir": ".local/state/en7523ctl",
    "unified_global_log_file": "global/serial_global.log",
    "ring_bytes": 1048576,
    "reconnect_delay": "3s",
    "ports": [
      {
        "name": "en7523",
        "device": "/dev/serial/by-id/usb-*_USB_Serial-*",
        "baud": 115200,
        "data_bits": 8,
        "parity": "none",
        "stop_bits": 1,
        "read_only": false,
        "reboot_split": true,
        "log_file": "{name}/boots/{yyyy}/{MM}/{dd}/{hh}-{mm}-{ss}_{unix}.log",
        "global_log_file": "{name}/global/serial.log",
        "read_timeout": "500ms"
      }
    ]
  },
  "web": {
    "enabled": true,
    "listen": "127.0.0.1:8080",
    "token": "",
    "max_upload_bytes": 268435456,
    "session_timeout": "30m",
    "mcp": {
      "enabled": true,
      "path": "/mcp",
      "max_read_bytes": 65536,
      "max_wait": "30s"
    }
  }
}
```

When running the daemon manually with these relative paths, start it from the home directory:

```sh
cd "$HOME"
"$HOME/.local/bin/en7523ctl" \
  --config "$HOME/.config/en7523ctl/config.json" serve
```

### Migration configuration

| Field                        | Description                                                                                                                                                             |
| ---------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `root_dir`                   | Parent directory containing the kernel and OpenWrt trees.                                                                                                               |
| `main_kernel`                | Kernel checkout used for both migration and export.                                                                                                                     |
| `openwrt`                    | OpenWrt source tree directory.                                                                                                                                          |
| `u_boot`                     | U-Boot checkout directory, normally `u-boot`.                                                                                                                           |
| `u_boot_repository_upstream` | Upstream U-Boot clone/fetch URL.                                                                                                                                        |
| `u_boot_branch`              | Optional U-Boot series branch. Empty uses the current branch for export and `airoha_all` for import; an explicit name may resolve locally or under `origin/` on export. |
| `patcher_source`             | Kernel only: `0` replays the saved `airoha_all` series in place; `1` imports OpenWrt project patches. `migrate --from-openwrt` selects `1`.                             |
| `ignore_generic`             | Reuse the recorded kernel baseline instead of rebuilding generic and target base patches.                                                                               |
| `push`                       | Kernel only: force-push `airoha_all` and tags, then export patches.                                                                                                     |
| `manual_shell`               | Open `$SHELL` with `FILE_PATCH` set after automatic patch application fails.                                                                                            |

### Patch migration commands

```sh
en7523ctl migrate                         # rebuild airoha_all in main_kernel
en7523ctl migrate --from-openwrt          # OpenWrt patches -> main_kernel airoha_all
en7523ctl export                          # main kernel -> OpenWrt

en7523ctl migrate --target u-boot          # tag from uboot-airoha/Makefile -> U-Boot checkout
en7523ctl migrate --target u-boot --tag v2026.07
en7523ctl export --target u-boot
# Existing U-Boot branch:
en7523ctl export --target u-boot --branch airoha_en7580
```

Kernel migrations run directly in `main_kernel`. Before rebuilding, the current
`airoha_all` project series is staged, then the selected upstream tag is fetched
with `--depth 2`. An orphan branch starts at the tag's parent, `git commit -C`
records that snapshot as a root commit, and `git cherry-pick` replays the tagged
commit. The resulting branch replaces `airoha_all`; OpenWrt base patches and the
saved project series are then applied there. Upstream tags are left intact.
`--from-openwrt` takes the project series from OpenWrt instead, and can initialize
an absent checkout. `ignore_generic` reuses the existing OpenWrt base tag.
If migration fails after replacing the branch, the previous series remains
reachable at a local `refs/en7523ctl/previous-*` ref printed in the error output.

`backport_kernel` and `rewrite_history` have been removed; old JSON keys are
ignored. `export --new` remains accepted as a deprecated alias for `export`.

U-Boot always imports from `package/boot/uboot-airoha/patches`. Patches below
`1000` form the OpenWrt base; legacy exports starting at `1000` and new generated
patches form the project series. Without `--branch`/`u_boot_branch`, export uses
the current branch (for example `main`); import creates `airoha_all`.

Both targets mark the **last commit before your changes** with a fixed tag
name: the upstream version tag plus `-openwrt`, for example
`v6.18.55-openwrt` or `v2026.07-openwrt`. There are no base-tag flags or
configuration fields. Imports create/update this marker after applying the
OpenWrt base patches and create no base branch.

Export automatically finds the nearest `<version>-openwrt` tag on the series'
first-parent history and exports `tag..series`. Lightweight and annotated tags
are accepted. This also handles a source kernel version different from OpenWrt,
or a U-Boot version selected with `migrate --tag`.

For an existing U-Boot checkout, mark its known base once, inside that repository:

```sh
git tag v2026.07-openwrt origin/openwrt
en7523ctl export --target u-boot
```

For the kernel, mark its last base commit as `v<kernel-version>-openwrt`.
Export leaves tags and the checkout intact. A missing versioned marker causes an
error before replacing patches. Old base branches, unversioned `openwrt` tags
and internal boundary refs are not used. Kernel push/sync includes versioned
OpenWrt markers without force-fetching unrelated upstream tags.
`--new` is kernel-only; `--tag` and `--branch` are U-Boot-only.

Binary data is preserved for Git import/export. OpenWrt's ordinary `patch`/quilt
application cannot install Git binary payloads; those files require package
source files or a separate install step. They are never silently discarded with
`--no-binary`. Text patches use `a/` and `b/` prefixes without timestamps.
OpenWrt's canonical refresh command is
`QUILT_DIFF_OPTS="-p" quilt refresh -p ab --no-index --no-timestamps`; see the
[OpenWrt patch workflow](https://openwrt.org/docs/guide-developer/toolchain/use-patches-with-buildsystem).

### Serial port configuration

The daemon-level `unified_global_log_file` field configures the NDJSON global log shared by all serial ports. Relative paths are resolved inside `daemon.log_dir`.

| Field             | Description                                                    |
| ----------------- | -------------------------------------------------------------- |
| `name`            | Stable logical name used by SSH commands and log templates.    |
| `device`          | Exact TTY path or glob pattern. Prefer `/dev/serial/by-id/*`.  |
| `baud`            | Serial baud rate. Defaults to `115200`.                        |
| `data_bits`       | Number of data bits. Defaults to `8`.                          |
| `parity`          | `none`, `odd`, or `even`.                                      |
| `stop_bits`       | One or two stop bits.                                          |
| `read_only`       | Disable writable SSH console access for this UART.             |
| `reboot_split`    | Split the per-boot log when an EN7523 boot marker is detected. |
| `log_file`        | Template for the current per-boot log.                         |
| `global_log_file` | Append-only file containing every received UART byte.          |
| `read_timeout`    | Serial read timeout, for example `500ms`.                      |

### Web and MCP configuration

The browser terminal and MCP endpoint share one HTTP listener. They are disabled by the built-in defaults so upgrading an existing installation does not unexpectedly open another TCP port; set `web.enabled`, `web.mcp.enabled`, or use `serve --web --mcp` to enable them. The supplied example/user configuration enables both on localhost.

| Field                    | Description                                                                                           |
| ------------------------ | ----------------------------------------------------------------------------------------------------- |
| `web.enabled`            | Serve the browser UART terminal and `/api/...` endpoints.                                             |
| `web.listen`             | HTTP listen address. Defaults to `127.0.0.1:8080`.                                                    |
| `web.token`              | Shared Bearer token for web APIs and MCP. Required when the listener is not loopback.                 |
| `web.max_upload_bytes`   | Maximum browser X/YMODEM send file size.                                                              |
| `web.session_timeout`    | Retained for configuration compatibility; shared WebSocket terminals do not hold an idle write lease. |
| `web.mcp.enabled`        | Serve MCP on the same HTTP listener.                                                                  |
| `web.mcp.path`           | MCP Streamable HTTP path, normally `/mcp`.                                                            |
| `web.mcp.max_read_bytes` | Maximum bytes returned by one MCP serial read/expect operation.                                       |
| `web.mcp.max_wait`       | Maximum long-poll/expect timeout accepted from an MCP client.                                         |

Open `http://127.0.0.1:8080/` for the browser terminal. If `web.token` is set, enter the same token in the page; the terminal reconnects its WebSocket with that token. MCP clients use `http://127.0.0.1:8080/mcp`; when a token is configured, send it as `Authorization: Bearer <token>`.

The HTTP server and stdio bridge use the official [`github.com/modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) v1.8.0. The SDK handles JSON-RPC, protocol negotiation, request metadata, JSON/SSE responses, cancellation, and tool argument validation. Supported protocol versions are `2026-07-28`, `2025-11-25`, `2025-06-18`, `2025-03-26`, and `2024-11-05`; clients negotiate these through the SDK rather than project-specific version checks. Go 1.25 or newer is required.

The HTTP transport is stateless and returns JSON responses. GET/DELETE on the MCP path return `405 Method Not Allowed`; POST carries the MCP requests. Use an MCP client that sends the standard `Content-Type` and `Accept` headers. Each HTTP request is limited to 8 MiB. For separate watch ownership when using HTTP directly, send a stable `X-En7523ctl-MCP-Client` value of up to 128 characters; the stdio bridge generates one automatically.

For agents that launch a local MCP process instead of connecting to Streamable HTTP directly, use the stdio bridge:

```sh
en7523ctl mcp --local
```

The local process does not open the UART itself. It runs an SDK MCP server over stdio and forwards tool calls through an SDK Streamable HTTP client to the already-running daemon, so serial ownership, shared writes, ring-buffer cursors, and the X/YMODEM transfer lock remain centralized. The daemon endpoint is selected with the same `-H` / `EN7523CTL_HOST` and `--token` / `EN7523CTL_TOKEN` options used by the other client commands. `--path` or `EN7523CTL_MCP_PATH` overrides the configured MCP path.

A typical agent configuration is:

```json
{
  "command": "en7523ctl",
  "args": ["mcp", "--local"]
}
```

`stdout` is reserved for newline-delimited JSON-RPC messages; bridge diagnostics go to `stderr`. The bridge connects to the daemon and loads its tool catalog before serving stdio; the daemon must have its MCP HTTP endpoint enabled (`web.mcp.enabled` or `serve --mcp`). `--max-message-bytes` limits inbound and outbound stdio frames (8 MiB by default). Local-file transfer contents use the existing streaming HTTP API rather than being embedded in JSON-RPC messages.

The MCP server exposes most of the daemon-side bench controls:

- UART discovery/state: `serial_list_ports`, `serial_port_status`, and `serial_tail`.
- Cursor-based I/O: `serial_read`, `serial_read_exact`, `serial_write`, `serial_write_and_read`, and `serial_expect`.
- Persistent matching: `serial_watch_add`, `serial_watch_list`, `serial_watch_remove`, and `serial_watch_poll`. A watch can match `contains`, `exact_line`, or `regex`, can be one-shot or persistent, and can optionally request a notification.
- X/YMODEM inline transfers: `serial_xmodem_send`, `serial_xmodem_receive`, `serial_ymodem_send`, and `serial_ymodem_receive`. Inline payloads are Base64 and intentionally limited to 4 MiB; X/YMODEM remains the only operation that takes the exclusive UART transfer lock.
- Local-file X/YMODEM transfers: `serial_xmodem_send_file`, `serial_xmodem_receive_file`, `serial_ymodem_send_file`, and `serial_ymodem_receive_file`. These are implemented by `en7523ctl mcp --local`, so `./firmware.bin` is resolved relative to the MCP process working directory rather than the daemon working directory.
- Persistent logs: `serial_log_tail`, `serial_global_log_tail`, and `serial_unified_log_tail`.
- TFTP inspection: `tftp_status`, `tftp_list`, and `tftp_find`.

For agent loops, keep the returned `next_cursor` and pass it back as `cursor` on the next call. `truncated: true` means the requested cursor was older than the in-memory ring and the result starts at the oldest retained byte.

For asynchronous prompt detection, create a watch such as:

```json
{
  "name": "serial_watch_add",
  "arguments": {
    "port": "en7523",
    "pattern": "U-Boot>",
    "match_type": "contains",
    "once": true,
    "notify": true
  }
}
```

When `mcp --local` owns that watch, a match is emitted on stdio as the custom JSON-RPC notification `notifications/en7523ctl/serial_match`; the notification parameters include the watch/event IDs, matching UART data, cursor, and timestamp. Direct stateless HTTP MCP clients can use `serial_watch_poll` as the reliable fallback because the stateless MCP endpoint is not a persistent server-push channel. The bridge sends the custom notification through the SDK connection, which serializes it with tool responses; its event polling stops when the stdio session ends. `serial_expect` remains the simpler synchronous choice when the agent can block one tool call until a prompt appears.

### TFTP configuration

The TFTP server starts together with the serial daemon: `serve` runs it unless
`enabled` is `false` or `--no-tftp` is given. When it was not requested
explicitly and it cannot start, for example because UDP/69 needs privileges the
daemon does not have, the reason is logged and the serial collector keeps
running. Set `"enabled": true` or use `serve --tftp` to make that failure stop
the daemon instead. The standalone `tftp` command always runs it.

| Field              | Description                                                                                   |
| ------------------ | --------------------------------------------------------------------------------------------- |
| `enabled`          | Omit it to start with the daemon. `false` keeps it off, `true` makes a startup failure fatal. |
| `engine`           | `builtin` (default) or `pin` for `github.com/pin/tftp/v3`.                                    |
| `listen`           | UDP listen address. Port 69 requires extra privileges, see below.                             |
| `root`             | Directory served to clients and base for relative paths in this section.                      |
| `upload_dir`       | Directory that receives write requests. Relative paths resolve inside `root`.                 |
| `search_dirs`      | Extra directories to look files up in, for example an OpenWrt `bin/targets` tree.             |
| `recursive_lookup` | Search subdirectories when the exact path is missing. Enabled unless set to `false`.          |
| `max_lookup_depth` | How deep a recursive lookup descends. Defaults to `8`.                                        |
| `writable`         | Accept write requests. Disabled by default.                                                   |
| `allow_overwrite`  | Let an upload replace an existing file.                                                       |
| `create_dirs`      | Create the served directories and any missing upload subdirectory.                            |
| `max_file_size`    | Reject uploads larger than this many bytes. `0` disables the limit.                           |
| `block_size`       | Largest `blksize` accepted during option negotiation. Defaults to `1428`.                     |
| `timeout`          | Retransmission timeout, for example `2s`.                                                     |
| `retries`          | Retransmissions before a transfer is aborted.                                                 |
| `single_port`      | Serve every transfer from the listening port. `pin` engine only.                              |
| `anticipate`       | Packets sent before waiting for an ACK. `pin` engine only, experimental.                      |

## TFTP server

It starts with the daemon:

```sh
en7523ctl --config /etc/en7523ctl/config.json serve
```

Use `serve --tftp` to require it, so the daemon refuses to start when the TFTP
server cannot listen, and `serve --no-tftp` to leave it out entirely.

Or on its own, which needs no configuration file:

```sh
en7523ctl tftp --root /srv/tftp --upload-dir /srv/tftp/uploads --writable --create-dirs
```

### File lookup

A read request is resolved in this order:

1. The exact relative path in `root`, then in `upload_dir`, then in each entry of `search_dirs`.
2. When `recursive_lookup` is enabled, the same directories are walked and every
   file whose trailing path elements match the request is a candidate.

The shallowest candidate wins, ties are broken alphabetically, and a request that
matched more than one file is logged. A request may therefore name only the file:

```text
root/builds/2026-08/openwrt-airoha-en7523.bin
```

is served for `tftpboot openwrt-airoha-en7523.bin` and also for
`tftpboot 2026-08/openwrt-airoha-en7523.bin`.

Symbolic links that leave a served directory are refused, and a filename
containing a `..` element is rejected instead of being collapsed, so a client
never receives a different file than the one it asked for. Use
`tftp find <file>` on the SSH console to see what a request would return.

### Uploads

Write requests always land in `upload_dir`, never in `root` or in a
`search_dirs` entry, even when the client sends a path. This keeps device dumps
apart from the images being served while still making them readable:

```sh
# on the device
tftpput 0x80000000 0x2000000 192.168.1.10 nand-dump.bin
```

The file is written to `<upload_dir>/nand-dump.bin` through a temporary file in
the same directory and installed with an atomic rename, so an interrupted
upload never leaves a truncated image behind. Because `upload_dir` is part of
the lookup path, the same device can read the dump back with
`tftpboot nand-dump.bin`.

An existing file is only replaced when `allow_overwrite` is true, and
`max_file_size` rejects an upload both from the announced `tsize` and while the
data arrives.

### Engines

|                   | `builtin`                     | `pin`                        |
| ----------------- | ----------------------------- | ---------------------------- |
| Dependencies      | none                          | `github.com/pin/tftp/v3`     |
| Options           | `blksize`, `timeout`, `tsize` | `blksize`, `tsize`           |
| Block size        | as configured                 | clamped to the interface MTU |
| Single-port mode  | no                            | `single_port`                |
| Send-ahead window | no                            | `anticipate`                 |

Both engines share the file lookup, the upload directory, the size limit, and
the transfer reporting on the SSH console. `builtin` is the default and is the
better fit for a bootloader that negotiates the `timeout` option. Choose `pin`
when a strict firewall requires every packet to come from the listening port
(`single_port`), or to try the `anticipate` window on a slow link. Both settings
are experimental in that library: `anticipate` sends packets ahead of the
acknowledgement, which is not part of the protocol, so test it against the
actual client before relying on it.

### Binding to port 69

Port 69 is privileged. Either grant the capability to the binary:

```sh
sudo setcap 'cap_net_bind_service=+ep' /usr/local/bin/en7523ctl
```

or keep the daemon on a high port and redirect:

```sh
en7523ctl tftp --listen 0.0.0.0:6969
sudo nft add rule inet nat prerouting udp dport 69 redirect to :6969
```

A systemd _user_ service cannot bind below port 1024 at all, so use the high
port there. The system unit in `systemd/` requests
`AmbientCapabilities=CAP_NET_BIND_SERVICE` instead.

## Log file templates

`daemon.ports[].log_file` and `daemon.ports[].global_log_file` support these placeholders:

| Placeholder | Value                                         |
| ----------- | --------------------------------------------- |
| `{yyyy}`    | Four-digit year.                              |
| `{yy}`      | Two-digit year.                               |
| `{MM}`      | Month, `01` through `12`.                     |
| `{dd}`      | Day of month.                                 |
| `{hh}`      | Hour in 24-hour format.                       |
| `{mm}`      | Minute.                                       |
| `{ss}`      | Second.                                       |
| `{unix}`    | Unix timestamp.                               |
| `{name}`    | Logical port name.                            |
| `{device}`  | Physical TTY basename, for example `ttyUSB0`. |
| `{baud}`    | Configured baud rate.                         |

`daemon.unified_global_log_file` supports the time placeholders only: `{yyyy}`, `{yy}`, `{MM}`, `{dd}`, `{hh}`, `{mm}`, `{ss}`, and `{unix}`.

All substituted tokens are sanitized before becoming part of a filename. Slashes, spaces, parentheses, and other unsafe characters are replaced with underscores.

Example template using one subdirectory per logical UART and date:

```json
"log_file": "{name}/boots/{yyyy}/{MM}/{dd}/{hh}-{mm}-{ss}_{unix}.log"
```

For port `en7523`, it produces a path similar to:

```text
en7523/boots/2026/07/25/14-32-08_1785000728.log
```

The log path is determined entirely by the configuration. UART output, including U-Boot's `Model:` line, is not inspected and never changes the file name. Include `{ss}` or `{unix}` to avoid collisions between boots close together.

## Per-boot log splitting

When `reboot_split` is enabled, the per-boot writer detects a new EN7523 boot at either marker:

```text
Secure key does not exist
EN7523DRAMC
```

The previous boot log ends immediately before the marker. A new log path is selected immediately, and every byte starting at the marker is written to the new file. No U-Boot banner or `Model:` line is required.

The EN7523 ROM normally prints both markers during one startup. When `EN7523DRAMC` follows `Secure key does not exist` within 30 seconds, it is treated as the companion marker of the same startup. Other markers, including another secure-key marker during a rapid reboot loop, still start a new log.

If a generated path already exists, the daemon appends a numeric suffix such as `_2` instead of mixing two boots in one file.

## Global UART logs

Every port has an independent raw global log, normally:

```json
"global_log_file": "{name}/global/serial.log"
```

The per-port global log:

- contains all UART bytes across every boot;
- is not split on reboot markers;
- is never renamed from UART content;
- is opened in append mode;
- survives TTY reconnects and daemon restarts.

The per-port global log is written before per-boot rotation, providing a continuous raw history even if log splitting fails.

The daemon also maintains one NDJSON global log shared by all ports, configured with:

```json
"unified_global_log_file": "global/serial_global.log"
```

This log stores one JSON object per UART line, without wrapping the records in an array:

```json
{"time":"2026-07-16T10:30:00-03:00","port":"en7523","serial_device":"usb-1a86_USB_Serial-if00-port0","device":"/dev/serial/by-id/usb-1a86_USB_Serial-if00-port0","line":"U-Boot 2026.01-OpenWrt-r35153"}
{"time":"2026-07-16T10:30:01-03:00","port":"en7523","serial_device":"usb-1a86_USB_Serial-if00-port0","device":"/dev/serial/by-id/usb-1a86_USB_Serial-if00-port0","line":"Linux booting..."}
```

Use the per-port global log when exact raw bytes matter. Use the unified global log when processing or comparing events across multiple serial devices.

When read through SSH, `unified-global-log` renders the NDJSON records in a Docker Compose-like format:

```text
en7523       | U-Boot 2026.01-OpenWrt-r35153
en7523       | Linux booting...
```

## Lazy log creation

A newly selected log path is not created immediately. The daemon first buffers incoming bytes and materializes the file only when:

- at least 10 bytes have been received; or
- a newline byte (`\n`) has been received.

When materialized, the entire buffered prefix is written first. If the UART disconnects or the daemon stops with fewer than 10 bytes and no newline, that fragment is treated as noise and no new file is created.

Existing global logs are reopened in append mode immediately, so a short legitimate fragment is not lost after a daemon restart.

## SSH access

Generate an SSH host key from the home directory:

```sh
cd "$HOME"
"$HOME/.local/bin/en7523ctl" \
  --config "$HOME/.config/en7523ctl/config.json" keygen
```

The public keys allowed to connect are read from `daemon.authorized_keys`. The configuration above uses the account's normal `~/.ssh/authorized_keys` file.

Connect with the SSH username configured in `daemon.user`:

```sh
ssh -p 2222 serial@localhost
```

When the SSH client allocates a PTY, the interactive shell provides a small terminal UI:

- The first `Tab` completes the common prefix and lists matching commands, serial ports, flags, and host files. Press `Tab` again to cycle forward through the matches, or `Shift-Tab` to cycle backward.
- `Up` and `Down` navigate command history.
- `Ctrl-C` cancels the current input line or detaches from follow/attach modes. During a modem transfer it cancels the transfer.
- `Ctrl-D` exits an empty prompt.
- Inside a writable console, `Ctrl-]` opens the console command prompt. `Ctrl-A Ctrl-S`, like picocom, opens an XMODEM send prompt with host-file completion. Use `Ctrl-A Ctrl-A` to send a literal Ctrl-A byte to the UART.

Interactive commands:

```text
help
list
status
tail <name> [bytes]
log <name> [-f] [tail-bytes]
global-log <name> [-f] [tail-bytes]
all-log <name> [-f] [tail-bytes]
unified-global-log [-f] [tail-bytes]
tftp [status|ls [dir]|find <file>]
attach <name>
console <name>
xmodem-send <name> <file> [1k]
xmodem-receive <name> <file>
ymodem-send <name> <file> [remote-name]
ymodem-receive <name> <dir>
exit
```

Command behavior:

- `list` and `status` show connection state, modem-transfer lock state, TTY path, byte count, current per-boot log, global log, unified global log, and last error.
- `tail` reads the in-memory ring buffer.
- `log` reads the current per-boot log. Supplying a byte count returns only the end of the file. Add `-f` or `--follow` to keep streaming new UART data.
- `global-log` and `all-log` read the continuous append-only raw UART history for one port. Add `-f` or `--follow` to keep streaming new UART data.
- `unified-global-log` reads the daemon-wide UART history rendered like Docker Compose logs. Add `-f` or `--follow` to keep streaming new lines.
- `tftp` reports the listen address, the served directories, counters, and the transfers in progress. `tftp ls` lists the files in every served directory and `tftp find <file>` shows which file a read request would return.
- `attach` follows new UART output without allowing writes. Press Ctrl-C to detach.
- `console` provides bidirectional UART access. Press `Ctrl-]` to open a command prompt without losing the UART session. Press `Ctrl-A Ctrl-S` to prefill `xmodem-send` directly, then select the host file with `Tab`.
- From the console command prompt, use `xmodem-send <file> [1k]` or `ymodem-send <file> [remote-name]`; commands and host paths support the same repeated-`Tab` completion cycle. The UART view resumes after the progress bar completes. Use `close` or `.` to detach, and `resume` to return without transferring.
- `xmodem-send`, `xmodem-receive`, `ymodem-send`, and `ymodem-receive` show byte progress, transfer rate, and ETA while transferring files between the daemon host and the device UART. XMODEM receive uses an indeterminate bar with `ETA --:--` because XMODEM does not carry the file size.

Console command prompt:

```text
resume | r
close | .
xmodem-send <file> [1k]
ymodem-send <file> [remote-name]
```

- `console` is rejected for ports configured with `read_only: true`.
- File transfer and `console` are rejected for ports configured with `read_only: true`.
- Any number of console/WebSocket/MCP sessions may write to a UART. XMODEM/YMODEM acquires the only exclusive write lock; normal writes receive a transfer-busy error until that transfer finishes or is canceled.

Commands can also be executed without an interactive shell:

```sh
ssh -p 2222 serial@localhost status
ssh -p 2222 serial@localhost 'tail en7523 65536'
ssh -p 2222 serial@localhost 'log en7523 1048576'
ssh -p 2222 serial@localhost 'global-log en7523 1048576'
ssh -p 2222 serial@localhost 'unified-global-log 1048576'
ssh -p 2222 serial@localhost 'unified-global-log -f 1048576'
ssh -p 2222 serial@localhost 'xmodem-send en7523 /tmp/firmware.bin 1k'
```

Authentication is public-key-only. Password and anonymous authentication are not supported.

## Running as a systemd user service

The included user unit runs the daemon as the current login account. It does not create a dedicated system user and does not require root during normal operation.

Install the unit and documentation:

```sh
mkdir -p "$HOME/.config/systemd/user"
mkdir -p "$HOME/.local/share/doc/en7523ctl"

install -m0644 systemd/en7523ctl-user.service \
  "$HOME/.config/systemd/user/en7523ctl.service"
install -m0644 README.md \
  "$HOME/.local/share/doc/en7523ctl/README.md"

systemctl --user daemon-reload
systemctl --user enable --now en7523ctl.service
```

Inspect status and logs:

```sh
systemctl --user status en7523ctl.service
journalctl --user -u en7523ctl.service -f
```

Restart after changing `config.json`:

```sh
systemctl --user restart en7523ctl.service
```

To keep the user service running after logout and start it during boot, enable lingering once:

```sh
sudo loginctl enable-linger "$USER"
```

Disable it with:

```sh
sudo loginctl disable-linger "$USER"
```

The account must already have permission to open the serial device. A user service cannot bypass TTY ownership or group permissions.

## User service hardening

The supplied unit:

- runs from the user's home directory;
- restarts after failures;
- makes the host filesystem read-only through `ProtectSystem=strict`;
- keeps the home directory read-only except for `~/.local/state/en7523ctl`;
- does not use `PrivateDevices`, because the daemon must access `/dev/ttyUSB*` and `/dev/serial/by-id/*`;
- permits only Unix, IPv4, and IPv6 sockets;
- prevents privilege escalation.

If your systemd version does not support one of the hardening directives in a user unit, remove only the unsupported directive shown in `systemctl --user status` and keep the remaining restrictions.

## Firewall and exposure

The example listens on `0.0.0.0:2222`, which exposes the SSH server on every IPv4 interface. Restrict the firewall to trusted management networks, or bind only to localhost:

```json
"listen": "127.0.0.1:2222"
```

For remote access through an existing SSH host, bind to localhost and use forwarding:

```sh
ssh -L 2222:127.0.0.1:2222 user@uart-host
ssh -p 2222 serial@127.0.0.1
```

## Troubleshooting

### Permission denied opening the UART

Check ownership and current group membership:

```sh
stat -c '%A %U %G %n' /dev/ttyUSB0
id
```

After adding the user to `dialout` or `uucp`, log out and back in. Restarting only the service does not update the groups of an already running user manager. When necessary, terminate the user manager after logging out or reboot the host.

### The SSH port is not listening

```sh
systemctl --user status en7523ctl.service
journalctl --user -u en7523ctl.service -n 100 --no-pager
ss -lntp | grep 2222
```

Verify that the host key exists and the authorized-keys file contains at least one valid public key.

### Interactive SSH commands do not submit on Enter

Use the current version of the server. It accepts CR, LF, and CRLF in PTY sessions and performs server-side echo. Older versions that only waited for LF appeared to ignore commands from normal SSH clients.

### `export` reports `invalid cross-device link`

Use the current exporter. It handles `EXDEV` by copying into the destination filesystem and then performing an atomic local rename. The temporary staging directory and the OpenWrt source tree no longer need to be on the same mount.

### No log file is created

This is expected until the UART sends at least 10 bytes or one newline. Check the in-memory state over SSH:

```sh
ssh -p 2222 serial@localhost status
ssh -p 2222 serial@localhost 'tail en7523 4096'
```

## Security notes

- Keep `authorized_keys` restricted to trusted administrators.
- Prefer `read_only: true` when remote UART writes are unnecessary.
- Bind the SSH server to localhost or a management interface whenever possible.
- Protect the generated host private key with mode `0600`.
- The writable `console` command has the same practical impact as physical access to the UART.
