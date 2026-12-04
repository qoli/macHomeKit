import asyncio
import sys
from pathlib import Path
import unittest

sys.path.insert(0, str(Path(__file__).parent / 'python'))
from mac_homekit import Context


class ContextTest(unittest.IsolatedAsyncioTestCase):
    def setUp(self):
        self.packets = []
        self.failures = []
        self.context = Context({}, 'physical-device', {'capabilities': [
            {'id': 'power', 'kind': 'boolean', 'writable': True},
            {'id': 'number', 'kind': 'number', 'writable': False},
            {'id': 'button', 'kind': 'event', 'writable': False},
        ]}, self.packets.append, self.failures.append)

    async def test_false_zero_unknown_and_events_remain_distinct(self):
        self.context.observe('power', False)
        self.context.observe('number', 0)
        self.context.unavailable('power', 'PC unreachable', can_write=True)
        self.assertIs(self.packets[0]['observation']['value'], False)
        self.assertEqual(self.packets[1]['observation']['value'], 0)
        self.assertNotIn('value', self.packets[2]['observation'])
        self.assertTrue(self.packets[2]['observation']['can_write'])
        for _ in range(100):
            self.context.event('button', 0)
        self.assertEqual(len(self.packets), 103)
        with self.assertRaises(ValueError):
            self.context.observe('number', True)
        with self.assertRaises(ValueError):
            self.context.observe('number', float('nan'))
        with self.assertRaises(ValueError):
            self.context.observe('button', 0)

    async def test_background_failure_is_visible_and_tasks_are_cancelled(self):
        async def broken():
            raise RuntimeError('transport failed')
        task = self.context.task(broken())
        await asyncio.gather(task, return_exceptions=True)
        await asyncio.sleep(0)
        self.assertEqual(str(self.failures[0]), 'transport failed')
        sleeping = self.context.task(asyncio.Event().wait())
        await self.context.close()
        self.assertTrue(sleeping.cancelled())

    async def test_approved_inference_keeps_its_basis_time_and_reason(self):
        at = '2026-12-04T00:00:00Z'
        self.context.infer('power', False, observed_at=at, reason='retained after timeout')
        inferred = self.packets[-1]['observation']
        self.assertIs(inferred['value'], False)
        self.assertTrue(inferred['inferred'])
        self.assertTrue(inferred['available'])
        self.assertEqual(inferred['updated_at'], at)
        self.assertEqual(inferred['error'], 'retained after timeout')
        self.context.observe('power', True)
        self.assertNotIn('inferred', self.packets[-1]['observation'])
        self.assertNotIn('error', self.packets[-1]['observation'])


if __name__ == '__main__':
    unittest.main()
