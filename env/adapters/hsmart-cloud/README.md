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
`product_id`, `poll_interval` and `timeout`. These are credentials, not package
files. The deployed file belongs in App data `adapter-config/`; the protected
local bootstrap belongs in ignored `env/credentials/`. Never print their values
or publish captured SDK HTTP bodies. Credential refresh, when required, uses the
original authorized SDK/session explicitly; the adapter does not log in again.

Requests use the SDK's sorted signing fields and rearranged postData MD5, its
package/certificate/bitmap-derived signing material, and request-ID/session-code
AES-GCM encryption. Responses authenticate before business results are read.
`smartlife.m.device.get` 4.1 is the status source;
`smartlife.m.device.dp.publish` 1.0 sends one typed DP per command. Reported DP
timestamps are retained; without one, the SDK timestamps receipt of the cloud
read. A command acknowledgement never becomes a device value: a separate status
request supplies the subsequent state, even when it still reports the old value.

Cloud offline or missing availability invalidates readings and rejects writes;
ordinary configured status polling continues. HTTP, authorization, authentication,
identity or protocol failures stop the affected source, preserve the error and
require an explicit restart after repair. There is no LAN fallback, inferred
state, command queue, automatic resend, HTTP redirect or transport retry.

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
