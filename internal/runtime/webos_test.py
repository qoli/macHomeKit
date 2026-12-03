import asyncio
import json
from pathlib import Path
import sys
import tempfile
from types import ModuleType, SimpleNamespace
import unittest
from unittest.mock import patch

from webos import install


class TransportPolicyTest(unittest.IsolatedAsyncioTestCase):
    async def test_tls_pin_and_socket_identity_have_no_downgrade(self):
        class ConnectionError(Exception):
            pass

        class ClientError(Exception):
            pass

        class Base:
            def __init__(self, host, client_key, **kwargs):
                self.host, self.client_key = host, client_key
                self.timeout_connect, self.heartbeat = 1, 5
                self.client_session = kwargs['client_session']

        calls = []

        async def connect(uri, **kwargs):
            calls.append((uri, kwargs))
            raise ClientError('connection failed')

        aiohttp = ModuleType('aiohttp')
        aiohttp.ClientError, aiohttp.Fingerprint = ClientError, lambda pin: pin
        webos = ModuleType('aiowebostv')
        webos.WebOsClient, webos.WebOsTvConnectionError = Base, ConnectionError
        internal = ModuleType('aiowebostv.webos_client')
        internal.MAIN_WS_MAX_MSG_SIZE = 8388608
        with tempfile.TemporaryDirectory() as tmp, patch.dict(sys.modules, {
            'aiohttp': aiohttp, 'aiowebostv': webos, 'aiowebostv.webos_client': internal,
        }):
            p = Path(tmp) / 'webostv.json'
            pin = 'a1' * 32
            p.write_text(json.dumps({'schema_version': 1, 'televisions': [dict(
                host='192.0.2.4', certificate_sha256=pin, client_key='private-key')]}))
            client_type = install(p)
            client = client_type('192.0.2.4', client_session=SimpleNamespace(ws_connect=connect))
            self.assertEqual(client.client_key, 'private-key')
            with self.assertRaises(ConnectionError):
                await client._create_main_ws()
            self.assertEqual(len(calls), 1)
            self.assertEqual(calls[0][0], 'wss://192.0.2.4:3001')
            self.assertEqual(calls[0][1]['ssl'], bytes.fromhex(pin))
            for uri in ('ws://192.0.2.4:3000', 'wss://192.0.2.5:3001', 'wss://192.0.2.4:3000'):
                with self.assertRaises(ConnectionError):
                    await client._ws_connect(uri, 2048)
            self.assertEqual(len(calls), 1)
            with self.assertRaises(ValueError):
                client_type('192.0.2.9', client_session=None)
            explicit = client_type('192.0.2.4', client_key='revoked-key', client_session=None)
            self.assertEqual(explicit.client_key, 'revoked-key')
