"""Transport policy for the pinned aiowebostv 2.0.1 HA provider.

Provider credentials live beside HA storage, never in the Device definition.
Only explicitly configured TVs are allowed; both SSAP sockets use pinned TLS.
"""
import asyncio
import json
from urllib.parse import urlsplit


def install(config_path):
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
