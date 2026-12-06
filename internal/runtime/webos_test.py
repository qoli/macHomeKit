import asyncio
import json
from pathlib import Path
import sys
import tempfile
from types import ModuleType, SimpleNamespace
import unittest
from unittest.mock import patch

from webos import connection_failure, install, serialize_connection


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


class ConnectionObservationTest(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        class ClientError(Exception):
            pass

        class ConnectorError(ClientError):
            pass

        class TLSError(ConnectorError):
            pass

        class FingerprintError(ClientError):
            pass

        class ConnectionError(Exception):
            pass

        class PairError(Exception):
            pass

        class RegistrationError(ConnectionError):
            pass

        class Base:
            def __init__(self, host, client_key, **kwargs):
                self.host = host
                self.failure = None
                self.attempts = 0

            async def connect(self):
                self.attempts += 1
                if self.failure is not None:
                    raise self.failure
                return True

        self.aiohttp = ModuleType('aiohttp')
        self.aiohttp.ClientError = ClientError
        self.aiohttp.ClientConnectorError = ConnectorError
        self.aiohttp.ClientSSLError = TLSError
        self.aiohttp.ServerFingerprintMismatch = FingerprintError
        self.webos = ModuleType('aiowebostv')
        self.webos.WebOsClient = Base
        self.webos.WebOsTvConnectionError = ConnectionError
        self.webos.WebOsTvPairError = PairError
        self.webos.WebOsTvRegistrationError = RegistrationError
        internal = ModuleType('aiowebostv.webos_client')
        internal.MAIN_WS_MAX_MSG_SIZE = 8388608
        entries = ModuleType('homeassistant.config_entries')
        self.loaded = object()
        entries.ConfigEntryState = SimpleNamespace(LOADED=self.loaded)
        self.modules = patch.dict(sys.modules, {
            'aiohttp': self.aiohttp, 'aiowebostv': self.webos,
            'aiowebostv.webos_client': internal,
            'homeassistant.config_entries': entries,
        })
        self.modules.start()
        self.addCleanup(self.modules.stop)

    def error(self, cause):
        error = self.webos.WebOsTvConnectionError('Pinned WSS connection failed')
        error.__cause__ = cause
        return error

    def test_only_connection_timeout_or_network_failure_is_unreachable(self):
        for cause in (TimeoutError(), self.aiohttp.ClientConnectorError('refused')):
            failure = connection_failure(self.error(cause))
            self.assertEqual(failure['source_error_code'], 'webos_unreachable')
            self.assertIn(type(cause).__name__, failure['source_error'])
            self.assertIn('Pinned WSS connection failed', failure['source_error'])
        registration = self.webos.WebOsTvRegistrationError('private registration payload')
        registration.__cause__ = TimeoutError()
        for error in (self.error(self.aiohttp.ClientSSLError('certificate rejected')),
                      self.error(self.aiohttp.ServerFingerprintMismatch('pin rejected')),
                      self.error(ValueError('protocol failed')),
                      self.webos.WebOsTvConnectionError('unknown failure'),
                      self.webos.WebOsTvPairError('private registration payload'),
                      registration,
                      ValueError('private configuration payload')):
            failure = connection_failure(error)
            self.assertEqual(failure['source_error_code'], 'webos_connection_error')
            self.assertNotIn('private', failure['source_error'])

    async def test_each_existing_connect_attempt_reports_current_error_without_retry(self):
        reports = []
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'webostv.json'
            path.write_text(json.dumps({'schema_version': 1, 'televisions': [dict(
                host='192.0.2.4', certificate_sha256='a1' * 32, client_key='private-key')]}))
            cls = install(path, reports.append)
            client = cls('192.0.2.4')
            for cause, expected in ((TimeoutError(), 'webos_unreachable'),
                                    (self.aiohttp.ClientSSLError(), 'webos_connection_error')):
                client.failure = self.error(cause)
                with self.assertRaises(self.webos.WebOsTvConnectionError):
                    await client.connect()
                await asyncio.sleep(0)
                self.assertEqual(client.source_failure['source_error_code'], expected)
                self.assertIsNotNone(client.source_failure_at)
            self.assertEqual(client.attempts, 2)
            self.assertEqual(reports, ['192.0.2.4', '192.0.2.4'])
            client.failure = None
            self.assertTrue(await client.connect())
            await asyncio.sleep(0)
            self.assertIsNone(client.source_failure)
            self.assertIsNone(client.source_failure_at)
            self.assertEqual(len(reports), 3)
            await client.connect()
            await asyncio.sleep(0)
            self.assertEqual(client.attempts, 4)
            self.assertEqual(len(reports), 3)

    def test_serialization_keeps_raw_state_and_latest_failed_probe_time(self):
        failure = connection_failure(self.error(TimeoutError()))
        client = SimpleNamespace(source_failure=failure,
                                 source_failure_at='2026-12-06T03:00:00+00:00')
        entry = SimpleNamespace(state=self.loaded)
        player = SimpleNamespace(coordinator=SimpleNamespace(client=client, config_entry=entry))
        raw = {'state': 'unavailable', 'last_updated': '2026-12-06T00:00:00+00:00'}
        result = serialize_connection(raw, player)
        self.assertEqual(result['state'], 'unavailable')
        self.assertEqual(result['source_error_code'], 'webos_unreachable')
        self.assertEqual(result['last_updated'], client.source_failure_at)
        self.assertNotIn('source_error', raw)
        self.assertEqual(raw['last_updated'], '2026-12-06T00:00:00+00:00')
        entry.state = 'setup_error'
        self.assertEqual(serialize_connection(raw, player), raw)
        entry.state = self.loaded
        client.source_failure = None
        self.assertEqual(serialize_connection(raw, player), raw)
