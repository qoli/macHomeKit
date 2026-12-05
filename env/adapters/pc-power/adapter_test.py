import asyncio
import importlib.util
import sys
import tempfile
from pathlib import Path
import types
import unittest
from unittest.mock import AsyncMock, MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / 'internal/adapters/python'))

fake_ssh = types.ModuleType('asyncssh')
fake_ssh.PermissionDenied = type('PermissionDenied', (Exception,), {})
fake_ssh.HostKeyNotVerifiable = type('HostKeyNotVerifiable', (Exception,), {})
fake_ssh.DisconnectError = type('DisconnectError', (Exception,), {})
fake_ssh.ConnectionLost = type('ConnectionLost', (fake_ssh.DisconnectError,), {})
with patch.dict(sys.modules, {'asyncssh': fake_ssh}):
    spec = importlib.util.spec_from_file_location('pc_power', Path(__file__).with_name('adapter.py'))
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)


class PCPowerTest(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.adapter = module.Adapter()
        self.adapter.context = MagicMock()
        self.adapter.config = {'expected_hostname': 'TEST-PC', 'wol_count': 2, 'wol_interval': 0,
                               'broadcast': '192.0.2.255', 'wol_port': 9}
        self.adapter.mac = bytes.fromhex('020000000001')
        folder = tempfile.TemporaryDirectory()
        self.addCleanup(folder.cleanup)
        self.adapter.state_file = Path(folder.name) / 'power.json'

    async def test_wol_does_not_fabricate_power_on(self):
        udp = MagicMock()
        udp.__enter__.return_value = udp
        udp.sendto.return_value = 102
        with patch.object(module.socket, 'socket', return_value=udp):
            await self.adapter.execute('power', True)
        self.assertEqual(udp.sendto.call_count, 2)
        self.assertEqual(udp.sendto.call_args.args[0], b'\xff' * 6 + self.adapter.mac * 16)
        self.adapter.context.observe.assert_not_called()
        self.adapter.context.infer.assert_not_called()

    async def test_ssh_failure_is_unknown_with_wol_available(self):
        self.adapter.run = AsyncMock(side_effect=TimeoutError('connection deadline'))
        await self.adapter.observe()
        self.adapter.context.unavailable.assert_called_once()
        self.assertTrue(self.adapter.context.unavailable.call_args.kwargs['can_write'])
        self.adapter.context.observe.assert_not_called()

    async def test_empty_shutdown_reply_is_unknown_with_wol_available(self):
        self.adapter.run = AsyncMock(return_value=types.SimpleNamespace(stdout=''))
        await self.adapter.observe()
        self.adapter.context.unavailable.assert_called_once()
        self.assertTrue(self.adapter.context.unavailable.call_args.kwargs['can_write'])
        self.assertIn('JSONDecodeError', self.adapter.context.unavailable.call_args.args[1])
        self.adapter.context.observe.assert_not_called()

    async def test_identity_and_authorization_errors_are_not_offline(self):
        self.adapter.run = AsyncMock(side_effect=fake_ssh.HostKeyNotVerifiable('host key changed'))
        with self.assertRaises(fake_ssh.HostKeyNotVerifiable):
            await self.adapter.observe()
        self.adapter.context.unavailable.assert_not_called()
        guard = self.adapter.identity_guard()
        self.assertIn('TEST-PC', guard)
        self.assertIn('02-00-00-00-00-01', guard)
        self.adapter.run = AsyncMock(return_value=types.SimpleNamespace(stdout='{"computer":"OTHER-PC"}'))
        with self.assertRaisesRegex(ValueError, 'identity mismatch'):
            await self.adapter.observe()
        self.adapter.context.unavailable.assert_not_called()

    async def test_shutdown_failure_is_reported_without_retry(self):
        self.adapter.run = AsyncMock(side_effect=RuntimeError('shutdown rejected'))
        with self.assertRaisesRegex(RuntimeError, 'shutdown rejected'):
            await self.adapter.execute('power', False)
        self.adapter.run.assert_awaited_once()
        self.adapter.context.observe.assert_not_called()
        self.adapter.context.infer.assert_not_called()
        self.assertIsNone(self.adapter.last)

    async def test_shutdown_inference_survives_read_failures_and_restart(self):
        self.adapter.run = AsyncMock()
        await self.adapter.execute('power', False)
        self.adapter.run.assert_awaited_once()
        recorded = self.adapter.last.copy()
        self.assertIs(recorded['value'], False)
        self.assertEqual(recorded['basis'], 'ssh_shutdown')
        self.assertEqual(self.adapter.state_file.stat().st_mode & 0o777, 0o600)
        self.adapter.context.infer.assert_called_once_with('power', False, observed_at=recorded['updated_at'])
        self.adapter.context.reset_mock()
        self.adapter.run = AsyncMock(side_effect=TimeoutError('PC offline'))
        await self.adapter.observe()
        self.assertEqual(self.adapter.last, recorded)
        call = self.adapter.context.infer.call_args
        self.assertEqual(call.args, ('power', False))
        self.assertEqual(call.kwargs['observed_at'], recorded['updated_at'])
        self.assertIn('TimeoutError', call.kwargs['reason'])
        self.adapter.context.unavailable.assert_not_called()
        restored = module.Adapter()
        restored.state_file = self.adapter.state_file
        restored.mac = self.adapter.mac
        restored.load_state()
        self.assertEqual(restored.last, recorded)
        restored.mac = bytes.fromhex('020000000002')
        with self.assertRaisesRegex(ValueError, 'physical device'):
            restored.load_state()

    async def test_wol_retains_off_until_real_ssh_state(self):
        self.adapter.remember(False, 'ssh_shutdown')
        recorded = self.adapter.last.copy()
        self.adapter.context.reset_mock()
        udp = MagicMock()
        udp.__enter__.return_value = udp
        udp.sendto.return_value = 102
        with patch.object(module.socket, 'socket', return_value=udp):
            await self.adapter.execute('power', True)
        self.assertEqual(self.adapter.last, recorded)
        self.adapter.context.observe.assert_not_called()
        self.adapter.context.infer.assert_not_called()
        self.adapter.run = AsyncMock(return_value=types.SimpleNamespace(stdout='{"computer":"TEST-PC"}'))
        await self.adapter.observe()
        self.assertIs(self.adapter.last['value'], True)
        self.assertEqual(self.adapter.last['basis'], 'ssh')
        self.adapter.context.observe.assert_called_once()

    async def test_older_inflight_read_cannot_overwrite_shutdown(self):
        started, release = asyncio.Event(), asyncio.Event()

        async def run(script):
            if 'Get-CimInstance' in script:
                started.set()
                await release.wait()
                return types.SimpleNamespace(stdout='{"computer":"TEST-PC"}')

        self.adapter.run = run
        query = asyncio.create_task(self.adapter.observe())
        await started.wait()
        shutdown = asyncio.create_task(self.adapter.execute('power', False))
        await asyncio.sleep(0)
        self.assertTrue(shutdown.done(), 'shutdown waited for an older poll')
        self.assertIs(self.adapter.last['value'], False)
        release.set()
        await asyncio.gather(query, shutdown)
        self.assertIs(self.adapter.last['value'], False)
        self.assertEqual(self.adapter.last['basis'], 'ssh_shutdown')


if __name__ == '__main__':
    unittest.main()
