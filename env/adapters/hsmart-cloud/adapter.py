"""H-Cat's explicitly selected OEM cloud source: power and nine fan gears."""
import asyncio
from datetime import datetime, timezone
import math

from mac_homekit import Adapter as BaseAdapter
from cloud import Cloud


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
        await self.refresh()
        context.task(self.poll())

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
        times = info.get('dpsTime') or {}

        def report_time(dp):
            value = times.get(dp)
            if type(value) in (int, float):
                return datetime.fromtimestamp(value / 1000, timezone.utc).isoformat().replace('+00:00', 'Z')
            return None  # SDK records receipt of this real cloud read when no report time is supplied.

        if isinstance(dps.get('1'), bool):
            self.context.observe('power', dps['1'], observed_at=report_time('1'))
        else:
            self.context.unavailable('power', 'no boolean cloud observation for DPS 1', can_write=True)
        speed = dps.get('4')
        if isinstance(speed, str) and speed in tuple(str(n) for n in range(1, 10)):
            self.context.observe('speed', int(speed) * SPEED_STEP, observed_at=report_time('4'))
        else:
            self.context.unavailable('speed', 'no cloud observation of fan gear 1–9 in DPS 4', can_write=True)

    async def refresh(self):
        async with self.lock:
            if self.failure is not None:
                raise self.failure
            try:
                snapshot = await asyncio.to_thread(self.cloud.read)
                self.observe(snapshot)
            except Exception as error:
                self.failure = error
                self.unavailable(error)
                raise

    async def poll(self):
        while True:
            await asyncio.sleep(self.config['poll_interval'])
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

    def write_and_read(self, dp, value):
        self.cloud.write(dp, value)
        # The response only accepts a command. A separate read supplies state.
        return self.cloud.read()

    async def execute(self, capability, value):
        dp, wire_value = self.command(capability, value)
        async with self.lock:
            if self.failure is not None:
                raise self.failure
            if not self.online:
                raise OSError('H smart cloud has no online device observation')
            try:
                snapshot = await asyncio.to_thread(self.write_and_read, dp, wire_value)
                self.observe(snapshot)
            except Exception as error:
                self.failure = error
                self.unavailable(error)
                raise
