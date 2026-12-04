"""Device adapter SDK. Transport and physical observations belong to the adapter."""
import asyncio
from datetime import datetime, timezone
import math


class Adapter:
    @classmethod
    def describe(cls):
        raise NotImplementedError

    async def start(self, context):
        raise NotImplementedError

    async def execute(self, capability, value):
        raise NotImplementedError

    async def stop(self):
        pass


def timestamp():
    return datetime.now(timezone.utc).isoformat().replace('+00:00', 'Z')


def validate_value(spec, value):
    kind = spec['kind']
    if kind == 'boolean' and not isinstance(value, bool):
        raise ValueError('expected boolean')
    if kind == 'action' and value is not None and not isinstance(value, bool):
        raise ValueError('expected action boolean')
    if kind == 'number':
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
            raise ValueError('expected finite number')
        if 'min' in spec and value < spec['min'] or 'max' in spec and value > spec['max']:
            raise ValueError('number is outside supported range')
    if kind in ('enum', 'enum_action') and not (kind == 'enum_action' and value is None):
        if value not in spec['options']:
            raise ValueError('unsupported enum value')


class Context:
    def __init__(self, config, device_key, description, emit, failed):
        self.config = config
        self.device_key = device_key
        self._specs = {c['id']: c for c in description['capabilities']}
        self._emit = emit
        self._failed = failed
        self._tasks = set()

    def observe(self, capability, value, *, can_write=None, observed_at=None):
        self._value(capability, value, can_write=can_write, observed_at=observed_at)

    def infer(self, capability, value, *, can_write=None, observed_at=None, reason=None):
        """Publish a value under an explicitly approved device inference policy."""
        self._value(capability, value, can_write=can_write, observed_at=observed_at,
                    inferred=True, reason=reason)

    def _value(self, capability, value, *, can_write, observed_at, inferred=False, reason=None):
        spec = self._specs[capability]
        if spec['kind'] == 'event':
            raise ValueError('use context.event for new button events')
        validate_value(spec, value)
        writable = spec.get('writable', False) if can_write is None else can_write
        if not isinstance(writable, bool) or writable and not spec.get('writable', False):
            raise ValueError('capability is not writable')
        observation = {'available': True, 'can_write': writable,
                       'value': value, 'updated_at': observed_at or timestamp()}
        if inferred:
            observation['inferred'] = True
        if reason:
            observation['error'] = str(reason)
        self._emit({'event': 'observation', 'capability': capability, 'observation': observation})

    def unavailable(self, capability, error, *, can_write=False):
        spec = self._specs[capability]
        if not isinstance(can_write, bool) or can_write and not spec.get('writable', False):
            raise ValueError('capability is not writable')
        if not error:
            raise ValueError('unavailable observation needs a reason')
        self._emit({'event': 'observation', 'capability': capability,
                    'observation': {'available': False, 'can_write': can_write,
                                    'error': str(error), 'updated_at': timestamp()}})

    def event(self, capability, value, *, observed_at=None):
        if self._specs[capability]['kind'] != 'event' or type(value) is not int or value not in (0, 1, 2):
            raise ValueError('button event requires event capability and 0/1/2')
        self._emit({'event': 'button', 'capability': capability, 'value': value,
                    'timestamp': observed_at or timestamp()})

    def task(self, coroutine):
        task = asyncio.create_task(coroutine)
        self._tasks.add(task)
        def completed(done):
            self._tasks.discard(done)
            if not done.cancelled() and done.exception() is not None:
                self._failed(done.exception())
        task.add_done_callback(completed)
        return task

    async def close(self):
        tasks = list(self._tasks)
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
