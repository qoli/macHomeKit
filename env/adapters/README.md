# Household Python adapters

Put custom Python device packages under `env/adapters/<adapter>/`, including
their supporting Python modules, native helper sources and hash-locked
dependencies. Keep protocol and development notes under `env/docs/`. Follow the
[Python adapter workflow](../../docs/python-adapters.md) for the manifest, SDK,
installation and typed device bindings.

Reviewed public examples are [`pc-power`](pc-power/adapter.py) for WOL/SSH and
[`hsmart-cloud`](hsmart-cloud/README.md) for H smart H-Cat cloud power/speed.
Their configuration, authorization and device bindings remain private. Other
packages in this directory stay local by default under
[`env/.gitignore`](../.gitignore).

From the repository root:

```sh
go run ./cmd/macHomeKit adapters validate --dir ./env/adapters/pc-power
python3.14 -m unittest discover -s env/adapters/pc-power -p '*_test.py'
go run ./cmd/macHomeKit adapters validate --dir ./env/adapters/hsmart-cloud
```

Run the H smart adapter's offline tests in a Python environment containing its
hash-locked dependencies:

```sh
python -m unittest discover -s env/adapters/hsmart-cloud -p '*_test.py'
```

Package installation copies the manifest's declared files into the App's
revision store. Changing the source directory does not change an adapter ID or
the revision of identical package contents. Tests for packages at this depth can
locate the repository root with `Path(__file__).resolve().parents[3]` and import
the SDK from its `internal/adapters/python/` directory.

Keep physical addresses, credentials, SSH keys, inventories, logs and venvs
outside adapter packages. On the target host, per-device configuration belongs
in the App's private `adapter-config/`; the device definition under
`env/devices/` pins the installed revision and configuration reference.
