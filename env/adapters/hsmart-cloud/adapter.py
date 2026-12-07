"""H-Cat's explicitly selected OEM cloud source: power and nine fan gears."""
import asyncio
from datetime import datetime, timezone
import json
import math
import sys
from urllib.error import HTTPError
from urllib.parse import urlsplit

from mac_homekit import Adapter as BaseAdapter
from cloud import Cloud, retry_after, transient


PRODUCT_ID = 'isut31jyaabxnzkk'
SPEED_STEP = 100 / 9


class Adapter(BaseAdapter):
    @classmethod
    def describe(cls):
        return {'manufacturer': 'Honeywell', 'model': 'H-Cat', 'capabilities': [
            {'id': 'power', 'label': '電源', 'kind': 'boolean', 'writable': True,
             'value_labels': {'true': '開啟', 'false': '關閉'}},
            {'id': 'speed', 'label': '風速', 'kind': 'number', 'unit': '%',
             'min': 0, 'max': 100, 'step': SPEED_STEP, 'writable': True},
        ]}

    async def start(self, context):
        self.context = context
        self.config = context.config
        if context.device_key != self.config['device_id']:
            raise ValueError('device_key must match the authorized physical device ID')
        if self.config['product_id'] != PRODUCT_ID:
            raise ValueError('authorized product ID is not H-Cat')
        for key in ('poll_interval', 'timeout'):
            if self.config[key] <= 0:
                raise ValueError(key + ' must be positive')
        self.lock = asyncio.Lock()
        self.failure = None
        self.online = False
        self.cloud = Cloud(self.config)
        self.endpoint = self.cloud.endpoints[0]
        self.retry_at = 0
        self.read_failures = 0
        self.logged_failures = set()
        self.connected = False
        await self.refresh()
        context.task(self.poll())

    def log(self, event, **fields):
        print(json.dumps({'event': event, **fields}, ensure_ascii=False), file=sys.stderr, flush=True)

    def unavailable(self, error):
        for capability in ('power', 'speed'):
            self.context.unavailable(capability, str(error))

    def observe(self, snapshot):
        self.online = snapshot.get('cloudOnline') is True
        if not self.online:
            reason = ('H smart cloud reports device offline' if snapshot.get('cloudOnline') is False
                      else 'H smart cloud response has no device availability observation')
            self.unavailable(reason)
            return
        info = snapshot.get('dataPointInfo') or {}
        dps = info.get('dps') or {}
        # This is a new authenticated cloud observation, even when a DP last
        # changed days ago. An old DP timestamp must not outrank a later outage.
        received_at = datetime.now(timezone.utc).isoformat().replace('+00:00', 'Z')

        if isinstance(dps.get('1'), bool):
            self.context.observe('power', dps['1'], observed_at=received_at)
        else:
            self.context.unavailable('power', 'no boolean cloud observation for DPS 1', can_write=True)
        speed = dps.get('4')
        if isinstance(speed, str) and speed in tuple(str(n) for n in range(1, 10)):
            self.context.observe('speed', int(speed) * SPEED_STEP, observed_at=received_at)
        else:
            self.context.unavailable('speed', 'no cloud observation of fan gear 1–9 in DPS 4', can_write=True)

    def failed(self, error, endpoint, operation):
        recoverable = transient(error)
        self.online = False
        self.unavailable(self.cloud.error_text(error))
        delay = retry_after(error) if recoverable else None
        if recoverable:
            self.retry_at = asyncio.get_running_loop().time() + max(
                self.config['poll_interval'], delay or 0)
        else:
            self.failure = error
        signature = (endpoint, operation, self.cloud.error_text(error))
        if signature not in self.logged_failures:
            self.log('cloud_request_failed', endpoint=urlsplit(endpoint).hostname,
                     operation=operation, error=signature[2], recoverable=recoverable,
                     retry_in=max(self.config['poll_interval'], delay or 0) if recoverable else None,
                     command_outcome='unknown; not replayed' if operation == 'write' else None)
            self.logged_failures.add(signature)
        return delay

    async def read_status(self):
        """Called under the lock; transient failures invalidate state, not the worker."""
        if self.failure is not None:
            raise self.failure
        if asyncio.get_running_loop().time() < self.retry_at:
            return False
        routes = (self.endpoint,) + tuple(e for e in self.cloud.endpoints if e != self.endpoint)
        for endpoint in routes:
            try:
                snapshot = await asyncio.to_thread(self.cloud.read, endpoint=endpoint)
            except Exception as error:
                self.read_failures += 1
                delay = self.failed(error, endpoint, 'read')
                if not transient(error):
                    raise
                if delay is not None or isinstance(error, HTTPError) and error.code == 429:
                    # Respect a shared provider quota rather than hopping routes.
                    break
                continue
            self.endpoint = endpoint
            self.retry_at = 0
            self.observe(snapshot)
            if not self.connected or self.logged_failures:
                times = (snapshot.get('dataPointInfo') or {}).get('dpsTime') or {}
                self.log('cloud_read_recovered' if self.connected else 'cloud_read_connected',
                         endpoint=urlsplit(endpoint).hostname, failed_reads=self.read_failures,
                         cloud_online=snapshot.get('cloudOnline'),
                         received_at=datetime.now(timezone.utc).isoformat(),
                         provider_reported_at={dp: times.get(dp) for dp in ('1', '4')})
            self.connected = True
            self.read_failures = 0
            self.logged_failures.clear()
            return True
        return False

    async def refresh(self):
        async with self.lock:
            return await self.read_status()

    async def poll(self):
        while True:
            await asyncio.sleep(max(self.config['poll_interval'],
                                    self.retry_at - asyncio.get_running_loop().time()))
            await self.refresh()

    @staticmethod
    def command(capability, value):
        if capability == 'power' and isinstance(value, bool):
            return '1', value
        if (capability == 'speed' and not isinstance(value, bool)
                and isinstance(value, (float, int)) and math.isfinite(value) and 0 <= value <= 100):
            if value == 0:
                return '1', False
            return '4', str(max(1, min(9, math.floor(value * 9 / 100 + 0.5))))
        raise ValueError('unsupported H-Cat cloud command')

    async def execute(self, capability, value):
        dp, wire_value = self.command(capability, value)
        async with self.lock:
            if self.failure is not None:
                raise self.failure
            if not self.online:
                raise OSError('H smart cloud has no online device observation')
            try:
                # A new command uses the last verified route, exactly once.
                await asyncio.to_thread(self.cloud.write, dp, wire_value, endpoint=self.endpoint)
            except Exception as error:
                self.failed(error, self.endpoint, 'write')
                raise
            # ACK means accepted, never a value. If this read is temporarily
            # unavailable, polling recovers state without repeating the command.
            await self.read_status()
