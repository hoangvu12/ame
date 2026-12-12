# ame

A League of Legends skin changer for Windows. Lets you select and apply skins directly in the client during champion select. Heavily inspired by [Rose](https://github.com/Alban1911/Rose).

## How it works

1. Detects your League of Legends installation automatically
2. Sets up Pengu Loader on first run
3. Injects a plugin into the League client that adds skin selection UI
4. Communicates over WebSocket between the plugin and the Go backend
5. Downloads pre-built skin packages for your game version and writes them into the game's own files for the match (WadAlign, a port of Rose's), restoring the originals afterwards

## Requirements

- Windows
- League of Legends installed
- Administrator privileges

## Installation

Download `ame.exe` from the [releases page](https://github.com/hoangvu12/ame/releases) and run it. First-run setup is automatic.

To uninstall, run `uninstall.bat` included in the release.

## Launch diagnostic logs

AME keeps launch, overlay, suspend/resume, and Unstuck diagnostics in
`%LOCALAPPDATA%\ame\logs\launch.jsonl`. Two rotated backups retain recent history
across application restarts and normal PC reboots, using approximately 1.5 MB total.
Use **Download logs** in AME settings to export retained backend history together
with the current plugin diagnostics. Routine skin selection and cache messages
are omitted. If a launch freezes, export after recovery and include the approximate
time of the failure. An abrupt power loss can still lose the most recent writes.

## Building from source

Requires Go 1.22+ and a C compiler for cgo (MinGW-w64 gcc on PATH) on Windows.

```
go mod tidy
CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o dist/ame.exe ./cmd/ame
```

Skin packages are downloaded from
[LeagueSkins](https://github.com/Alban1911/LeagueSkins). Set
`AME_SKIN_CDN_URL` and `AME_SKIN_CDN_TOKEN` to use ame's own skin CDN instead.

## Project structure

```
cmd/ame/        Main application entry point
internal/
  config/       Settings persistence
  game/         Game directory detection
  server/       WebSocket server
  setup/        First-run setup
  skin/         Skin download
  wadalign/     Places skin packages into the game's WAD files
  wadpatch/     Writes those patches into the game files and restores them
  updater/      Auto-update from GitHub releases
src/            League client plugin (JavaScript)
```

## Features

- Auto-detects League of Legends game directory
- Skin selection UI injected into champion select
- Skins and chromas, including inherited animations and the 30 alternate forms listed in AME. Gear forms are fixed selections; original in-game progression/form-switching systems are not implemented.
- Auto-apply for ARAM and other game modes
- System tray with show/hide controls
- Automatic updates from GitHub releases

## Credits

- [Pengu Loader](https://github.com/PenguLoader/PenguLoader) — JavaScript plugin loader for the League of Legends Client
- [Rose](https://github.com/Alban1911/Rose) — Inspiration for this project

## Disclaimer

This is an unofficial fan-made tool. It is not endorsed by Riot Games. Use at your own risk.

## Runtime notes

Packages are made for one game build: after a League patch, skins are unavailable until
packages for the new build are published, rather than applying stale ones.

`go test ./...` covers the normal unit suite. Set `AME_TEST_GAME_DIR` to the installed `Game` directory
(with `AME_TEST_CELESTIAL_INDEX`) for the offline Celestial routing test.
