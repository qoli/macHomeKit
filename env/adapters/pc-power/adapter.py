"""PC power through WOL and authenticated, identity-checked Windows SSH.

Successful SSH reads observe on; unreachable SSH infers off under the user's
approved policy. WOL waits for a real SSH on observation, never a cached value.
"""
import asyncio
import base64
import json
import socket

import asyncssh
from mac_homekit import Adapter as BaseAdapter


def ps_literal(value):
    return "'" + value.replace("'", "''") + "'"


class Adapter(BaseAdapter):
    def __init__(self):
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
        context.unavailable('power', '等待新的 SSH 電源狀態', can_write=True)
        context.task(self.poll())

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
        except (OSError, TimeoutError, asyncssh.ConnectionLost, asyncssh.DisconnectError) as error:
            if generation == self.generation:
                self.context.infer('power', False, reason=f'SSH 無法連線，推導 PC 已關閉：{type(error).__name__}: {error}')
        except json.JSONDecodeError as error:
            if generation == self.generation:
                self.context.unavailable('power', f'PC SSH 回覆格式錯誤：{type(error).__name__}: {error}', can_write=True)
        else:
            if generation == self.generation:
                self.context.observe('power', True)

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
                self.context.infer('power', False)
            finally:
                self.command_in_progress = False
