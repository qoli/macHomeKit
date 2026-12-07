import asyncio
import base64
import copy
from datetime import datetime, timezone
import gzip
import hashlib
import hmac
import importlib.util
import io
import json
from pathlib import Path
import sys
import unittest
from unittest.mock import Mock, patch
import urllib.error
import urllib.parse

from cryptography.hazmat.primitives.ciphers.aead import AESGCM

ROOT = Path(__file__).resolve()
sys.path.insert(0, str(ROOT.parent))
sys.path.insert(0, str(ROOT.parents[3] / 'internal/adapters/python'))
from mac_homekit import Context
import cloud

spec = importlib.util.spec_from_file_location('hcat_cloud_adapter', ROOT.with_name('adapter.py'))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)

CONFIG = {
    'endpoint': 'https://example.invalid/api.json',
    'signing_key': 'test-signing-material', 'ecode': 'test-session-code',
    'parameters': {'sid': 'test-session', 'chKey': 'test-attestation', 'clientId': 'test-client',
                   'deviceId': 'test-sdk-device', 'et': '3', 'cp': 'gzip', 'gid': 'test-home'},
    'device_id': 'test-purifier', 'product_id': module.PRODUCT_ID,
    'poll_interval': 1000, 'timeout': 5,
}


def snapshot(power=False, speed='2', online=True):
    return {'devId': CONFIG['device_id'], 'productId': CONFIG['product_id'],
            'cloudOnline': online, 'dataPointInfo': {'dps': {'1': power, '4': speed},
            'dpsTime': {'1': 1796604000123, '4': 1796604000456}}}


class WireTest(unittest.TestCase):
    def setUp(self):
        self.open = Mock()
        self.client = cloud.Cloud(copy.deepcopy(CONFIG), self.open)
        self.requests = []

    def reply(self, request, timeout):
        self.assertEqual(timeout, 5)
        params = dict(urllib.parse.parse_qsl(request.data.decode()))
        # Independent SDK-derived formula, rather than the production helper.
        key = hmac.new(params['requestId'].encode(),
                       b'test-signing-material_test-session-code', hashlib.sha256).hexdigest()[:16].encode()
        raw = base64.b64decode(params['postData'])
        payload = json.loads(AESGCM(key).decrypt(raw[:12], raw[12:], None))
        self.requests.append((params, payload, request))
        nonce = b'123456789012'
        plain = json.dumps({'success': True, 'result': snapshot(), 'status': 'ok'}).encode()
        encrypted = base64.b64encode(nonce + AESGCM(key).encrypt(nonce, plain, None)).decode()
        return io.BytesIO(json.dumps({'t': 1796604000, 'result': encrypted, 'sign': 'outer-metadata'}).encode())

    def test_sdk_canonical_signature_ignores_unsigned_fields_and_does_not_mutate(self):
        params = {'postData': 'abc', 'clientId': 'unit', 'a': 'query', 'gid': 'not-signed', 'lang': ''}
        original = params.copy()
        canonical = b'a=query||clientId=unit||postData=3cd24fb09001509828e17f72d6963f7d'
        expected = hmac.new(b'test-key', canonical, hashlib.sha256).hexdigest()
        self.assertEqual(cloud.sign_request(params, 'test-key'), expected)
        self.assertEqual(params, original)

    def test_authenticated_read_uses_exact_sdk_device_query(self):
        self.open.open.side_effect = self.reply
        self.assertEqual(self.client.read(), snapshot())
        params, payload, request = self.requests[0]
        self.assertEqual((params['a'], params['v']), ('smartlife.m.device.get', '4.1'))
        self.assertEqual(payload, {'devId': CONFIG['device_id']})
        self.assertEqual(request.get_method(), 'POST')
        self.assertEqual(request.full_url, CONFIG['endpoint'])
        self.open.open.assert_called_once()

    def test_publish_is_one_typed_dp_and_a_different_request_from_read(self):
        self.open.open.side_effect = self.reply
        self.client.write('4', '3')
        self.client.read()
        params, payload, _ = self.requests[0]
        self.assertEqual((params['a'], params['v']), ('smartlife.m.device.dp.publish', '1.0'))
        self.assertEqual(payload, {'devId': CONFIG['device_id'], 'gwId': CONFIG['device_id'],
                                   'dps': '{"4":"3"}'})
        self.assertNotEqual(params['requestId'], self.requests[1][0]['requestId'])
        self.assertEqual(self.open.open.call_count, 2)

    def test_response_tag_failure_cannot_publish_plaintext_or_retry(self):
        self.open.open.return_value = io.BytesIO(json.dumps({
            'result': base64.b64encode(b'123456789012' + b'x' * 24).decode()}).encode())
        with self.assertRaisesRegex(cloud.CloudError, 'AES-GCM authentication'):
            self.client.read()
        self.open.open.assert_called_once()

    def test_plaintext_success_is_not_an_authenticated_response(self):
        self.open.open.return_value = io.BytesIO(json.dumps({'success': True, 'result': snapshot()}).encode())
        with self.assertRaisesRegex(cloud.CloudError, 'authenticated encrypted'):
            self.client.read()

    def test_authorization_error_is_preserved_and_credentials_redacted(self):
        self.open.open.return_value = io.BytesIO(json.dumps({
            'success': False, 'errorCode': 'SID_INVALID', 'errorMsg': 'expired test-session'}).encode())
        with self.assertRaisesRegex(cloud.CloudError, r'SID_INVALID.*expired \[redacted\]'):
            self.client.read()
        self.open.open.assert_called_once()

    def test_timeout_and_http_errors_never_resend_a_command(self):
        for error in (TimeoutError('timed out'),
                      urllib.error.HTTPError(CONFIG['endpoint'], 429, 'rate limited', {}, None)):
            with self.subTest(error=type(error).__name__):
                self.open.open.reset_mock()
                self.open.open.side_effect = error
                with self.assertRaises(type(error)):
                    self.client.write('1', True)
                self.open.open.assert_called_once()

    def test_identity_mismatch_and_unencrypted_endpoint_are_rejected(self):
        with patch.object(self.client, 'request', return_value={**snapshot(), 'devId': 'another-device'}):
            with self.assertRaisesRegex(cloud.CloudError, 'identity mismatch'):
                self.client.read()
        with self.assertRaisesRegex(ValueError, 'HTTPS'):
            cloud.Cloud({**CONFIG, 'endpoint': 'http://example.invalid/api.json'})

    def test_sdk_compressed_response(self):
        key = b'0123456789abcdef'
        nonce = b'123456789012'
        data = {'success': True, 'result': False}
        encrypted = nonce + AESGCM(key).encrypt(nonce, gzip.compress(json.dumps(data).encode()), None)
        self.assertEqual(cloud.decrypt_data(base64.b64encode(encrypted).decode(), key), data)

    def test_commands_are_not_implicitly_redirected(self):
        self.assertIsNone(cloud.NoRedirect().redirect_request(None, None, 307, '', {}, 'https://other.invalid'))


class AdapterTest(unittest.IsolatedAsyncioTestCase):
    async def asyncSetUp(self):
        self.messages = []
        self.context = Context(copy.deepcopy(CONFIG), CONFIG['device_id'], module.Adapter.describe(),
                               self.messages.append, self.fail)
        self.client = Mock()
        self.client.read.return_value = snapshot()
        self.factory = patch.object(module, 'Cloud', return_value=self.client)
        self.factory.start()
        self.adapter = module.Adapter()
        await self.adapter.start(self.context)

    async def asyncTearDown(self):
        await self.context.close()
        self.factory.stop()

    def latest(self, name):
        return next(m['observation'] for m in reversed(self.messages) if m.get('capability') == name)

    async def test_real_false_and_provider_report_time_are_preserved(self):
        self.assertIs(self.latest('power')['value'], False)
        expected = datetime.fromtimestamp(1796604000123 / 1000, timezone.utc).isoformat().replace('+00:00', 'Z')
        self.assertEqual(self.latest('power')['updated_at'], expected)
        self.assertNotIn('inferred', self.latest('power'))

    async def test_ack_is_not_a_value_and_positive_speed_does_not_power_on(self):
        self.client.write.return_value = True
        await self.adapter.execute('power', True)
        self.assertIs(self.latest('power')['value'], False)
        self.assertFalse(any(m.get('observation', {}).get('value') is True for m in self.messages))
        await self.adapter.execute('speed', 3 * module.SPEED_STEP)
        self.assertEqual(self.client.write.call_args.args, ('4', '3'))
        self.assertIs(self.latest('power')['value'], False)

    async def test_missing_speed_only_affects_speed(self):
        state = snapshot(power=True)
        del state['dataPointInfo']['dps']['4']
        self.adapter.observe(state)
        self.assertIs(self.latest('power')['value'], True)
        self.assertFalse(self.latest('speed')['available'])
        self.assertNotIn('value', self.latest('speed'))
        self.assertTrue(self.latest('speed')['can_write'])

    async def test_cloud_offline_is_not_power_off_or_stale_success(self):
        self.adapter.observe(snapshot(power=True, online=False))
        self.assertFalse(self.latest('power')['available'])
        self.assertNotIn('value', self.latest('power'))
        with self.assertRaisesRegex(OSError, 'no online device observation'):
            await self.adapter.execute('power', True)
        self.client.write.assert_not_called()
        await self.adapter.refresh()  # A successful next status report is a normal source poll.
        self.assertIs(self.latest('power')['value'], False)

    async def test_unknown_cloud_availability_is_not_a_boolean_reading(self):
        state = snapshot(power=True)
        del state['cloudOnline']
        self.adapter.observe(state)
        self.assertFalse(self.latest('power')['available'])
        self.assertIn('no device availability', self.latest('power')['error'])

    async def test_command_failure_stops_source_without_replay(self):
        self.client.write.side_effect = TimeoutError('publish response lost')
        with self.assertRaisesRegex(TimeoutError, 'publish response lost'):
            await self.adapter.execute('power', True)
        with self.assertRaises(TimeoutError):
            await self.adapter.execute('power', True)
        with self.assertRaises(TimeoutError):
            await self.adapter.refresh()
        self.client.write.assert_called_once_with('1', True)
        self.assertFalse(self.latest('power')['available'])
        self.assertNotIn('value', self.latest('power'))

    async def test_read_failure_after_write_is_not_command_confirmation(self):
        self.client.read.side_effect = cloud.CloudError('SID_INVALID')
        with self.assertRaisesRegex(cloud.CloudError, 'SID_INVALID'):
            await self.adapter.execute('power', True)
        self.client.write.assert_called_once_with('1', True)
        self.assertFalse(self.latest('power')['available'])

    async def test_zero_gears_and_unsupported_automatic_mode(self):
        self.assertEqual(module.Adapter.command('speed', 0), ('1', False))
        for gear in range(1, 10):
            self.assertEqual(module.Adapter.command('speed', gear * module.SPEED_STEP), ('4', str(gear)))
        for capability, value in [('automatic', True), ('speed', True), ('speed', float('nan')),
                                  ('speed', 101), ('power', 1)]:
            with self.subTest(capability=capability, value=value):
                with self.assertRaises(ValueError):
                    await self.adapter.execute(capability, value)
        self.client.write.assert_not_called()
        self.assertEqual([c['id'] for c in self.adapter.describe()['capabilities']], ['power', 'speed'])


if __name__ == '__main__':
    unittest.main()
