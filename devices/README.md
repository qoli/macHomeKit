# Device sources

Maintain one JSON object per physical device, grouped by provider:

```text
devices/
  xiaomi/<logical-device-id>.json
  webos/<logical-device-id>.json
  python/<logical-device-id>.json
```

Each file contains the existing `DeviceDefinition` fields: `id`, `name`,
`profile`, `homekit`, `bindings`, and optional `features`, `services`, `inputs`
and `unmapped`. It has no outer `devices` array or `schema_version`; the assembler
adds the collection envelope. Keep every existing device, service, registry and
input identity when splitting an installation's definition.

Python sources additionally pin an installed `source` (adapter, revision,
device_key, config_ref), and bind typed `capability` references. HA definitions
retain their existing format. See [Python adapters](../docs/python-adapters.md)
for authoring, dependency installation and the supported profile/service bindings.

The directory is a complete desired collection. The CLI reads all `*.json`
recursively, including files ignored by Git, and sorts devices by logical ID.
Moving or renaming a file does not change identity or revision. Service and input
order within a device is preserved. Unknown fields, duplicate device IDs,
conflicting publication ports and invalid sources fail before apply. A missing
or empty source directory is an error, not a request to remove every accessory.

```sh
go run ./cmd/macHomeKit devices validate --dir ./devices --server "$homekit_server"
go run ./cmd/macHomeKit devices apply --dir ./devices --server "$homekit_server"
```

Validate previews the complete diff against the running service. Apply persists
the generated `devices.json` only in the target App's data directory, normally
`~/Library/Application Support/macHomeKit/`. No combined file is generated in
the repository or embedded in the signed App bundle. `--file PATH` remains an
explicit import option, including for an intentionally empty collection.

Real entity/registry IDs and household names are private installation data.
This directory's `.gitignore` ignores JSON sources by default. Add an exception
such as `!webos/example-tv.json` only after reviewing that file for publication.
The root ignore file deliberately does not ignore this directory, so selected
sources can be published without exposing the others. Git ignore rules never
filter a deployment; use a separate source directory for a separate collection.

Inventory exports, candidate directories, mapping reports and investigations
belong under the ignored `Private/` directory, outside this source collection.

Choose services for daily use rather than publishing every provider setting as
a separate control. Keep omitted source identities and reasons in `unmapped`,
including supported functions deliberately left out of this collection.
`tools/organize_xiaomi.py` preserves those exclusions and existing service names
on later inventory refreshes. A source also used by an active binding remains
mapped (for example watts used only for `OutletInUse`). To publish an excluded
source, explicitly add its binding or remove its `unmapped` record before
generating and reviewing the next candidate.
