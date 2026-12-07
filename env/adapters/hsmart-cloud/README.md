# H smart H-Cat cloud adapter

Independent Python adapter for an explicitly configured H smart OEM cloud
source. It reads and controls a paired Honeywell H-Cat through the mobile APIs
used by H smart SDK 7.3.0. HTTPS requests run directly on the macHomeKit host;
an emulator or companion service is not a runtime dependency.

Only power and the nine physical fan gears are declared. The existing logical
device, HomeKit AirPurifier, manual-only mode, AID/IIDs and serial remain owned by
the definition and publisher. Secondary treatment, indicator and lock settings
are not exposed or changed by this adapter.

The private configuration contains `endpoint`, `signing_key`, `ecode`, the SDK's
common `parameters` (including SID and channel attestation), `device_id`,
`product_id`, `poll_interval` and `timeout`. An optional `read_endpoints` list
names explicitly authorized HTTPS routes for the same account and device; when
omitted, only `endpoint` is used. These are credentials, not package
files. The deployed file belongs in App data `adapter-config/`; the protected
local bootstrap belongs in ignored `env/credentials/`. Never print their values
or publish captured SDK HTTP bodies. Credential refresh, when required, uses the
original authorized SDK/session explicitly; the adapter does not log in again.

Requests use the SDK's sorted signing fields and rearranged postData MD5, its
package/certificate/bitmap-derived signing material, and request-ID/session-code
AES-GCM encryption. Responses authenticate before business results are read.
`smartlife.m.device.get` 4.1 is the status source;
`smartlife.m.device.dp.publish` 1.0 sends one typed DP per command. Observation
timestamps record receipt of each authenticated cloud read. The provider's DP
last-change timestamps remain separate in connection/recovery diagnostics, so
an unchanged value can recover from a later unavailable observation. A command
acknowledgement never becomes a device value: a separate status
request supplies the subsequent state, even when it still reports the old value.

Cloud offline or missing availability invalidates readings and rejects writes;
ordinary configured status polling continues. With the user's recovery
authorization, timeouts, dropped connections (including TLS EOF), HTTP 408/429
and server errors invalidate readings while the worker remains alive. Status
reads try the other configured routes and retain the last successful route.
If every route fails, another read cycle follows after `poll_interval`.
HTTP 429 waits rather than trying another route; a valid `Retry-After` on a
transient HTTP failure delays the next cycle for at least that long. Connection
failures and recovery are logged to stderr without credentials.

New commands use the last verified route and are sent once. If a publish response
is lost, its outcome remains unknown and the caller receives the error; only
status reads recover automatically. An acknowledged command followed by a
temporary read failure remains accepted, with readings unavailable until a real
read succeeds. Authorization, certificate, authentication, identity and protocol
failures remain terminal and require repair and an explicit restart. There is no
LAN fallback, inferred state, queued command, command replay or HTTP redirect.

Validate/install through the repository's adapter CLI. Its manifest pins code,
the current SDK/host and hash-locked Python dependencies. Validation never starts
a worker or controls the purifier. Only a complete-directory reviewed apply
activates the new source.

Run `python adapter_test.py` in a Python environment containing the locked
dependencies. From a staged package on the target host, set `PYTHONPATH` to the
installed revision directory so tests use its copied SDK. The suite is offline and sends no
physical commands. Keep installation and acceptance records privately under
`env/docs/`. See the [adapter workflow](../../../docs/python-adapters.md) for
installation and typed device bindings.
