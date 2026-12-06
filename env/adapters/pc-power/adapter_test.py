import asyncio
import importlib.util
import json
import sys
import tempfile
from pathlib import Path
import types
import unittest
from unittest.mock import AsyncMock, MagicMock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[3] / 'internal/adapters/python'))

from mac_homekit import Context

fake_ssh = types.ModuleType('asyncssh')
fake_ssh.DisconnectError = type('DisconnectError', (Exception,), {})
fake_ssh.ConnectionLost = type('ConnectionLost', (fake_ssh.DisconnectError,), {})
fake_ssh.PermissionDenied = type('PermissionDenied', (fake_ssh.DisconnectError,), {})
fake_ssh.HostKeyNotVerifiable = type('HostKeyNotVerifiable', (fake_ssh.DisconnectError,), {})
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

    def ssh_reply(self):
        return types.SimpleNamespace(stdout='{"computer":"TEST-PC","boot":"2026-12-05T10:00:00Z"}')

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

    async def test_unreachable_ssh_infers_off_and_preserves_error(self):
        for error in (TimeoutError('connection deadline'),
                      module.socket.gaierror(8, 'name resolution failed'),
                      ConnectionRefusedError('connection refused'),
                      fake_ssh.ConnectionLost('connection lost'),
                      fake_ssh.DisconnectError('disconnected')):
            with self.subTest(error=type(error).__name__):
                self.adapter.context.reset_mock()
                self.adapter.run = AsyncMock(side_effect=error)
                await self.adapter.observe()
                self.adapter.context.infer.assert_called_once()
                call = self.adapter.context.infer.call_args
                self.assertEqual(call.args, ('power', False))
                self.assertIn(type(error).__name__, call.kwargs['reason'])
                self.assertIn(str(error), call.kwargs['reason'])
                self.adapter.context.observe.assert_not_called()
                self.adapter.context.unavailable.assert_not_called()

    async def test_timeout_after_real_on_publishes_fresh_inferred_off(self):
        messages = []
        self.adapter.context = Context({}, 'test', self.adapter.describe(), messages.append, self.fail)
        self.adapter.run = AsyncMock(return_value=self.ssh_reply())
        await self.adapter.observe()
        on = messages[-1]['observation']
        self.assertIs(on['value'], True)
        self.assertNotIn('inferred', on)
        self.adapter.run.side_effect = TimeoutError('connection deadline')
        await self.adapter.observe()
        off = messages[-1]['observation']
        self.assertIs(off['value'], False)
        self.assertTrue(off['available'])
        self.assertTrue(off['can_write'])
        self.assertTrue(off['inferred'])
        self.assertNotEqual(off['updated_at'], on['updated_at'])
        self.assertIn('TimeoutError: connection deadline', off['error'])
        self.adapter.run.side_effect = None
        await self.adapter.observe()
        self.assertIs(messages[-1]['observation']['value'], True)
        self.assertNotIn('inferred', messages[-1]['observation'])
        self.assertNotIn('error', messages[-1]['observation'])

    async def test_shutdown_then_late_ssh_reply_then_timeout_does_not_stick_on(self):
        self.adapter.run = AsyncMock(return_value=self.ssh_reply())
        await self.adapter.execute('power', False)
        await self.adapter.observe()
        self.adapter.context.observe.assert_called_once_with('power', True)
        self.adapter.context.reset_mock()
        self.adapter.run.side_effect = TimeoutError('PC shut down')
        await self.adapter.observe()
        self.assertEqual(self.adapter.context.infer.call_args.args, ('power', False))
        self.adapter.context.observe.assert_not_called()

    async def test_empty_ssh_reply_is_unknown_with_wol_available(self):
        self.adapter.run = AsyncMock(return_value=types.SimpleNamespace(stdout=''))
        await self.adapter.observe()
        self.adapter.context.unavailable.assert_called_once()
        self.assertTrue(self.adapter.context.unavailable.call_args.kwargs['can_write'])
        self.assertIn('JSONDecodeError', self.adapter.context.unavailable.call_args.args[1])
        self.adapter.context.observe.assert_not_called()
        self.adapter.context.infer.assert_not_called()

    async def test_identity_and_authorization_errors_are_not_offline(self):
        for error in (fake_ssh.HostKeyNotVerifiable('host key changed'),
                      fake_ssh.PermissionDenied('invalid credentials'),
                      RuntimeError('remote command failed')):
            with self.subTest(error=type(error).__name__):
                self.adapter.run = AsyncMock(side_effect=error)
                with self.assertRaises(type(error)):
                    await self.adapter.observe()
                self.adapter.context.unavailable.assert_not_called()
                self.adapter.context.infer.assert_not_called()
        guard = self.adapter.identity_guard()
        self.assertIn('TEST-PC', guard)
        self.assertIn('02-00-00-00-00-01', guard)
        self.adapter.run = AsyncMock(return_value=types.SimpleNamespace(stdout='{"computer":"OTHER-PC"}'))
        with self.assertRaisesRegex(ValueError, 'identity mismatch'):
            await self.adapter.observe()
        self.adapter.context.infer.assert_not_called()

    async def test_shutdown_failure_is_reported_without_retry(self):
        self.adapter.run = AsyncMock(side_effect=RuntimeError('shutdown rejected'))
        with self.assertRaisesRegex(RuntimeError, 'shutdown rejected'):
            await self.adapter.execute('power', False)
        self.adapter.run.assert_awaited_once()
        self.adapter.context.observe.assert_not_called()
        self.adapter.context.infer.assert_not_called()
        self.assertFalse(self.adapter.command_in_progress)

    async def test_successful_shutdown_infers_off(self):
        self.adapter.run = AsyncMock()
        await self.adapter.execute('power', False)
        self.adapter.run.assert_awaited_once()
        self.adapter.context.infer.assert_called_once_with('power', False)
        self.adapter.context.observe.assert_not_called()
        self.assertFalse(self.adapter.command_in_progress)

    async def test_start_ignores_legacy_persisted_on_state(self):
        with tempfile.TemporaryDirectory() as folder:
            state_file = Path(folder) / 'power.json'
            legacy = {'schema_version': 1, 'device_key': self.adapter.mac.hex(), 'value': True,
                      'basis': 'ssh', 'updated_at': '2026-12-05T10:00:00Z'}
            state_file.write_text(json.dumps(legacy))
            context = self.adapter.context
            context.config = dict(self.adapter.config, mac='02:00:00:00:00:01', poll_interval=5,
                                  connect_timeout=15, command_timeout=15,
                                  known_hosts_file='test-known-hosts', state_file=str(state_file))
            context.device_key = '02:00:00:00:00:01'
            context.task.side_effect = lambda coroutine: coroutine.close()
            await self.adapter.start(context)
            context.observe.assert_not_called()
            context.infer.assert_not_called()
            context.unavailable.assert_called_once_with('power', '等待新的 SSH 電源狀態', can_write=True)
            self.assertEqual(json.loads(state_file.read_text()), legacy)

    async def test_older_inflight_read_cannot_overwrite_shutdown(self):
        started, release = asyncio.Event(), asyncio.Event()

        async def run(script):
            if 'Get-CimInstance' in script:
                started.set()
                await release.wait()
            return self.ssh_reply()

        self.adapter.run = run
        query = asyncio.create_task(self.adapter.observe())
        await started.wait()
        shutdown = asyncio.create_task(self.adapter.execute('power', False))
        await asyncio.sleep(0)
        self.assertTrue(shutdown.done(), 'shutdown waited for an older poll')
        self.adapter.context.infer.assert_called_once_with('power', False)
        release.set()
        await asyncio.gather(query, shutdown)
        self.adapter.context.observe.assert_not_called()
        self.adapter.context.infer.assert_called_once_with('power', False)

    async def test_poll_does_not_start_during_shutdown(self):
        self.adapter.command_in_progress = True
        self.adapter.run = AsyncMock()
        await self.adapter.observe()
        self.adapter.run.assert_not_called()
        self.adapter.context.observe.assert_not_called()
        self.adapter.context.infer.assert_not_called()


if __name__ == '__main__':
    unittest.main()
