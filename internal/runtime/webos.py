"""Transport policy for the pinned aiowebostv 2.0.1 HA provider.

Provider credentials live beside HA storage, never in the Device definition.
Only explicitly configured TVs are allowed; both SSAP sockets use pinned TLS.
"""
import asyncio
from datetime import datetime, timezone
import json
from urllib.parse import urlsplit


def connection_failure(error):
    """Classify actual connect errors without exposing registration payloads."""
    import aiohttp
    import aiowebostv

    cause = error.__cause__
    unreachable = type(error) is aiowebostv.WebOsTvConnectionError and (
        isinstance(cause, TimeoutError)
        or isinstance(cause, aiohttp.ClientConnectorError)
        and not isinstance(cause, aiohttp.ClientSSLError)
    )
    message = f'webOS connection failed: {type(error).__name__}'
    if cause is not None:
        message += f' ({type(cause).__name__})'
    # The pinned socket wrapper's message contains host/error type only.
    if type(error) is aiowebostv.WebOsTvConnectionError and isinstance(cause, (TimeoutError, aiohttp.ClientError)):
        message += f': {error}'
    return {'source_error': message,
            'source_error_code': 'webos_unreachable' if unreachable else 'webos_connection_error'}


def serialize_connection(data, player):
    """Keep HA's raw state and attach the latest real connection result."""
    from homeassistant.config_entries import ConfigEntryState

    coordinator = player.coordinator
    client = coordinator.client
    if coordinator.config_entry.state is not ConfigEntryState.LOADED or not client.source_failure:
        return data
    return {**data, **client.source_failure, 'last_updated': client.source_failure_at}


def install(config_path, report_connection=None):
    import aiohttp
    import aiowebostv
    from aiowebostv.webos_client import MAIN_WS_MAX_MSG_SIZE

    profiles = {}
    if config_path.exists():
        document = json.loads(config_path.read_text())
        if document.get('schema_version') != 1:
            raise ValueError('Unsupported webostv.json schema_version')
        for tv in document['televisions']:
            host = tv['host']
            pin = bytes.fromhex(tv['certificate_sha256'])
            if host in profiles or len(pin) != 32 or not tv.get('client_key'):
                raise ValueError('Invalid or duplicate webOS transport profile')
            profiles[host] = (pin, tv['client_key'])

    class PinnedWebOsClient(aiowebostv.WebOsClient):
        def __init__(self, host, client_key=None, **kwargs):
            if host not in profiles:
                raise ValueError(f'No pinned webOS transport profile for {host}')
            self._pin, authorized_key = profiles[host]
            # Reuse a previously authorized key during HA's normal user flow.
            # Invalid/revoked keys fail pairing; no fresh prompt or alternate key.
            super().__init__(host, client_key=authorized_key if client_key is None else client_key, **kwargs)
            self.source_failure = None
            self.source_failure_at = None

        async def connect(self):
            previous_failure = self.source_failure
            try:
                result = await super().connect()
            except Exception as error:
                self.source_failure = connection_failure(error)
                self.source_failure_at = datetime.now(timezone.utc).isoformat()
                raise
            else:
                self.source_failure = None
                self.source_failure_at = None
                return result
            finally:
                if report_connection is not None and (self.source_failure or previous_failure):
                    # Report after the coordinator handles this same result.
                    # This follows its existing polls; it never retries a request.
                    asyncio.get_running_loop().call_soon(report_connection, self.host)

        async def _ws_connect(self, uri, max_msg_size):
            address = urlsplit(uri)
            if address.scheme != 'wss' or address.hostname != self.host or address.port != 3001:
                raise aiowebostv.WebOsTvConnectionError('webOS socket violates pinned WSS transport policy')
            try:
                async with asyncio.timeout(self.timeout_connect):
                    return await self.client_session.ws_connect(
                        uri, heartbeat=self.heartbeat,
                        ssl=aiohttp.Fingerprint(self._pin), max_msg_size=max_msg_size)
            except (TimeoutError, aiohttp.ClientError) as error:
                # Certificate/connection errors never include registration keys.
                raise aiowebostv.WebOsTvConnectionError(
                    f'Pinned WSS connection failed for {self.host}: {type(error).__name__}') from error

        async def _create_main_ws(self):
            return await self._ws_connect(f'wss://{self.host}:3001', MAIN_WS_MAX_MSG_SIZE)

    aiowebostv.WebOsClient = PinnedWebOsClient
    return PinnedWebOsClient
