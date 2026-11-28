# GoKVM — Project plan

A software-defined KVM switch for macOS, without Logitech Flow, network-based input streaming or additional hardware.

## 1. Architecture

```mermaid
flowchart TD
    A[Global keyboard shortcut] --> B[GoKVM switching orchestrator]
    B --> C[DDC/CI display control]
    B --> D[HID++ mouse control]
    B --> E[HID++ keyboard control]
    C --> F[Dell S3422DW]
    D --> G[MX Master 3]
    E --> H[ERGO K860]
```

Native hardware connections; no input streaming. GoKVM is the working project name.

Current setup: Dell S3422DW, MacBook Air (HDMI 1, input 17), Mac Mini (HDMI 2, input 18), Logitech MX Master 3 mouse, and Logitech ERGO K860 keyboard. Display switching via `m1ddc` has been validated. Logitech Flow is disabled due to accidental switching and lag. Peripheral transports and host-channel mappings remain to be verified.

## 2. Technology stack

| Component | Technology |
|---|---|
| Core application | Go |
| Display switching | DDC/CI, initially via m1ddc |
| Peripheral switching | Logitech HID++ 2.0 |
| Hardware communication | IOKit / HIDAPI |
| Configuration | YAML |
| Logging | Go slog |
| Global shortcuts | macOS native APIs |
| Menu bar application | Optional |
| Distribution | Homebrew |

## 3. Hardware protocol

Candidate HID++ 2.0 parameters to validate against the actual devices and transport:

| Parameter | Value |
|---|---|
| Logitech Vendor ID | `0x046D` |
| HID++ Usage Page | `0xFF43` |
| ChangeHost feature | `0x1814` |
| setCurrentHost function | `0x01` |
| Long report ID | `0x11` |
| Long report length | 20 bytes |

Dynamically discover feature indices rather than hardcoding them, because they can differ between devices and firmware versions. Verify report format and transport support on macOS before implementing switching.

## 4. Proposed project structure

```text
gokvm/
├── cmd/
│   └── gokvm/
│       └── main.go
├── internal/
│   ├── config/
│   ├── display/
│   ├── hidpp/
│   ├── keyboard/
│   ├── mouse/
│   ├── hotkey/
│   └── orchestrator/
├── configs/
│   └── config.example.yaml
├── scripts/
├── go.mod
├── Makefile
├── LICENSE
└── README.md
```

A modular architecture should allow support for other manufacturers and operating systems in the future.

## 5. Proposed CLI

```bash
gokvm discover
gokvm status
gokvm switch macbook
gokvm switch macmini
gokvm toggle
gokvm daemon
```

## 6. Development roadmap

- [x] Validate DDC/CI display switching
- [x] Discover Logitech HID interfaces
- [x] Implement HID++ protocol
- [x] Test mouse switching
- [x] Test keyboard switching
- [x] Implement switching orchestrator
- [x] Implement failure recovery
- [ ] Register global keyboard shortcut
- [ ] Build native menu bar application
- [ ] Package for Homebrew (skipped for personal use)

## 7. Design principles

- No cloud services.
- No telemetry.
- No network dependency.
- No simulated mouse or keyboard movement.
- No Logitech Options+ dependency.
- No root privileges for normal operation.
- Minimal CPU and memory footprint.
- Explicit switching only.

## 8. Prior art and feasibility

- [m1ddc](https://github.com/waydabber/m1ddc) — current display-control proof of concept.
- [LogiGate](https://github.com/ashumeet/logi-gate) — candidate Go implementation to investigate.
- [InputSwitch](https://github.com/helsky-labs/InputSwitch) — prior art for combined monitor and peripheral switching.

The main technical uncertainty is direct HID++ communication with the actual Logitech peripherals on macOS. Validate this before investing in the rest of the application. The protocol and reference implementations have now been reviewed for the design below; compatibility with this desk setup has not been independently tested.

## 9. Detailed technical design

Design date: 19 November 2026. Everything below describes the proposed implementation, not working GoKVM functionality. The earlier sections retain the original project outline; the decisions and qualifications below refine it.

### 9.1 What the software actually switches

GoKVM will send control commands to three independent devices:

1. The monitor receives a DDC/CI command selecting the destination computer's video input.
2. The mouse receives a Logitech HID++ command selecting an already paired Easy-Switch host slot.
3. The keyboard receives the equivalent command for its own host slot.

The existing video cables continue carrying video. Bluetooth or a Logitech receiver continues carrying normal keyboard and mouse input. GoKVM does not capture, encode, relay, or inject that input. It only asks the hardware to change its active connection.

Both computers must already be connected to the monitor and paired with both peripherals. Pairing remains a manual setup task. A channel is a slot on one particular peripheral: mouse channel 2 and keyboard channel 2 do not necessarily refer to the same computer.

The expected result is one explicit action that moves all three devices. There is no shared transaction protocol across them, so genuinely simultaneous or atomic switching is impossible. The design must report what it knows and remain recoverable after a partial switch.

### 9.2 Deployment on both Macs

Install GoKVM on both the MacBook Air and Mac Mini. Each installation has a local configuration identifying its own computer and describing the destination inputs and channels.

When switching from MacBook to Mini, the MacBook controls the devices while it still owns their connections. After the handoff, the Mini's GoKVM instance can initiate the reverse operation. Neither instance sends commands to the other computer.

```mermaid
flowchart LR
    subgraph A[MacBook Air]
        AC[CLI / shortcut / optional menu]
        AO[Local GoKVM controller]
        AC --> AO
    end
    subgraph B[Mac Mini]
        BC[CLI / shortcut / optional menu]
        BO[Local GoKVM controller]
        BC --> BO
    end
    AO -->|DDC/CI over local video connection| D[Dell monitor]
    BO -->|DDC/CI over local video connection| D
    AO -->|HID++ while locally connected| P[Mouse and keyboard]
    BO -->|HID++ while locally connected| P
```

**Critical feasibility condition:** DDC switching must work from each Mac over its actual cable and adapter path. The earlier conversation established a display proof of concept, but does not supply a recorded two-direction test. If only one Mac can control the monitor, this local-only architecture cannot meet the full requirement with the current wiring. We would need a compatible connection path or an explicit change in scope.

There is no reliable way for one Mac to pull a peripheral back once it is connected only to the other Mac. Similarly, without communication between computers, GoKVM cannot prove that the destination is awake, logged in, or ready before switching. Initial operation assumes both Macs are awake and available.

### 9.3 Components and responsibility boundaries

| Component | Responsibility | Boundary |
|---|---|---|
| CLI | Parse commands, load configuration, show results | Does not construct HID reports |
| Configuration | Validate hosts, selectors, channels, paths and timeouts | Does not infer pairing from channel numbers |
| Discovery | Enumerate displays and Logitech control interfaces | Never changes host during a discovery command |
| Display adapter | List/select monitor and request input changes through `m1ddc` | Does not control peripherals |
| HID transport | Open control endpoints, send/receive reports, detect removal | Does not decide the target host |
| HID++ client | Resolve features, query host information, request a channel | Does not depend on CLI or menu UI |
| Orchestrator | Preflight, serialize switching, collect evidence and handle failure | Sole owner of switching policy |
| Local service | Own hardware handles and accept local commands | No TCP listener or remote API |
| macOS integration | Shortcut, login startup, sleep/wake notifications; later a menu | Thin native layer around the Go core |

Use one generic peripheral implementation with mouse/keyboard roles. Separate mouse and keyboard protocol packages from the original outline are unnecessary unless device behavior later demands them.

Go provides configuration, orchestration, logging and the CLI. A small native layer, through cgo, provides access to macOS HID and shortcut facilities. Prefer a thin direct IOKit (`IOHIDManager`/`IOHIDDevice`) backend behind a transport interface: it links only Apple's built-in `IOKit` and `CoreFoundation` frameworks (avoiding external C library packaging for Homebrew), avoids Bluetooth HID++ report-length quirks in wrapper libraries, and directly exposes macOS device properties (`kIOHIDTransportKey`, `kIOHIDUniqueIDKey`, `kIOHIDSerialNumberKey`) and native arrival/removal callbacks. Keep HIDAPI's macOS backend as a reference implementation (or fallback if the hardware probe reveals a need) rather than maintaining two production backends prematurely. [HIDAPI source](https://github.com/libusb/hidapi/blob/master/mac/hid.c).

Builds using this layer will require cgo and Apple's command-line development tools. The first supported target is Apple Silicon macOS. Minimum macOS version and supported hardware combinations will be declared after testing.

### 9.4 Display control

Keep `m1ddc` as an external dependency for the first version. Reimplementing DDC transport is outside the initial scope. Its documented CLI supports display enumeration, persistent identifiers, and input selection; the upstream project targets Apple Silicon and supported display connection paths. Note that the built-in HDMI port on original M1 Mac Minis has a known DDC/CI limitation (often requiring a USB-C-to-HDMI adapter), which makes Stage 2 bidirectional testing over the actual cables essential. [m1ddc documentation](https://github.com/waydabber/m1ddc).

The adapter will:

- Resolve a configured absolute executable path once, rather than depend on a login shell's environment.
- Select a specific discovered monitor identifier. Never silently fall back to the first display.
- Invoke the executable directly with an argument list and a deadline, without a shell.
- Capture bounded output, exit status and duration, and preserve useful diagnostic errors.
- Distinguish a command that exited successfully from a monitor input change that was independently observed.

Example command shapes, using an identifier discovered on the particular Mac:

```sh
m1ddc display list detailed
m1ddc display <monitor-id> set input 17
m1ddc display <monitor-id> set input 18
```

The current plan maps MacBook to 17 and Mini to 18. These are desk configuration values, not universal constants. Display identifiers can differ between Macs and connection paths, so each installation stores its own selector.

Input readback is a separate capability to investigate for the installed tool and monitor. We will not assume `get input` works merely because input writes work. After switching, the source's DDC path may disappear or become unresponsive; a failed post-switch read does not by itself establish that the write failed.

### 9.5 Peripheral discovery and identity

Discovery first enumerates Logitech HID interfaces and records vendor/product IDs, transport, usage page/usage, available serial or unit identity, endpoint path, and report sizes. Start with the vendor control collection used by existing Bluetooth implementations (`0xFF43`, often usage `0x0202`), but do not treat that collection as universal across Bluetooth and receivers. [InputSwitch implementation](https://github.com/helsky-labs/InputSwitch/blob/main/Sources/main.swift).

The implementation must handle these distinctions explicitly:

| Connection | Discovery concern |
|---|---|
| Direct Bluetooth | Find the vendor control endpoint of the connected peripheral; a normal mouse/keyboard endpoint alone is insufficient |
| Unifying receiver | Identify the receiver transport and discover the intended peripheral's receiver slot |
| Other receiver variants | Unsupported until separately validated; do not assume protocol or pairing compatibility |

An HID receiver slot, a HID++ device address and an Easy-Switch host channel are different identifiers. Never substitute one for another.

A configured device selector should use the strongest available stable identity. Product ID alone is insufficient when two identical devices are present. Endpoint paths are connection-specific discovery results, not permanent identities. If serial/unit identity is unavailable, require an unambiguous combination of properties or an explicit setup selection. Fail on ambiguity rather than switch every Logitech device found.

Open only the control interface in nonexclusive mode where supported; do not seize the ordinary keyboard or mouse connection. Discovery is read-only at the application level: it may send protocol queries, but never pairing, host-change or settings writes.

### 9.6 HID++ protocol client

The client will negotiate or verify HID++ support, resolve ChangeHost through IRoot, and query available host information before allowing a switch. Resolve the feature index for each device session; retain it only while that identity and connection remain valid.

The protocol has short (`0x10`, 7-byte) and long (`0x11`, 20-byte) reports. IRoot has feature index zero and resolves feature IDs to device-specific indices. Replies carry a software ID for correlation. These are documented protocol properties; the actual supported framing must follow the endpoint's report descriptor. [Logitech HID++ overview](https://github.com/Logitech/cpg-docs/blob/master/hidpp20/README.rst).

Conceptual long report layout:

```text
byte 0       report ID
byte 1       transport-specific device address
byte 2       dynamically resolved feature index
byte 3       (function number << 4) | software ID
bytes 4..19  parameters and padding
```

ChangeHost is feature `0x1814`; existing implementations use function number 1 for `setCurrentHost` with a zero-based destination slot. Thus function number `0x01` in the original table does not mean sending literal byte `0x01` in the combined function/software-ID field. Configuration exposes channels 1–3 and the protocol layer converts them to slots 0–2. [mxswitch protocol implementation](https://github.com/marcocosta97/mxswitch).

The transport adapter normalizes report IDs and lengths consistently with the chosen library. We will verify that boundary against actual traffic before sending a host-change command; a raw example copied from another transport is not sufficient.

Protocol behavior:

- Start receiving replies before sending a query. Match device, feature, function and software ID.
- Validate lengths and parse protocol errors; ignore unrelated notifications.
- Allow one outstanding request per endpoint initially. Shared receiver traffic is serialized.
- Use bounded query deadlines and limited retries for read-only operations. Wireless peripherals (especially a mouse when switching is triggered from the keyboard) may be in deep sleep; verify during the hardware probe whether read-only HID++ queries wake sleeping devices and tune a bounded retry/wake window so sleeping peripherals do not cause spurious preflight failures.
- Treat feature absence, unsupported reports, denied access and a sleeping/unresponsive device as different errors.
- Never use a guessed feature index after discovery fails.
- Do not treat a successful write as proof that the destination received the device.

Host switching may disconnect the control endpoint before a reply arrives. Record a successful submission and subsequent disappearance as evidence consistent with a handoff, not confirmed arrival. A disconnect before a successful write remains ambiguous. Never blindly repeat a host-change write after losing the endpoint.

### 9.7 Switching sequence

Default order: **preflight all three devices, submit the display change, switch the mouse, then switch the keyboard**. Moving the keyboard last preserves the user's command input for as long as possible. Selecting the display first avoids deliberately moving both input devices after a known display-command failure. This order is a starting policy to validate on the desk, not an atomicity guarantee.

```mermaid
sequenceDiagram
    actor User
    participant G as Source GoKVM
    participant D as Display adapter
    participant M as Mouse HID++
    participant K as Keyboard HID++
    User->>G: Switch to target
    G->>G: Lock, validate config, wait for shortcut release
    G->>D: Resolve monitor and control path
    G->>M: Open, resolve feature, validate slot
    G->>K: Open, resolve feature, validate slot
    Note over G,K: Stop before writes if preflight fails
    G->>D: Select target video input
    D-->>G: Command result
    G->>M: Request target host slot
    M-->>G: Reply or connection loss
    G->>K: Request target host slot
    K-->>G: Reply or connection loss
    G->>G: Persist per-component result, release lock
```

Detailed policy:

1. Resolve the named target and acquire exclusive ownership of switching on this Mac. Reject overlapping requests rather than queue stale toggles.
2. For a shortcut trigger, wait for the triggering chord to be released before any handoff; suppress key repeat. If release cannot be established within a bounded interval, cancel. This reduces the chance of leaving modifiers held on the source.
3. Resolve the monitor and both required peripherals, open control endpoints, discover features, and validate configured slots against available host information (applying the bounded wake/retry window for sleeping peripherals). This can establish local readiness, not destination readiness or pairing certainty.
4. Persist the intended target and starting observations before the first write.
5. Request the display input. Stop on a known failure. If submission may have occurred but the command times out, stop and report an uncertain display result rather than moving input devices automatically.
6. After successful display-command completion, send the mouse request. Do not wait for destination reconnection, which the source cannot observe. Allow only the bounded local response/removal observation window established in hardware tests.
7. If the mouse command is known to have failed, stop and leave the keyboard on the source. If the mouse submission succeeded but arrival cannot be confirmed, proceed to the keyboard and record the uncertainty. An ambiguous write error stops the sequence.
8. Request the keyboard's slot, collect local evidence and finalize the result. The process continues even if its terminal is no longer visible.

Begin with sequential operations so failure behavior is understandable. Do not parallelize hardware writes to save a few milliseconds until measurements demonstrate a useful gain and equivalent recovery behavior.

### 9.8 Failure handling and recovery

There is no automatic rollback guarantee. Once a peripheral leaves the source, that source may no longer be able to address it. GoKVM will not claim to undo such a switch or repeatedly toggle devices trying to repair an uncertain state.

| Failure point | Default behavior | Recovery |
|---|---|---|
| Missing device, ambiguous identity, invalid config or access denied | Stop during preflight; no switching writes | Correct setup and retry |
| Display command known to fail | Leave peripherals on source | Retry display control or use monitor buttons |
| Display command result uncertain | Stop and report uncertainty | Inspect monitor; select input manually if needed |
| Display moved, mouse write fails | Stop before keyboard write | Use monitor controls and physical Easy-Switch buttons |
| Mouse submitted, keyboard write fails | Record partial handoff | Switch keyboard physically, or restore mouse/display manually |
| Process crashes after a write | On restart show interrupted operation; do not replay | Inspect physical state, then issue a named switch |
| Destination asleep or unavailable | Report only locally observed evidence | Wake destination or manually return to source |

Physical monitor controls and peripheral Easy-Switch buttons remain the recovery path. The MacBook's built-in input is useful when accessible, but cannot be assumed to help with every desk layout. Because the display switches first, terminal output on the source Mac is no longer visible if a subsequent mouse or keyboard write fails; provide an optional subtle audio cue (e.g., macOS system alert sound) or local notification on partial/failed switches so the user knows immediately that manual recovery is needed.

Store each component's result separately: `not_attempted`, `submitted`, `acknowledged`, `failed`, or `uncertain`, plus any observed readback or disconnect. An acknowledgment confirms only what that protocol response establishes. The overall result is completed submission, partial, failed, or uncertain; it never invents destination confirmation.

### 9.9 Local state, status and toggle semantics

Maintain three distinct concepts:

- **Observed:** current local connections and any successful hardware query, with timestamps.
- **Requested:** the target of the most recent operation.
- **Outcome:** the evidence and error for each component of that operation.

Persist operation records with an atomic file replacement. Treat them as history, not authoritative global state. The second Mac does not receive the first Mac's history, and physical button presses can change everything independently.

For the initial two-computer setup, `toggle` means switch away from the configured local host to the other host, after checking that both required peripherals are locally reachable and, where readable, on the expected local slots. This avoids choosing a destination from stale last-operation state. If observations contradict the configuration, report a mixed/unknown state and require a named target or manual repair. More than two hosts requires named targets.

Targeting `local_host` explicitly (e.g., `gokvm switch macbook` while on the MacBook) should reject peripheral handoff (or treat it as a no-op), while allowing scoped display switching (`--only display`) so the user can pull the monitor input back to the local Mac if it was changed manually.

`status` reports local observations and the last operation. It must not label the whole desk “on Mac Mini” solely because a previous command targeted the Mini. On the destination, peripheral reconnection notifications can update local observations but must never trigger an automatic switch or bounce the devices back.

### 9.10 Configuration model

Proposed example only; selectors and channel mappings must be filled from discovery and physical pairing checks. This is not a runnable configuration yet.

```yaml
version: 1
local_host: macbook                 # macmini on the other installation

display:
  backend: m1ddc
  executable: /opt/homebrew/bin/m1ddc
  selector: null                    # this Mac's discovered monitor identifier

devices:
  mouse:
    selector: null                  # discovered identity, not just model name
  keyboard:
    selector: null

hosts:
  macbook:
    display_input: 17
    channels:
      mouse: null                  # verified Easy-Switch number, 1..3
      keyboard: null
  macmini:
    display_input: 18
    channels:
      mouse: null
      keyboard: null

switching:
  order: [display, mouse, keyboard] # fixed policy in the first version
  require_all_devices: true

hotkey:
  enabled: false                   # enable after CLI handoff is validated
  shortcut: null
```

Reject unknown keys, missing selectors, duplicate ambiguous matches, invalid host names, out-of-range channels, and mappings that put both computers on the same slot of one device. Required fields left as `null` prevent switching. The configuration records each peripheral's mapping independently.

Proposed user paths:

- Configuration: `~/Library/Application Support/GoKVM/config.yaml`.
- Last operation/state: `~/Library/Application Support/GoKVM/state.json`.
- Logs: `~/Library/Logs/GoKVM/`, bounded and rotated.
- Service socket and lock: a private per-user runtime directory, with short enough paths for macOS Unix sockets.

### 9.11 CLI, service and shortcuts

Keep the original commands, with explicit behavior:

| Command | Behavior |
|---|---|
| `gokvm discover` | Enumerate and query local capabilities; no host-change writes (`--config-snippet` emits copy-pasteable YAML selectors) |
| `gokvm status` | Show local observations and last outcome |
| `gokvm switch macmini` | Switch required components to a named target (`--only display,mouse,keyboard` scopes the switch for experiments or partial-switch recovery) |
| `gokvm switch macmini --dry-run` | Show resolved plan and preflight results without switching writes |
| `gokvm toggle` | Apply the two-host rule described above |
| `gokvm daemon` | Run the local user service in the foreground |

Provide structured JSON output as well as readable text. Return distinct nonzero exit codes for invalid configuration, failed preflight, busy service, partial operation and uncertain outcome. The exact numbers form part of the CLI contract when implemented.

Start with a one-shot CLI. When the service is added, it becomes the single owner of HID handles; CLI and optional menu send local requests through a Unix-domain socket. Both service startup and standalone CLI acquire the same operating-system lock, so they cannot race. A held service lock with an unreachable socket is an error, not permission to bypass the service.

Use a user-owned directory accessible only to that user and validate local peer identity where available. Accept a small, versioned command schema, never arbitrary shell commands. No network transport is needed.

For shortcuts, use a native macOS shortcut registration API rather than continuously watching pointer movement. Evaluate `RegisterEventHotKey` during the native integration spike; verify registration, conflicts, key-release handling and supported macOS versions. Triggering on `kEventHotKeyReleased` naturally ignores key repeat, and polling `CGEventSourceFlagsState(kCGEventSourceStateHIDSystemState)` with a short bounded timeout (e.g., ~500 ms) lets modifier keys finish releasing without requiring an event tap or Accessibility permission. An event-tap implementation is a fallback only if needed and tested. Keep the native event loop on the thread required by that API, and forward short events to the Go orchestrator.

Run automatically through a per-user LaunchAgent after login. The service is not a system root daemon. Availability at the login screen, in FileVault preboot, or outside the user's graphical session is outside the initial scope. Sleep/wake notifications invalidate stale device handles and trigger bounded rediscovery, never a switch.

### 9.12 Permissions and packaging

“No root privileges for normal operation” remains a requirement to demonstrate. It is not established by choosing IOKit or HIDAPI. LogiGate's current README describes an elevated HID helper, so that project cannot serve as proof of rootless operation. [LogiGate architecture](https://github.com/ashumeet/logi-gate).

Probe discovery, opening, queries and switching as the ordinary logged-in user. Record exact macOS errors and any Input Monitoring permission required by the chosen control interface. Shortcut permissions depend on the native API selected. Request only permissions shown to be necessary; direct HID access does not automatically imply the same permission requirements as Bluetooth management APIs.

InputSwitch demonstrates local Bluetooth HID++ control, but its full workflow uses SSH for DDC routing. It is useful prior art, not a drop-in implementation of our network-free design. [InputSwitch documentation](https://github.com/helsky-labs/InputSwitch).

During development, establish a consistent executable or app identity so permissions can be tested reproducibly. For distribution, plan stable signing and, for an app bundle, notarization; verify permission behavior after upgrades. Do not promise that ad-hoc development builds will retain grants.

Package the Go binary and required native library linkage deliberately. Keep `m1ddc` as an explicit dependency. Review licenses before reusing source or bundling libraries; selecting the GoKVM license is a separate project decision. A Homebrew formula and optional native menu bundle follow successful hardware validation.

### 9.13 Logging and performance

Use structured `slog` events with operation ID, component, target, phase, duration, evidence and error. Default logs omit raw HID reports and stable device identifiers; opt-in diagnostics can include sanitized protocol traces. Never record keystrokes or pointer movement.

The service should sleep on notifications when idle. Use device arrival/removal and sleep/wake events instead of continuous scanning; perform bounded rediscovery when requested or after relevant changes. Cache feature indices only for valid open sessions, avoiding assumptions across firmware changes or reconnection.

Measure separately:

- Shortcut/request-to-first-command latency.
- Display command duration and time until a usable image appears.
- Mouse and keyboard command duration and time until usable input arrives.
- Partial failures, uncertain outcomes, and manual recoveries.
- Idle CPU, resident memory, wake behavior and log growth.

Initial query/write deadlines and any settling intervals are tuning parameters to establish in the probe. Do not claim a subsecond end-to-end switch based only on HID command speed; monitor resynchronization and wireless reconnection may dominate.

### 9.14 Validation gates before full implementation

| Stage | Work | Evidence required to proceed | Status |
|---|---|---|---|
| 1. Record the desk | Confirm peripheral transports, OS versions, cables/adapters, channel maps and `m1ddc` version | Complete per-Mac inventory | Mac Mini recorded; Air pending |
| 2. Display feasibility | Select the intended input from each Mac using its actual connection | Visible A→B and B→A switching, with command results recorded | Verified |
| 3. Read-only HID probe | Enumerate/open as normal user; query protocol, ChangeHost and host information | Correct devices resolved without guessing indices or using root | Verified (Input Monitoring required, no root) |
| 4. Mouse experiment | Switch the mouse alone, then manually restore it and test the reverse direction | Verified destination input and documented disconnect/reply behavior | Verified Mini→Air (`71 ms`, disconnect after write) |
| 5. Keyboard experiment | Switch keyboard alone after releasing keys; test both directions | Verified destination input, no stuck modifiers, recovery demonstrated | Verified Mini→Air (`29 ms`, ACK reply) |
| 6. CLI orchestration | Combine validated adapters with preflight and result recording | Repeated complete handoffs plus useful partial-failure reporting | Implemented; ready for A⇄B handoff testing |
| 7. Service and shortcut | Add local IPC, single-owner locking, key-release handling and LaunchAgent | One action per press; clean restart and sleep/wake recovery | Pending |
| 8. Distribution | Add optional menu, signing and Homebrew packaging | Clean installation and permissions verified on both Macs | Deferred (personal use) |

**Recorded Mac Mini hardware findings (2026-11-28):**

- Host: `Macmini9,1` (Apple M1), macOS `27.2.1` (`26B131`), `m1ddc 1.3.3` (`/opt/homebrew/bin/m1ddc`).
- Display: `DELL S3422DW` (`93224440-F36A-4FA7-B24B-84CA3174FBAE`, serial `BQ80T63`), `get input` returns `4626` (`0x1212`, low byte `18`).
- Mouse: `MX Master 3 Mac` (`VID=0x046d PID=0xb023`, BLE, serial `F7B70B9AC5E36C9B`), HID++ 4.5, `ChangeHost` index `0x0a` (v1), channel 1 = Mini, channel 2 = Air. `setCurrentHost` disconnects the BLE endpoint immediately (~71 ms).
- Keyboard: `ERGO K860` (`VID=0x046d PID=0xb359`, BLE, serial `60BE98955D1721CD`), HID++ 4.5, `ChangeHost` index `0x08` (v1), channel 1 = Mini, channel 2 = Air. `setCurrentHost` returns a HID++ ACK (~29 ms) before disconnecting.
- Permissions: Rootless execution works via direct IOKit (`IOHIDManager`/`IOHIDDevice`) once **Input Monitoring** is granted to the running terminal/editor app.

If stage 2 or 3 fails, pause the application build and document the exact incompatibility. Revisit transport or wiring within the agreed requirements before investing in the menu, daemon or packaging.

Protocol tests should cover framing, channel conversion, reply correlation, error replies and malformed reports. Orchestrator tests should cover zero writes on preflight failure, stopping on known failures, ambiguous submission, concurrent requests and interrupted operations. Use fake adapters for these tests; they cannot replace physical switching tests.

For hardware acceptance, propose 20 handoffs in each direction with both Macs awake, recording all three components and distinguishing measured arrival from successful submission. Any unexplained failure should be understood before calling the setup supported. Also exercise a disconnected peripheral, unavailable DDC path, denied permission, rapid repeated shortcuts, manual channel changes, process restart and sleep/wake. Latency and resource targets should be set from these measurements.

### 9.15 Scope of the first useful release

The first release supports this one monitor and two confirmed peripherals on two Macs, using verified transports and fixed named targets. It includes discovery, status, dry-run, explicit switching, bounded errors and a documented manual recovery path. The next increment adds the shortcut and login service.

Automatic edge switching, network input sharing, audio routing, pairing automation, remote wake/unlock, Windows/Linux support, and a generalized multi-monitor topology engine are outside this release. A native menu and Homebrew packaging remain later milestones.

The immediate development deliverable, after this design is reviewed, is therefore a small hardware discovery/protocol probe—not the complete application. Its purpose is to settle compatibility and permissions before the rest of the architecture becomes implementation work.
