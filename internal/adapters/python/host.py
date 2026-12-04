"""Framework-owned JSON-lines host. Adapter print/log output is stderr."""
import argparse
import asyncio
import importlib.util
import inspect
import json
from pathlib import Path
import signal
import sys
import traceback

from mac_homekit import Context, validate_value

PROTOCOL_VERSION = 1
protocol_output = sys.stdout
sys.stdout = sys.stderr


def emit(message):
    message = {'protocol_version': PROTOCOL_VERSION, **message}
    protocol_output.write(json.dumps(message, ensure_ascii=False, allow_nan=False) + '\n')
    protocol_output.flush()


async def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--entrypoint', required=True)
    parser.add_argument('--describe', action='store_true')
    args = parser.parse_args()
    path = Path(args.entrypoint).resolve()
    sys.path.insert(0, str(path.parent))
    spec = importlib.util.spec_from_file_location('device_adapter', path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    description = module.Adapter.describe()
    if inspect.isawaitable(description):
        description = await description
    if args.describe:
        protocol_output.write(json.dumps(description, ensure_ascii=False, allow_nan=False) + '\n')
        protocol_output.flush()
        return

    loop = asyncio.get_running_loop()
    reader = asyncio.StreamReader()
    pipe, _ = await loop.connect_read_pipe(lambda: asyncio.StreamReaderProtocol(reader), sys.stdin)
    stopped = asyncio.Event()
    failure = []
    def failed(error):
        failure.append(error)
        stopped.set()
    for sig in (signal.SIGTERM, signal.SIGINT):
        loop.add_signal_handler(sig, stopped.set)
    adapter = None
    context = None
    requests = set()
    command_lock = asyncio.Lock()
    specs = {c['id']: c for c in description['capabilities']}

    async def execute(request):
        try:
            async with command_lock:
                if request['method'] != 'execute':
                    raise ValueError('unsupported method: ' + request['method'])
                command = request['params']
                capability = command['capability']
                metadata = specs[capability]
                if not metadata.get('writable', False):
                    raise ValueError('capability is read-only')
                validate_value(metadata, command['value'])
                await adapter.execute(capability, command['value'])
            emit({'id': request['id'], 'result': {'accepted': True}})
        except Exception as error:
            traceback.print_exc(file=sys.stderr)
            emit({'id': request['id'], 'error': f'{type(error).__name__}: {error}'})

    async def read_requests():
        while line := await reader.readline():
            request = json.loads(line)
            if request.get('protocol_version') != PROTOCOL_VERSION:
                raise ValueError('unsupported Python IPC protocol_version')
            task = asyncio.create_task(execute(request))
            requests.add(task)
            task.add_done_callback(requests.discard)
        stopped.set()

    try:
        first = await reader.readline()
        if not first:
            return
        request = json.loads(first)
        if request.get('protocol_version') != PROTOCOL_VERSION or request.get('method') != 'initialize':
            raise ValueError('first request must initialize protocol version 1')
        params = request['params']
        context = Context(params['config'], params['device_key'], description, emit, failed)
        adapter = module.Adapter()
        await adapter.start(context)
        emit({'event': 'ready', 'description': description})
        task = asyncio.create_task(read_requests())
        def reader_done(done):
            if not done.cancelled() and done.exception() is not None:
                failed(done.exception())
        task.add_done_callback(reader_done)
        await stopped.wait()
        task.cancel()
        await asyncio.gather(task, return_exceptions=True)
        if failure:
            raise failure[0]
    finally:
        for task in requests:
            task.cancel()
        await asyncio.gather(*requests, return_exceptions=True)
        if context is not None:
            await context.close()
        if adapter is not None:
            await adapter.stop()
        pipe.close()


if __name__ == '__main__':
    try:
        asyncio.run(main())
    except Exception as error:
        traceback.print_exc(file=sys.stderr)
        emit({'event': 'fatal', 'error': f'{type(error).__name__}: {error}'})
        sys.exit(1)
