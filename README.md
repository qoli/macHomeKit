# macHomeKit

A native Go host for Home Assistant integrations and independent Python device
adapters on Intel macOS Monterey. Go manages private Python processes and
projects logical Devices into Apple Home. Web controls and HomeKit share the same typed Device Protocol,
observed state, availability and commands. No HAOS, Docker or virtual machine is
required.

The Web console generates controls from the capabilities resolved from device
JSON, including their types, ranges, options and value labels. Undeclared
features are not rendered. Waiting button events, unavailable readings and
approved inferred values are distinct; original source errors remain available
in each card's state details.

Apple Home numeric settings (humidity, temperature, brightness, speed and volume)
wait for three seconds without another write to the same device/capability, then
send only the final value. Every new value restarts the countdown, including the
first write. HomeKit acknowledges scheduling immediately; dispatch/acceptance and
failure logs report the later backend result. Deferred failures also appear in
HomeKit status `command_errors`. Switches, modes, button actions and the Web
command API remain immediate. Only source observations update displayed state;
stopping HomeKit publication cancels pending writes.

Supported profiles include `air_purifier.v1` (Python), `fan.v1`, `climate.v1`, `switch.v1`, `television.v1`
and composed `accessory.v1` services for lights, outlets, sensors and buttons.
Climate devices can explicitly enable `dehumidifier` to retain the thermostat
and add a native dehumidifier control, with observed humidity and a target humidity
when supported. Both controls select mutually exclusive modes of the same device.
The worker loads Xiaomi Home and LG webOS with their required dependencies and
scoped discovery. This does not implement Supervisor/add-ons or general HACS
compatibility.

Independent adapters can use device SDKs or signed native helpers. Reviewed
examples include the [Windows PC WOL/SSH adapter](env/adapters/pc-power/adapter.py)
and the [H smart H-Cat cloud adapter](env/adapters/hsmart-cloud/README.md).

Coding agents can add device SDKs and scripts through the
[Python adapter workflow](docs/python-adapters.md). Each adapter revision has
its own venv and each device has its own worker; HA retains its existing runtime.

## Household environment

Keep each household's device definitions, custom Python adapters and notes
together under [`env/`](env/README.md):

```text
env/
  devices/     # Per-device definitions, grouped by provider
  adapters/    # Custom Python packages and dependency declarations
  docs/        # Protocol, development, deployment and acceptance records
```

`env/.gitignore` keeps household content private by default. Directory guides
and explicitly reviewed adapter examples are public. Framework code and
the shared SDK remain under `internal/`; general documentation stays in `docs/`.

## Device sources

Maintain one JSON object per physical device under `env/devices/<provider>/`.
See [Device sources](env/devices/README.md) for the format and publication rules.
The CLI assembles the complete directory in memory; the target App persists the
active generated `devices.json` in its data directory. There is no maintained
combined definition in this repository or in the signed App bundle.

```sh
# Set homekit_server to the running installation's address.
go run ./cmd/macHomeKit devices validate --dir ./env/devices --server "$homekit_server"
go run ./cmd/macHomeKit devices apply --dir ./env/devices --server "$homekit_server"
```

Validate resolves actual HA registry identities, capabilities and registered
actions and previews added/modified/removed devices without writes or device
actions. Apply saves and activates the validated definition while preserving
private HomeKit identities. Applying the same logical collection, including a
change only to device ordering, does not restart publication. JSON binds typed
sources; it cannot inject arbitrary HA actions, Python or HAP characteristics.

A directory is the entire desired collection. Review removals before applying.
The assembler reads all JSON files recursively, including files ignored by Git.
`env/.gitignore` keeps actual installation bindings private by default and
supports explicit exceptions for reviewed sources. Device and adapter notes
belong under `env/docs/`; reports, inventory exports and candidates can go under
the ignored `env/reports/`, outside the device source collection.
An empty or missing source directory fails explicitly. `--file PATH` remains an
explicit collection-import option.

## Build and install

Pinned runtime: Go 1.26, Python 3.14.10, HA Core 2026.12.0, Xiaomi Home v0.5.0,
and `aiowebostv==2.0.1`.

```sh
zsh scripts/package.sh
```

This creates `.build/macHomeKit.app` with an x86_64 Go core and Cocoa menu bar
process. Go and Xcode Command Line Tools are required. Copy the App to
`~/Applications/macHomeKit.app` on the target Mac, then run:

```sh
"$HOME/Applications/macHomeKit.app/Contents/MacOS/macHomeKit" setup
zsh scripts/install-user.sh
```

Setup verifies pinned downloads and creates a private runtime/venv. Missing
Intel cryptography wheels are built with private Rust/OpenSSL tools. It does not
change system Python, Homebrew or global Rust. New installations receive an
explicitly empty active definition; deploy device sources through validate/apply.
Original Xiaomi authorization, risk disclosure and consent remain part of its HA
configuration flow. Agents use `/api/flow.*`, `/api/options.*` and `/api/entries`;
options flows update an existing integration's device list using its saved
authorization. The Web page contains device controls and HomeKit pairing information.

Xiaomi Home has its own license and restrictions; dependency installation does
not grant broader redistribution or usage rights. Review the pinned
[upstream license](https://github.com/XiaoMi/ha_xiaomi_home/blob/v0.5.0/LICENSE.md)
before distributing a product using it.

## Runtime data and network

The App owns `~/Library/Application Support/macHomeKit/`:

- `devices.json`: generated active deployment snapshot.
- `runtime/`, `venv/`: private Python and HA packages.
- `python-adapters/`: installed script/SDK revisions and isolated dependencies.
- `adapter-config/`, `adapter-logs/`: private script configuration and diagnostics.
- `device-contracts/`: approved resolution metadata, without live readings.
- `ha/`: integration configuration, registries and credentials.
- `bridge.json`, `homekit/`: persistent bridge identity and pairings.
- `homekit-accessories/<sha256(device-id)>/`: independent TV identity and pairings.
- `ha/webostv.json`: authorized webOS transport profiles; never put keys in sources.
- `backups/` and logs: private installation records.

Keep directories/files 0700/0600. Preserve HA authorization, AIDs/IIDs, serials,
PINs, keypairs and removed allocations across updates. Televisions use accessory
mode with independent stores and explicit ports; ordinary devices use the bridge.
No validation, startup or command acknowledgement fabricates an observation.
Explicitly user-approved device inferences are marked `inferred` and shown as
such in Web controls; they remain separate from fresh physical observations.
The optional webOS TV feature `power_off_when_unreachable` infers only power off
after an actual network connection failure. It retains the error and probe time;
TLS, authorization and HA runtime failures remain unavailable. This policy also
treats a TV network outage as off and must be explicitly chosen per device.
Optional `hdmi_arc_off_with_tv` also infers ARC inactive while the TV is off,
using observed TV power or the separately approved unreachable-power policy.
When the TV is on, ARC always uses its actual sound-output observation.

Web administration listens on `0.0.0.0:18124`; private HA HTTP stays on
`127.0.0.1:18123`. Port 8123 proxies only Xiaomi OAuth webhooks. Host/origin checks,
loopback trusted proxy configuration and OAuth log masking remain enabled.
Administration assumes a trusted LAN and has no user-account authentication.

Stop the user LaunchAgent with SIGTERM and wait for `not running` before updating
the App, then kickstart it. Do not replace a running executable or persistent
pairing state. The menu bar controls service lifecycle; quitting the menu App
leaves the service running. Installation-specific connection details, deployment
history and real Apple Home acceptance live locally under `env/docs/`.

## Verification

```sh
go test -race ./internal/... ./cmd/macHomeKit
go vet ./...
node --test internal/web/console.test.mjs
python3.14 -m unittest discover -s internal/runtime -p '*_test.py'
python3 -m unittest discover -s tools -p '*_test.py'
python3.14 -m unittest discover -s internal/adapters -p '*_test.py'
python3.14 -m unittest discover -s env/adapters/pc-power -p '*_test.py'
zsh scripts/package.sh
```

Tests cover source assembly, stable identities, per-capability failures,
non-optimistic commands, HAP publication, configuration lifecycle and worker
logging. Run each private adapter's tests when changing it, using its instructions
under `env/docs/` or its package README. Physical Apple Home acceptance is
separate from automated checks.

## License

Original macHomeKit code is licensed under the [MIT License](LICENSE).
Third-party dependencies retain their own licenses and restrictions, including
the Xiaomi Home integration described above.
