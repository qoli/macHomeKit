"""PC power through WOL and authenticated, identity-checked Windows SSH.

Successful SSH shutdown infers off under the user's approved policy. Read
failures retain the preceding state; WOL waits for a real SSH on observation.
"""
import asyncio
import base64
import json
import os
from pathlib import Path
import socket
import tempfile

import asyncssh
from mac_homekit import Adapter as BaseAdapter, timestamp


def ps_literal(value):
    return "'" + value.replace("'", "''") + "'"


class Adapter(BaseAdapter):
    def __init__(self):
        self.last = None
        self.generation = 0
        self.command_in_progress = False

    @classmethod
    def describe(cls):
        return {'manufacturer': 'macHomeKit', 'model': 'WOL / Windows SSH',
                'capabilities': [{'id': 'power', 'label': '電源', 'kind': 'boolean', 'writable': True}]}

    async def start(self, context):
        self.context = context
        self.config = context.config
        self.mac = bytes.fromhex(self.config['mac'].replace(':', '').replace('-', ''))
        if len(self.mac) != 6 or context.device_key.lower().replace(':', '').replace('-', '') != self.mac.hex():
            raise ValueError('device_key must match the configured physical Ethernet MAC')
        for key in ('poll_interval', 'connect_timeout', 'command_timeout', 'wol_count'):
            if self.config[key] <= 0:
                raise ValueError(key + ' must be positive')
        if not self.config['known_hosts_file']:
            raise ValueError('pinned known_hosts_file is required')
        self.state_file = Path(self.config['state_file'])
        self.load_state()
        self.retain('等待新的 SSH 電源狀態')
        context.task(self.poll())

    def load_state(self):
        if not self.state_file.exists():
            return
        state = json.loads(self.state_file.read_text())
        if (state['schema_version'] != 1 or state['device_key'] != self.mac.hex()
                or not isinstance(state['value'], bool)):
            raise ValueError('persisted PC power state does not match the physical device')
        self.last = state

    def remember(self, value, basis):
        state = {'schema_version': 1, 'device_key': self.mac.hex(), 'value': value,
                 'basis': basis, 'updated_at': timestamp()}
        self.state_file.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(mode='w', dir=self.state_file.parent, delete=False) as f:
            temporary = Path(f.name)
            try:
                json.dump(state, f)
                f.close()
                os.replace(temporary, self.state_file)
            finally:
                temporary.unlink(missing_ok=True)
        self.last = state
        if basis == 'ssh':
            self.context.observe('power', value, observed_at=state['updated_at'])
        else:
            self.context.infer('power', value, observed_at=state['updated_at'])

    def retain(self, reason):
        if self.last is None:
            self.context.unavailable('power', reason, can_write=True)
        else:
            self.context.infer('power', self.last['value'], observed_at=self.last['updated_at'], reason=reason)

    def identity_guard(self):
        hostname = ps_literal(self.config['expected_hostname'])
        mac = ps_literal('-'.join(f'{b:02X}' for b in self.mac))
        return f"""$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
if ($env:COMPUTERNAME -ine {hostname}) {{ throw 'PC hostname identity mismatch' }}
if (-not (Get-NetAdapter -Physical | Where-Object {{ $_.MacAddress -ieq {mac} }})) {{ throw 'PC Ethernet identity mismatch' }}
"""

    async def run(self, script):
        encoded = base64.b64encode((self.identity_guard() + script).encode('utf-16le')).decode('ascii')
        async with asyncssh.connect(
                self.config['host'], port=self.config['ssh_port'],
                username=self.config['username'], password=self.config['password'],
                known_hosts=self.config['known_hosts_file'], client_keys=[], agent_path=None,
                config=None, connect_timeout=self.config['connect_timeout']) as connection:
            return await connection.run(
                'powershell.exe -NoLogo -NoProfile -NonInteractive -EncodedCommand ' + encoded,
                check=True, timeout=self.config['command_timeout'])

    async def observe(self):
        if self.command_in_progress:
            return
        generation = self.generation
        try:
            result = await self.run("[ordered]@{computer=$env:COMPUTERNAME;boot=(Get-CimInstance Win32_OperatingSystem).LastBootUpTime.ToUniversalTime().ToString('o')} | ConvertTo-Json -Compress")
            identity = json.loads(result.stdout.lstrip('\ufeff'))
            if identity['computer'].casefold() != self.config['expected_hostname'].casefold():
                raise ValueError('authenticated PC identity mismatch')
        except (asyncssh.PermissionDenied, asyncssh.HostKeyNotVerifiable):
            raise
        except (OSError, TimeoutError, asyncssh.ConnectionLost, asyncssh.DisconnectError,
                json.JSONDecodeError) as error:
            if generation == self.generation:
                self.retain(f'未取得新的 PC 電源狀態：{type(error).__name__}: {error}')
        else:
            if generation == self.generation:
                self.remember(True, 'ssh')

    async def poll(self):
        while True:
            await self.observe()
            await asyncio.sleep(self.config['poll_interval'])

    async def execute(self, capability, value):
        if capability != 'power' or not isinstance(value, bool):
            raise ValueError('expected power boolean')
        if value:
            packet = b'\xff' * 6 + self.mac * 16
            with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as udp:
                udp.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
                for index in range(self.config['wol_count']):
                    if udp.sendto(packet, (self.config['broadcast'], self.config['wol_port'])) != len(packet):
                        raise OSError('incomplete WOL magic packet')
                    if index + 1 < self.config['wol_count']:
                        await asyncio.sleep(self.config['wol_interval'])
        else:
            # Retire older reads without making Home wait for their timeout.
            self.generation += 1
            self.command_in_progress = True
            try:
                await self.run("& \"$env:SystemRoot\\System32\\shutdown.exe\" /s /t 0\nif ($LASTEXITCODE -ne 0) { throw \"shutdown.exe exit code $LASTEXITCODE\" }")
                self.remember(False, 'ssh_shutdown')
            finally:
                self.command_in_progress = False
