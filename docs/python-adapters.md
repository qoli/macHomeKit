# Python device adapters

An adapter is a Python script that reads and controls physical equipment. It is
not a Python installation or a simulated device. The Go host maps its typed
capabilities into the same Device Protocol used by HA, Web and HomeKit.

The App supplies a CPython distribution and a small SDK/JSON-lines host. Each
installed adapter revision has a private venv. Instances of that revision share
the environment and run in separate processes, one per logical physical device.
HA keeps its existing venv, authorization and worker.

## Author a package

Keep household adapter code and dependencies under `env/adapters/`, device
definitions under `env/devices/`, and protocol/development/deployment notes under
`env/docs/`. See the [household environment](../env/README.md) for organization
and Git publication rules. The SDK and JSON-lines host remain framework code.

```text
env/adapters/example/
  adapter.json
  adapter.py
  requirements.lock
```

```json
{
  "schema_version": 1,
  "id": "example",
  "entrypoint": "adapter.py",
  "requirements": "requirements.lock",
  "files": ["adapter.py", "requirements.lock"]
}
```

`files` is the complete package input. It can include supporting modules and
assets with relative paths. Package files must stay inside that source directory.
Keep physical addresses, credentials, SSH keys, inventories and logs outside it.

Packages that include a native helper may declare an optional `executables`
array. Each entry must also be in `files`. Installation gives only those assets
owner execute permission (0700); all other package files remain 0600. The
declaration and binary contents participate in the pinned revision. Loading an
installed revision checks that its declared helpers remain executable. For a
macOS App, include its signed executable, Info.plist and CodeResources in
`files`; build the complete package before validate/install. Keep helper build
instructions with the adapter's documentation under `env/docs/` or its package
README.

Export an `Adapter` class using the framework-owned `mac_homekit` SDK:

```python
from mac_homekit import Adapter as BaseAdapter
from vendor_sdk import DeviceClient

class Adapter(BaseAdapter):
    @classmethod
    def describe(cls):
        return {
            "manufacturer": "Example",
            "model": "Relay",
            "capabilities": [
                {"id": "relay", "label": "Power", "kind": "boolean", "writable": True}
            ],
        }

    async def start(self, context):
        self.context = context
        self.client = DeviceClient(**context.config)
        await self.client.connect()
        context.observe("relay", await self.client.read_power())
        # Subscribe to actual state notifications, or use context.task() for a
        # polling coroutine with a device-appropriate, explicitly configured rate.

    async def execute(self, capability, value):
        if capability != "relay":
            raise ValueError("unknown capability")
        await self.client.set_power(value)
        # A write acknowledgement is not an observation. Publish a subsequent
        # actual read or notification through context.observe().

    async def stop(self):
        await self.client.close()
```

`describe()` declares the transport capability contract without controlling a
device or needing private configuration. It is executed during installation to
verify imports. The Go compiler chooses supported profile/service mappings from
the per-device definition; Python does not manufacture HA entities or HAP types.

SDK methods:

| Method | Meaning |
| --- | --- |
| `context.observe(id, value, can_write=..., observed_at=...)` | A real read/notification; defaults the receive timestamp and advertised write support. |
| `context.infer(id, value, can_write=..., observed_at=..., reason=...)` | An explicitly approved device inference; publishes `inferred: true`. Retained values keep their original timestamp and can expose the failed-read reason. |
| `context.unavailable(id, reason, can_write=False)` | No current reading. Set `can_write=True` only when a real command path remains usable. |
| `context.event(id, 0/1/2, observed_at=...)` | A new single/double/long button event. Never replay historical events at startup. |
| `context.task(coroutine)` | A supervised background task; an unhandled failure terminates this adapter instance visibly. |

Kinds are `boolean`, `number`, `enum`, `action`, `enum_action`, `event`.
Numbers may declare `unit`, `min`, `max`, `step`; enums require `options`.
Use normalized profile units (°C, %, K). Events are read-only. Action kinds have
no persistent physical state and can explicitly report an available null value.
False and zero are real readings, distinct from unknown/unavailable.
Inference requires an explicit device policy authorized by the user; a normal
command acknowledgement never creates one in Go or HomeKit. A fresh real
observation clears the inference marker. Web labels inferred values so they
remain distinguishable from physical readings.

The framework owns request IDs, IPC version 1, ordered event delivery, command
serialization and shutdown. Diagnostics and adapter `print()` go to stderr; only
framework JSON goes to stdout. Avoid logging private configuration or credentials.

## Install dependencies and code

Pin the full runtime dependency set and artifact SHA-256 hashes in
`requirements.lock`. An empty file is valid for a standard-library-only adapter.
Installation uses pip's `--require-hashes` and then `pip check`; it does not
upgrade system Python or HA packages. Native extensions must support the pinned
Python 3.14.10 / Intel Monterey target and use the installation's private build
environment. Recreate venvs on the target host; do not copy them between Macs.

```sh
# Check manifest, declared files and deterministic revision; no code execution.
macHomeKit adapters validate --dir ./env/adapters/example

# Run locally on the target host (through SSH when operating remotely).
macHomeKit adapters install --dir /path/to/adapter --data /path/to/App-data
```

`install` returns the revision to pin in a device source. It copies declared
files and the current SDK/host into `python-adapters/<adapter>/<revision>/`,
creates that revision's venv, installs dependencies and verifies `describe()`.
An installed revision is immutable: edited code fails integrity verification.
An installation failure is explicit and does not activate a device. Re-running
`install` explicitly can complete an interrupted installation of the same input.

Adding or changing an adapter package needs no Go rebuild. A host/SDK change
does require an App update; installing a package with that SDK produces a new
revision. Existing installed revisions retain their own SDK and venv.

## Bind one physical device

Each file under `env/devices/<provider>/` remains one physical `DeviceDefinition`.
The directory is the complete desired collection, including HA devices.

```json
{
  "id": "desk-relay",
  "name": "Desk relay",
  "profile": "switch.v1",
  "homekit": {"mode": "bridge"},
  "source": {
    "type": "python",
    "adapter": "example",
    "revision": "<SHA-256 returned by install>",
    "device_key": "<stable physical identity checked by the adapter>",
    "config_ref": "desk-relay"
  },
  "bindings": {"power": {"capability": "relay"}}
}
```

Create `<App-data>/adapter-config/desk-relay.json` privately (directory 0700,
file 0600). Its JSON object becomes `context.config`; `device_key` is supplied
separately. It must identify the intended physical equipment. Reusing a name or
reordering files never changes accessory identity.

Python profile bindings use capability names rather than HA registry IDs:

| Profile | Required bindings | Optional/requested bindings |
| --- | --- | --- |
| `switch.v1` | `power` | — |
| `air_purifier.v1` | `power` | Features `speed` (%) and `automatic` (boolean) select the corresponding bindings. |
| `fan.v1` | `power` | `speed`, `oscillation` selected by features; `temperature`, `humidity`, `controls_locked` |
| `climate.v1` | `power`, `mode`, `target_temperature`, `temperature`, `activity` | `humidity`; feature `dehumidifier` requires `humidity` and modes `dry`/`off`, allows activity `drying` and optional `target_humidity` (%) |
| `television.v1` | `power`, `power_off` | Features select volume/mute/relative volume/source/remote/wake bindings, matching existing profile names. |
| `accessory.v1` | No root bindings; at least one service | Supported composed services below. |

When a HomeKit transaction requests both purifier power-on and a target mode,
power runs first, then the requested mode. This prevents a device's power-on
preset from replacing that mode. Each command runs once; only source observations
update the published state.

The climate `dehumidifier` feature adds a native HumidifierDehumidifier service
beside the existing Thermostat. Home can display their controls as separate tiles.
They select modes of one physical device: dehumidifier on selects `dry`, and off
selects `off` only while the observed mode is `dry`. Switching back to heating or
cooling makes the dehumidifier inactive. While drying, the thermostat function is
inactive; the shared protocol retains `dry`/`drying`. Commands never become
observations. Keep one definition and the original IDs for the physical device.

Composed services retain stable IDs/names and use `bindings.<role>.capability`:
`switch`/`outlet`/`light` bind `value` for power; `outlet` also binds a real
boolean `in_use`. Light features bind `brightness`, `hue`/`saturation`, or
`color_temperature`. Sensors, battery, motion, button and selectors bind `value`;
stateless switches bind `single`/`double`/`long` to event capabilities. Battery
retains an explicit low-battery threshold. SDK capability names may be reused
for these derived, typed readings. Existing HA sources retain their original
bindings and implicit HA source format unchanged.

```sh
macHomeKit devices validate --dir ./env/devices --server "$homekit_server"
macHomeKit devices apply --dir ./env/devices --server "$homekit_server"
macHomeKit adapters status --server "$homekit_server"
macHomeKit adapters restart --device desk-relay --server "$homekit_server"
```

Device validation reads installed descriptions and does not launch workers,
install packages or issue commands. Apply saves the approved contract, saves
the definition, activates it and publishes. Runtime connection errors remain
visible per adapter. Starting a failed adapter again requires an explicit
restart; commands are not automatically replayed, sources are not substituted,
and a saved definition is not silently rolled back.

## Lifecycle and status

`device-contracts/<definition-revision>.json` is private generated resolution
metadata. It contains source identities and capabilities, never live readings.
Publication can load this approved contract before HA or Python connects. Each
source's fresh observations determine availability. Legacy HA-only installations
generate their first contract from the existing live validation path.

Stopping/restarting HA invalidates HA readings only. A fresh, unchanged HA
contract refreshes the shared controller without restarting HomeKit publication.
A changed capability contract requires explicit validate/apply. Definition
schema version, Device Protocol version and Python IPC version are separate
contracts, currently all version 1.

HA refresh keeps an already approved fan speed step when Xiaomi briefly omits
`percentage_step` after ready. This is retained configuration metadata; missing
live speed readings remain unavailable and are never supplied from that metadata.
An explicit unchanged apply can refresh fresh source observations without
rewriting the definition or restarting publication.

`GET /api/status` includes `adapters`; `GET /api/v1/adapters` lists device ID,
adapter/revision, device key, PID, state, last observation and original error.
`POST /api/v1/adapters/<device-id>/restart` restarts the already configured
instance. Worker stderr is under `adapter-logs/<source-key>.log`. Code installation
is local CLI work, separate from the LAN administration interface.

HomeKit status also reports `database_reads`, `database_read_at` and
`database_accessories` for authenticated accessory-database responses. These
record successful responses; actual Home UI acceptance is separate. The exact
last response is kept privately in `diagnostics/homekit-database.json` under each
publisher's data directory, and the private service log records the reader's
address. Never publish these installation diagnostics.
If its device list is stale, an operator can explicitly request
`POST /api/homekit/refresh`. This stops/reannounces publication with a new HAP
configuration number while preserving all identities/pairings and source state.
For a newly added device, obtain its first actual reading before retrying Home
enumeration. This operation never supplies an assumed initial value.

The host supplies its numeric firmware revision and named switch services.
Its HAP bindings use the protocol's `int` wire format for signed integers,
correcting the pinned library's `int32` spelling without changing device IDs.
Plain switches return their current source value after a write using HAP's
write-response property. A request alone does not become the displayed state.

The [`env/adapters/pc-power`](../env/adapters/pc-power/adapter.py) package is a
real Windows PC adapter, still in use and also published as an example. It uses
WOL and identity-checked SSH through AsyncSSH. Under its explicitly approved policy,
successful SSH reads observe on; connection failures and timeouts infer off with
the original error and a fresh timestamp. Successful SSH shutdown also infers
off. WOL waits for a real SSH on reading before changing the value. Startup
waits for a fresh query; no preceding or persisted power value is reused.
Malformed replies remain unknown; authorization, host-key, identity and remote
command errors remain explicit failures. This policy applies only to this PC.
Its private configuration contains host, SSH port/user/password, pinned
known_hosts path, expected hostname, physical MAC, broadcast/WOL settings and
explicit poll/connection/command timing. Legacy `state_file` configuration and
files are no longer read or written. It sends shutdown once without replaying
failed commands.

Automated acceptance covers an independently installed dependency, a real Python
process controlling a local HTTP fixture, non-optimistic writes, ordered events,
crash isolation and explicit restart. Physical Apple Home acceptance remains a
separate deployment step with installation records under `env/docs/`.
