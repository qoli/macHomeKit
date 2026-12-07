# Household environment

`env/` is the workspace for a household's devices, custom Python adapters and
their documentation. Keep them together here when adding equipment:

```text
env/
  devices/                  # One DeviceDefinition JSON per physical device
    <provider>/<device>.json
  adapters/                 # Custom Python packages and dependency declarations
    <adapter>/
      adapter.json
      adapter.py
      requirements.lock
  docs/                     # Protocol, development, deployment and acceptance notes
    <device-or-adapter>.md
```

- [Device sources](devices/README.md): maintain the complete household collection.
- [Adapters](adapters/README.md): develop and install device scripts and SDKs.
- [Documentation](docs/README.md): record connection details, protocols and tests.

The framework and shared Python SDK live under `internal/`; public framework
documentation lives under `docs/`. `env/` is a source workspace, separate from
Python venvs and the App's installed runtime data.

## Git publication

[`env/.gitignore`](.gitignore) keeps household content private by default.
Published sources are these directory guides and the reviewed
[PC power](adapters/pc-power/adapter.py) and
[H smart cloud](adapters/hsmart-cloud/README.md) adapter examples. Their household
definitions, configuration and authorization stay private. Other adapters,
device JSON, protocol notes, credentials and acceptance records remain local
unless explicitly reviewed for publication.

Keep private directories/files 0700/0600. Historical repository maintenance and
investigation artifacts can remain under the ignored `Private/` directory; new
household documentation belongs under `env/docs/`.

## Develop and deploy

Run these commands from the repository root. Put a device's implementation in
`env/adapters/<adapter>/`, its definition in `env/devices/<provider>/`, and its
documentation in `env/docs/`. HA-backed devices need no Python adapter package.
Use the [Python adapter workflow](../docs/python-adapters.md) to declare typed
capabilities and pin dependencies.

```sh
# Manifest/files/revision only; does not execute the adapter or control equipment.
go run ./cmd/macHomeKit adapters validate --dir ./env/adapters/example

# On the target Mac, install code and dependencies into the App's data directory.
macHomeKit adapters install --dir /path/to/package --data /path/to/App-data

# Pin the returned adapter revision in the device JSON, then validate the whole home.
go run ./cmd/macHomeKit devices validate --dir ./env/devices --server "$homekit_server"
go run ./cmd/macHomeKit devices apply --dir ./env/devices --server "$homekit_server"
```

Install private configuration under the target App's `adapter-config/` as
described in the adapter workflow. Native helpers must be built on the target
platform before package validation/installation. Do not copy venvs between hosts.

`--dir ./env/devices` is the entire desired collection, including HA and Python
devices. Review additions, modifications and removals before apply. Git ignore
rules do not change what the CLI loads. Device, service and input identities
come from JSON, not paths. The CLI continues to accept explicit source paths;
there is no automatic environment discovery or deployment.

The target App still owns generated `devices.json`, installed adapter revisions,
venvs, credentials and HomeKit pairings in its data directory. Moving source
files into `env/` does not reinstall packages or apply a new device definition.

## Existing checkout migration

The former root `devices/` collection now lives at `env/devices/`, and adapter
sources at `env/adapters/`, including the public `pc-power` package. Private
household notes and the operational runbook moved from `Private/docs/` and
`Private/operations.md` into `env/docs/` (the runbook is now `operations.md`).
Update local commands to use the new paths. Existing installed revisions,
configuration and pairings remain owned by the running App.
