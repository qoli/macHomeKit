# AGENTS.md

macHomeKit hosts private Home Assistant Core integrations and independent Python
device adapters, projecting typed logical devices through one Go Device Protocol
to Web controls and HomeKit. Read `docs/python-adapters.md` for the script SDK,
revision-pinned package/dependency deployment and native binding format.

Read `README.md`, `env/README.md`, `env/devices/README.md`, and `git status` before
changing the project. When present, `env/docs/operations.md` and other files in
`env/docs/` contain this installation's connection details, device investigations,
deployment procedure and acceptance records. Keep that information private.

## Source and runtime ownership

- Work in the current checkout and branch. Do not create or switch branches or
  worktrees, merge, push, or rewrite history without explicit authorization.
- Keep the household environment under `env/`: device definitions in
  `env/devices/`, custom Python packages in `env/adapters/`, and protocol,
  development, deployment and acceptance notes in `env/docs/`. The existing
  `env/adapters/pc-power/` package is also a public example, still used by this
  installation.
- Maintain one `DeviceDefinition` JSON object per physical device under
  `env/devices/<provider>/`. Preserve existing logical device IDs, service IDs,
  input IDs/identifiers and explicit HA registry identities. File paths do not
  define accessory identity.
- `env/.gitignore` keeps household content private by default and publishes only
  directory guides and the existing PC adapter. Add explicit exceptions only
  for reviewed sources. The assembler includes every device JSON source, even
  ignored files. Do not put report JSON in `env/devices/` or remove local sources
  to prepare a public release.
- Validate the entire source directory with `devices validate --dir PATH`, review
  added/modified/removed IDs, then explicitly apply with `devices apply --dir PATH`.
  A directory is a complete desired collection. Keep candidates outside
  `env/devices/`, for example under ignored `env/reports/`, when investigating
  changes; do not retain a generated root `devices.json`.
- The iMac's App data directory owns the generated active `devices.json`.
  `--file PATH` is retained for explicit collection imports. The generated file
  is not embedded in the App bundle and is not an independently edited source.
- Keep credentials, OAuth URLs/codes, raw inventory, reports, logs, backups and
  physical acceptance records out of Git. Store household notes in `env/docs/`
  and investigation evidence in ignored `env/reports/`. Historical evidence and
  repository maintenance records can remain under ignored `Private/`.
  Do not replace the runtime's private HA, HomeKit or independent-accessory stores.

## Minimal HomeKit exposure

By default, expose only the native services and capabilities needed for a
device's primary everyday use. Additional features require an explicit user
request; honor applicable requests already made in the conversation.

- Treat provider inventories as capability evidence, not a list to publish in
  full. Prefer a single native control for each purpose, such as outlet power,
  a light's main controls, or native fan/climate controls.
- Omit maintenance/reset actions, internal diagnostic measurements, indicator
  settings, countdowns, duplicate toggles and option-per-switch expansions unless
  the user explicitly requests them. Do not expose a feature merely because an
  integration supplies it or HomeKit can represent it.
- Keep omitted source identities and reasons in `unmapped`. Preserve reviewed
  exclusions during inventory refreshes and organization; do not automatically
  add them back. Keep existing identities and pairing allocations intact.

## Device work

An instruction to add a device includes investigation, integration authorization,
typed mapping, required code, tests, deployment, definition apply and Apple Home
acceptance unless the user explicitly requests a narrower scope. Publishing
Bonjour or passing unit tests alone is not completion.

1. Read the private installation records and export live status, entries,
   definition and inventory as a private baseline. Do not start another HA worker
   against the same storage. Bound failures with status and targeted logs before
   changing behavior.
2. Use actual registry identities, metadata, states and registered actions to
   determine capabilities. Reuse existing authorization. When a provider is
   missing, investigate compatibility with the pinned runtime before implementing
   it. Provider names alone do not complete setup or discovery configuration.
   For independent Python sources, investigate the device's actual protocol and
   SDK, install a reviewed adapter revision and bind its typed capabilities.
   Keep script configuration/credentials private; validation never starts a worker
   or controls a device. HA stops and script failures affect their own sources.
3. Use existing typed profiles/services where possible. Add missing semantics
   through `internal/devices`, `internal/homekit`, Web and their tests. Web and
   HAP use `devices.Protocol`; JSON cannot inject arbitrary HA actions or code.
4. Keep availability per capability. False/zero, unknown and unavailable are
   different. Commands are non-optimistic: acceptance does not prove a physical
   change. Explicitly user-approved device inference policies must be documented
   and publish `inferred` values separately from physical observations. Preserve
   ordered, non-replayed button events and all pairing identities.
5. `tools/organize_xiaomi.py` reads `--current-dir` and writes `--output-dir` plus
   a private `--report`. It preserves other providers and existing identities;
   it does not apply or control devices. Keep unmapped/partial-source reasons.
6. Validate/apply the complete candidate, then read back active revision, devices
   and each publisher's errors. A saved definition remains active after publication
   failure; diagnose it and explicitly restart publication rather than hiding the
   failure with automatic retries, source substitution or rollback.
7. Verify the original and new devices in Apple Home as appropriate. Record real
   observations and reversible controls in `env/docs/`, preserve original state,
   and distinguish untested functions from verified ones. Read the device-control
   skill before using physical Home UI.

## Deployment and verification

This repository uses Go/Python and has no Xcode project. Use its CLI build and
test commands. For native Apple investigation, prefer an available Xcode MCP:
list workspaces/windows first and use its returned identifiers. Never run
`xcodebuild` under `sandbox-exec`.

Run the checks appropriate to the changed code:

```sh
go test -race ./internal/... ./cmd/macHomeKit
go vet ./...
python3.14 -m unittest discover -s internal/runtime -p '*_test.py'
python3 -m unittest discover -s tools -p '*_test.py'
python3.14 -m unittest discover -s internal/adapters -p '*_test.py'
python3.14 -m unittest discover -s env/adapters/pc-power -p '*_test.py'
zsh scripts/package.sh
```

Run affected private adapters' tests as described in their package or `env/docs/`.
Use gofmt for Go changes. Document-only changes require content/diff checks and
do not authorize device operations. Do not change pinned versions or global
tools to bypass a failure. Do not add arbitrary limits or checks without a real
problem. Completion claims require fresh verification evidence.

For authorized program deployment, follow the private runbook: preserve a backup,
stop the LaunchAgent with SIGTERM, wait for `not running`, update the App, and
kickstart. Never overwrite a running executable. Install newly declared private
Python dependencies when necessary; definition-only changes need no App rebuild.
Read back runtime readiness, entries, observations and paired publishers after
deployment. Preserve private directory/file modes 0700/0600 and runtime storage
on the installation's intended disk.
