"""Private HA integration runtime. stdout is a JSON protocol; logs go to stderr."""
import argparse
import asyncio
import json
import logging
import os
from pathlib import Path
import signal
import sys
import traceback
import re
import html

class OAuthLogFilter(logging.Filter):
    """Keep upstream configuration-flow logs without recording OAuth secrets."""
    def filter(self, record):
        if record.msg == 'webhook code: %s':
            record.msg, record.args = 'OAuth callback code received [redacted]', ()
        elif record.msg == 'async_step_oauth, oauth_url: %s':
            record.msg, record.args = 'Xiaomi OAuth authorization URL created [query redacted]', ()
        elif record.msg == 'get_homeinfos response: %s':
            record.msg, record.args = 'Xiaomi home and device inventory received [credentials redacted]', ()
        return True

def emit(value):
    print(json.dumps(value, ensure_ascii=False, default=str), flush=True)

def registry_device(device, child_type):
    """Serialize HA's ordinary/child variants without deprecated field access."""
    data = {'id': device.id, 'name': device.name_by_user or device.name}
    if isinstance(device, child_type):
        data['parent_device_id'] = device.parent_device_id
    else:
        data.update(manufacturer=device.manufacturer, model=device.model)
    return data

def serialize_entity(state, light=None):
    """Keep an off light's reported settings, which HA hides in state attributes."""
    data = dict(state.as_dict())
    if state.domain != 'light' or state.state != 'off' or light is None:
        return data
    if not light.available or light.is_on is not False:
        return data
    attributes = dict(data['attributes'])
    mode = light.color_mode
    attributes['color_mode'] = mode
    if 'brightness' in attributes:
        attributes['brightness'] = light.brightness
    if 'color_temp_kelvin' in attributes and mode == 'color_temp':
        attributes['color_temp_kelvin'] = light.color_temp_kelvin
    if mode is not None:
        # Use the pinned HA conversion used by LightEntity for an on light.
        # None remains missing; no cache, command value or default is substituted.
        attributes.update(light._light_internal_convert_color(mode))
    data['attributes'] = attributes
    data['last_updated'] = state.last_reported.isoformat()
    return data

def flow_metadata(result):
    """Expose flow progress without configuration data or options values."""
    data = {k: v for k, v in result.items() if k not in ('result', 'data', 'context', 'data_schema')}
    entry = result.get('result')
    # Config flows return a ConfigEntry; options flows return an options dict.
    if entry is not None and not isinstance(entry, dict):
        data['entry_id'] = entry.entry_id
        data['entry_state'] = str(entry.state)
        data['entry_reason'] = entry.reason
    return data


async def options_flow(hass, method, params):
    """Use the existing entry's upstream options manager, without reauthorization."""
    manager = hass.config_entries.options
    if method == 'options.start':
        return await manager.async_init(params['entry_id'])
    if method == 'options.configure':
        return await manager.async_configure(params['flow_id'], params.get('data'))
    if method == 'options.abort':
        manager.async_abort(params['flow_id'])
        return {'aborted': True}
    raise ValueError(f'Unknown options method: {method}')


async def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--config', required=True)
    args = parser.parse_args()
    logging.basicConfig(level=logging.INFO, stream=sys.stderr,
                        format='%(asctime)s %(levelname)s [%(name)s] %(message)s')
    logging.getLogger('aiohttp.access').setLevel(logging.WARNING)
    logging.getLogger('custom_components.xiaomi_home.config_flow').addFilter(OAuthLogFilter())
    from homeassistant import bootstrap, config_entries, core, loader
    from homeassistant.const import EVENT_STATE_CHANGED, __version__
    from homeassistant.helpers import config_validation as cv
    from homeassistant.helpers.event import async_track_state_report_event
    from homeassistant.components.light import DATA_COMPONENT as LIGHT_COMPONENT
    from homeassistant.setup import async_setup_component
    from homeassistant.components import zeroconf, ssdp
    from homeassistant.components.http.config import (
        HTTP_STORAGE_SCHEMA, async_get_and_load_store,
    )
    import probatio
    import imageio_ffmpeg

    config_dir = Path(args.config)
    config_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
    from webos import install as install_webos, serialize_connection
    webos_reporter = None

    def report_webos_connection(host):
        if webos_reporter is not None:
            webos_reporter(host)

    install_webos(config_dir / 'webostv.json', report_webos_connection)
    from homeassistant.components.media_player import DATA_COMPONENT as MEDIA_COMPONENT
    from homeassistant.components.webostv.media_player import LgWebOSMediaPlayerEntity
    hass = core.HomeAssistant(str(config_dir))
    loader.async_setup(hass)
    config = {
        'homeassistant': {'name': 'macHomeKit', 'country': 'CN', 'language': 'zh-Hant',
                          'time_zone': 'Asia/Shanghai', 'unit_system': 'metric',
                          'internal_url': 'http://homeassistant.local:8123'},
        'ffmpeg': {'ffmpeg_bin': imageio_ffmpeg.get_ffmpeg_exe()},
        'persistent_notification': {}, 'zeroconf': {},
    }
    # This is an integration host, with explicit Xiaomi and LG webOS provider profiles.
    # The full HA bootstrap adds frontend/helpers and discovery for every provider.
    # Keep the real HA registries, config entries, services and dependency setup,
    # but load only this profile. This adapter targets the pinned HA Core version.
    providers = {'xiaomi_home', 'webostv'}
    all_zeroconf = zeroconf.async_get_zeroconf
    all_homekit = zeroconf.async_get_homekit
    all_ssdp = ssdp.async_get_ssdp

    async def provider_ssdp(host):
        return {domain: matches for domain, matches in (await all_ssdp(host)).items()
                if domain in providers}

    async def provider_zeroconf(host):
        matches = await all_zeroconf(host)
        return {service: selected for service, items in matches.items()
                if (selected := [item for item in items if item['domain'] in providers])}

    async def provider_homekit(host):
        return {model: match for model, match in (await all_homekit(host)).items()
                if match.domain in providers}

    zeroconf.async_get_zeroconf = provider_zeroconf
    zeroconf.async_get_homekit = provider_homekit
    ssdp.async_get_ssdp = provider_ssdp
    hass.config_entries = config_entries.ConfigEntries(hass, config)
    await loader.async_get_custom_components(hass)
    if not await bootstrap.async_load_base_functionality(hass):
        raise RuntimeError('HA registries failed to initialize; see runtime.log')
    for domain in sorted(bootstrap.CORE_INTEGRATIONS):
        if not await async_setup_component(hass, domain, config):
            raise RuntimeError(f'HA core integration failed: {domain}')
    await bootstrap.async_process_ha_core_config(hass, config['homeassistant'])
    # HA 2026.12 owns HTTP configuration in storage, rather than configuration
    # dictionaries. Stage this host's private listener through that API and
    # confirm it after successful startup, so the unconfirmed trial cannot
    # revert to HA's default port five minutes later.
    http_store = await async_get_and_load_store(hass)
    await http_store.async_set_pending(HTTP_STORAGE_SCHEMA({
        'server_host': ['127.0.0.1'], 'server_port': 18123,
        'use_x_forwarded_for': True, 'trusted_proxies': ['127.0.0.1/32'],
    }))
    await http_store.async_mark_yaml_migration_done()
    for domain in ('http', 'webhook', 'ffmpeg', 'zeroconf', 'xiaomi_home', 'webostv'):
        if not await async_setup_component(hass, domain, config):
            raise RuntimeError(f'Required integration failed: {domain}; see runtime.log')
    required = {'http', 'webhook', 'persistent_notification', 'zeroconf', 'ffmpeg', 'xiaomi_home', 'webostv', 'ssdp'}
    missing = required - hass.config.components
    if missing:
        raise RuntimeError(f'Required integrations did not load: {sorted(missing)}')
    await hass.async_start()
    if hass.http.server_host != ['127.0.0.1'] or hass.http.server_port != 18123:
        raise RuntimeError('HA HTTP listener differs from the required private address')
    if http_store.pending is not None:
        await http_store.async_promote_pending()
    logging.info('HA private HTTP configuration confirmed at 127.0.0.1:18123')
    stop = asyncio.Event()
    loop = asyncio.get_running_loop()
    for sig in (signal.SIGTERM, signal.SIGINT):
        loop.add_signal_handler(sig, stop.set)

    def entity(state):
        component = hass.data.get(LIGHT_COMPONENT) if state.domain == 'light' else None
        light = component.get_entity(state.entity_id) if component else None
        data = serialize_entity(state, light)
        if state.domain == 'media_player':
            component = hass.data.get(MEDIA_COMPONENT)
            player = component.get_entity(state.entity_id) if component else None
            if isinstance(player, LgWebOSMediaPlayerEntity):
                data = serialize_connection(data, player)
        return data

    def webos_reporter(host):
        component = hass.data.get(MEDIA_COMPONENT)
        if component is None:
            return
        for state in hass.states.async_all('media_player'):
            player = component.get_entity(state.entity_id)
            if isinstance(player, LgWebOSMediaPlayerEntity) and player.coordinator.client.host == host:
                emit({'event': 'state', 'entity_id': state.entity_id, 'state': entity(state)})

    light_report_listeners = {}

    @core.callback
    def light_reported(event):
        state = event.data['new_state']
        if state.state == 'off':
            emit({'event': 'state', 'entity_id': state.entity_id, 'state': entity(state)})

    def watch_light(entity_id):
        if entity_id.startswith('light.') and entity_id not in light_report_listeners:
            light_report_listeners[entity_id] = async_track_state_report_event(hass, entity_id, light_reported)

    @core.callback
    def changed(event):
        state = event.data.get('new_state')
        if state is not None:
            watch_light(state.entity_id)
        elif cancel := light_report_listeners.pop(event.data['entity_id'], None):
            cancel()
        emit({'event': 'state', 'entity_id': event.data['entity_id'],
              'state': entity(state) if state else None})
    hass.bus.async_listen(EVENT_STATE_CHANGED, changed)
    # Off-state property reports can leave HA's hidden state attributes unchanged.
    for state in hass.states.async_all('light'):
        watch_light(state.entity_id)

    def flow_result(result, *, options=False):
        data = flow_metadata(result)
        schema = result.get('data_schema')
        if schema is not None:
            # Existing community integrations may still use voluptuous schemas.
            import voluptuous as vol
            if isinstance(schema, probatio.Schema):
                data['data_schema'] = probatio.to_field_list(schema, custom_serializer=cv.custom_serializer)
            elif isinstance(schema, vol.Schema):
                from voluptuous_serialize import convert, UNSUPPORTED

                def legacy_serializer(value):
                    result = cv.custom_serializer(value)
                    return UNSUPPORTED if result is probatio.UNSUPPORTED else result

                data['data_schema'] = convert(schema, custom_serializer=legacy_serializer)
            else:
                raise TypeError(f'Unsupported configuration schema: {type(schema).__name__}')
        domain = result.get('handler')
        if isinstance(domain, (list, tuple)):
            domain = domain[0]
        if options and domain:
            entry = hass.config_entries.async_get_entry(domain)
            domain = entry.domain if entry else None
        integration = loader.async_get_loaded_integration(hass, domain) if domain else None
        translation_path = Path(integration.file_path) / 'translations' / 'zh-Hant.json' if integration else None
        if translation_path is not None and translation_path.exists():
            translation = json.loads(translation_path.read_text()).get('options' if options else 'config', {})
            step = translation.get('step', {}).get(result.get('step_id'), {})
            data['ui'] = {'title': step.get('title'), 'description': step.get('description'),
                          'labels': step.get('data', {}), 'errors': translation.get('error', {})}
        links = []
        for value in (result.get('description_placeholders') or {}).values():
            if isinstance(value, str):
                links.extend(html.unescape(u) for u in re.findall(r'https?://[^\s\]"\)>]+', value))
        data['links'] = list(dict.fromkeys(links))
        return data

    async def call(method, params):
        if method == 'entities':
            return [entity(s) for s in hass.states.async_all()]
        if method == 'registry':
            from homeassistant.helpers import entity_registry, device_registry
            return {
                'entities': [{'id': e.id, 'entity_id': e.entity_id,
                              'unique_id': e.unique_id, 'platform': e.platform,
                              'device_id': e.device_id, 'name': e.name or e.original_name,
                              'supported_features': e.supported_features or 0,
                              'capabilities': dict(e.capabilities or {}),
                              'unit_of_measurement': e.unit_of_measurement}
                             for e in entity_registry.async_get(hass).entities.values()],
                'devices': [registry_device(d, device_registry.ChildDeviceEntry)
                            for d in device_registry.async_get(hass).devices],
            }
        if method == 'services':
            return {domain: sorted(services) for domain, services in hass.services.async_services().items()}
        if method == 'entries':
            return [{'entry_id': e.entry_id, 'domain': e.domain, 'title': e.title,
                     'state': str(e.state), 'reason': e.reason} for e in hass.config_entries.async_entries()]
        if method == 'flow.start':
            domain = params['domain']
            from homeassistant.requirements import async_get_integration_with_requirements
            await async_get_integration_with_requirements(hass, domain)
            return flow_result(await hass.config_entries.flow.async_init(domain, context={'source': 'user'}))
        if method == 'flow.configure':
            return flow_result(await hass.config_entries.flow.async_configure(params['flow_id'], params.get('data')))
        if method == 'flow.abort':
            hass.config_entries.flow.async_abort(params['flow_id'])
            return {'aborted': True}
        if method in ('options.start', 'options.configure', 'options.abort'):
            return flow_result(await options_flow(hass, method, params), options=True)
        if method == 'entry.reload':
            return {'reloaded': await hass.config_entries.async_reload(params['entry_id'])}
        if method == 'action':
            await hass.services.async_call(params['domain'], params['service'], params.get('data', {}),
                                           blocking=True, target=params.get('target'))
            return {'completed': True}
        if method == 'shutdown':
            stop.set()
            return {'stopping': True}
        raise ValueError(f'Unknown method: {method}')

    async def respond(request):
        try:
            result = await call(request['method'], request.get('params') or {})
            emit({'id': request['id'], 'result': result})
        except Exception as error:
            logging.exception('Runtime request failed: %s', request.get('method'))
            emit({'id': request['id'], 'error': f'{type(error).__name__}: {error}'})

    async def read_requests():
        while line := await loop.run_in_executor(None, sys.stdin.readline):
            request = json.loads(line)
            hass.async_create_task(respond(request), 'macHomeKit RPC')
        stop.set()

    emit({'event': 'ready', 'ha_version': __version__, 'python': sys.version.split()[0],
          'platform': sys.platform, 'pid': os.getpid(),
          'components': sorted(hass.config.components)})
    reader = asyncio.create_task(read_requests())
    await stop.wait()
    reader.cancel()
    for cancel in light_report_listeners.values():
        cancel()
    await hass.async_stop()

if __name__ == '__main__':
    try:
        asyncio.run(main())
    except Exception as error:
        traceback.print_exc(file=sys.stderr)
        emit({'event': 'fatal', 'error': f'{type(error).__name__}: {error}'})
        sys.exit(1)
