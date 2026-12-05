# Household documentation

Store device and custom Python documentation here, using a device or adapter
name such as `<device-or-adapter>.md`. These records are private by default;
only this directory guide is published.

Record the model and verified identity, protocol and supported capabilities,
adapter development and dependency requirements, installation and authorization
procedure, definition/binding locations, limitations, and deployment and Apple
Home acceptance results. Distinguish actual observations from untested behavior.
Record credential locations without including their values.

An installation-wide `operations.md` can describe the target host and deployment
procedure. Keep reports, inventory exports and supporting evidence outside
`env/devices/`, which is loaded recursively as the complete device collection.

Public framework specifications and general SDK instructions belong in the
repository's [`docs/`](../../docs/python-adapters.md). Household implementations
belong in [`env/adapters/`](../adapters/README.md), and their per-device definitions
in [`env/devices/`](../devices/README.md).
