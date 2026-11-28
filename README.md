# GoKVM

A local-only, software-defined KVM switch for macOS without Logitech Flow, network input streaming, or additional hardware.

See [PLAN.md](PLAN.md) for the full architecture, hardware protocol notes, and validation roadmap.

## Build & Test

Requires Go and Xcode Command Line Tools (`cgo` + `IOKit`/`CoreFoundation`), plus `m1ddc` (`brew install m1ddc`).

```sh
make build
make test
```

## Setup on Each Mac

1. Grant **Input Monitoring** permission (`System Settings → Privacy & Security → Input Monitoring`) to the terminal/app running `gokvm` (no `sudo` required).
2. Run discovery to get this Mac's display UUID and peripheral serials:
   ```sh
   ./bin/gokvm discover
   ./bin/gokvm discover --config-snippet
   ```
3. Create `~/Library/Application Support/GoKVM/config.yaml` (see `configs/config.example.yaml`), setting `local_host`, `display.selector`, `devices.*.selector`, and `hosts.*.channels`.

## Usage

```sh
./bin/gokvm discover [--json] [--config-snippet]
./bin/gokvm status [--json]
./bin/gokvm switch <target-host> [--only display,mouse,keyboard] [--dry-run] [-v] [--json]
./bin/gokvm toggle [--dry-run] [-v] [--json]
```
