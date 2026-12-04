"""Create a reviewable Xiaomi Device definition and exhaustive entity report.

Reads the agent inventory export, never calls a device action or applies changes.
Existing logical IDs, names and base profiles are preserved by registry identity.
Previously unmapped sources stay unpublished until their exclusion is removed.
"""
import argparse
import collections
import copy
import json
import os
from pathlib import Path
from urllib.parse import quote


def read_sources(directory):
    directory = Path(directory)
    if not directory.is_dir():
        raise ValueError(f'Device source must be a directory: {directory}')
    devices, origins = [], {}
    for path in sorted(directory.rglob('*.json')):
        device = json.loads(path.read_text())
        if not isinstance(device, dict) or not isinstance(device.get('id'), str) or not device['id']:
            raise ValueError(f'{path}: expected one DeviceDefinition object with an id')
        if device['id'] in origins:
            raise ValueError(f'{path}: duplicate device id {device["id"]} (also in {origins[device["id"]]})')
        origins[device['id']] = path.relative_to(directory)
        devices.append(device)
    if not devices:
        raise ValueError(f'{directory}: no device JSON sources found')
    return {'schema_version': 1, 'devices': sorted(devices, key=lambda d: d['id'])}, origins


def write_sources(definition, directory, current_directory, origins):
    directory, current_directory = Path(directory), Path(current_directory)
    paths = {d['id']: origins.get(d['id'], Path('xiaomi') / (quote(d['id'], safe='') + '.json'))
             for d in definition['devices']}
    extra = {p.relative_to(directory) for p in directory.rglob('*.json')} - set(paths.values())
    if extra:
        raise ValueError(f'{directory}: output contains sources outside this candidate: {sorted(map(str, extra))}')
    directory.mkdir(mode=0o700, parents=True, exist_ok=True)
    for device in definition['devices']:
        path = directory / paths[device['id']]
        original = current_directory / origins[device['id']] if device['id'] in origins else None
        if original and json.loads(original.read_text()) == device:
            data = original.read_text()
        else:
            data = json.dumps(device, ensure_ascii=False, indent=2) + '\n'
        if path.exists() and path.read_text() == data:
            continue
        path.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
        temporary = path.with_suffix('.json.new')
        with open(temporary, 'w', opener=lambda p, flags: os.open(p, flags, 0o600)) as output:
            output.write(data)
        temporary.replace(path)


def organize(inventory, current):
    registry = {r['entity_id']: r for r in inventory['registry']['entities'] if r['platform'] == 'xiaomi_home'}
    by_registry = {r['id']: r for r in registry.values()}
    states = {e['entity_id']: e for e in inventory['entities']}
    physical = {d['id']: d for d in inventory['registry']['devices']}
    groups = collections.defaultdict(list)
    for r in registry.values():
        if not r.get('device_id'):
            raise ValueError(f"Unassigned Xiaomi registry entity: {r['entity_id']}")
        groups[r['device_id']].append(r)

    def ref(r):
        return {key: r[key] for key in ('entity_id', 'unique_id', 'platform')} | {'registry_id': r['id']}

    def record(binding):
        return by_registry.get(binding['registry_id']) if binding.get('registry_id') else registry.get(binding.get('entity_id'))

    existing = {}
    for device in current['devices']:
        refs = list(device.get('bindings', {}).values())
        refs += [b for s in device.get('services', []) for b in s['bindings'].values()]
        for b in refs:
            r = record(b)
            if r:
                existing[r['device_id']] = device
                break

    # Preserve providers outside this organizer's ownership (e.g. LG TVs).
    managed = {d['id'] for d in existing.values()}
    result = [copy.deepcopy(d) for d in current['devices'] if d['id'] not in managed]
    report = []
    order = [did for d in current['devices'] for did, old in existing.items() if old['id'] == d['id']]
    order += sorted(set(groups) - set(order), key=lambda did: physical[did]['name'] or did)
    for did in order:
        if did not in groups:
            continue
        hardware = physical[did]
        old = existing.get(did)
        device = copy.deepcopy(old) if old else {'id': 'xiaomi-' + did, 'name': hardware['name'], 'profile': 'accessory.v1', 'homekit': {'mode': 'bridge'}, 'bindings': {}}
        previous_services = {s['id']: s for s in device.get('services', [])}
        published = set()
        bindings = list(device.get('bindings', {}).values())
        bindings += [b for s in previous_services.values() for b in s['bindings'].values()]
        for binding in bindings:
            for b in [binding] + ([binding['read']] if binding.get('read') else []):
                r = record(b)
                if r:
                    published.add(r['id'])
        # Unmapped can also describe a partial mapping (e.g. watts used only as
        # OutletInUse). Keep those mapped; honor exclusions of unbound sources.
        exclusions = {}
        for omitted in device.get('unmapped', []):
            r = record(omitted)
            if r and r['id'] not in published:
                exclusions[r['id']] = omitted
        if not old:
            device['name'] = {'人体传感器': '人體感應器', '温度计': '溫濕度計', '小米智能多模网关2': '米家多模網關2'}.get(device['name'], device['name'])
        device['services'], device['unmapped'] = [], []
        covered = {}
        for role, binding in device.get('bindings', {}).items():
            for b in [binding] + ([binding['read']] if binding.get('read') else []):
                r = record(b)
                if r:
                    covered[r['entity_id']] = 'profile:' + role
        entities = {r['entity_id']: states.get(r['entity_id']) for r in groups[did]}
        power_meters = [r for r in groups[did] if r['id'] not in exclusions and (entities[r['entity_id']] or {}).get('attributes', {}).get('device_class') == 'power' and (entities[r['entity_id']] or {}).get('attributes', {}).get('unit_of_measurement') == 'W']
        event_roles = {}
        for r in groups[did]:
            e = entities[r['entity_id']]
            if r['id'] not in exclusions and e and r['entity_id'].startswith('event.') and e['attributes'].get('device_class') == 'button':
                role = 'double' if 'double_click' in r['entity_id'] else 'long' if 'long_press' in r['entity_id'] else 'single'
                if role in event_roles:
                    raise ValueError(f"Ambiguous button role in {hardware['name']}: {role}")
                event_roles[role] = r
        if event_roles:
            service = {'id': 'buttons', 'name': device['name'] + ' 按鍵', 'type': 'stateless_switch', 'bindings': {role: ref(r) for role, r in event_roles.items()}}
            if 'buttons' in previous_services:
                service['name'] = previous_services['buttons']['name']
            device['services'].append(service)
            covered.update({r['entity_id']: 'service:buttons.' + role for role, r in event_roles.items()})
        for r in sorted(groups[did], key=lambda r: r['entity_id']):
            eid = r['entity_id']
            if eid in covered:
                continue
            if r['id'] in exclusions:
                device['unmapped'].append(copy.deepcopy(exclusions[r['id']]) | ref(r))
                continue
            e = entities[eid]
            if e is None:
                device['unmapped'].append(ref(r) | {'name': r.get('name') or eid, 'reason': 'HA registry entry has no current entity state; no replacement source is guessed.'})
                continue
            attrs, domain = e['attributes'], eid.split('.')[0]
            original_name = attrs.get('friendly_name') or r.get('name') or eid
            name = original_name
            if hardware.get('name') and name.startswith(hardware['name']):
                name = name[len(hardware['name']):].strip(' *')
            for category in ('Air Conditioner Dev Mode ', 'Air Conditioner ', 'Light Extension Feature ', 'Temperature Humidity Sensor '):
                if name.startswith(category):
                    name = name[len(category):]
                    break
            service = {'id': r['id'], 'name': name, 'bindings': {'value': ref(r)}}
            if r['id'] in previous_services:
                service['name'] = previous_services[r['id']]['name']
            kind, reason = None, None
            if domain == 'switch':
                kind = 'switch'
                if '_on_p_2_1' in eid and power_meters:
                    if len(power_meters) != 1:
                        raise ValueError(f'Ambiguous outlet meter: {eid}')
                    kind = 'outlet'
                    service['bindings']['in_use'] = ref(power_meters[0])
            elif domain == 'light':
                kind = 'light'
                modes = attrs.get('supported_color_modes', [])
                features = []
                if any(m != 'onoff' for m in modes):
                    features.append('brightness')
                if any(m in modes for m in ('rgb', 'rgbw', 'rgbww', 'hs', 'xy')):
                    features.append('color')
                if 'color_temp' in modes:
                    if 'color' in features:
                        device['unmapped'].append(ref(r) | {'name': original_name, 'reason': 'Color temperature is unavailable in HA RGB mode. Publish native RGB/brightness without a fabricated Kelvin reading; optional ColorTemperature is omitted to keep the light responsive in Apple Home.'})
                    else:
                        features.append('color_temperature')
                if features:
                    service['features'] = features
            elif domain == 'button':
                kind = 'button'
            elif domain == 'select':
                kind = 'select_action' if any(key in eid for key in ('ct_adjust_alexa', 'swing_updown_manual', 'swing_lr_manual')) else 'select'
            elif domain == 'binary_sensor' and '_motion_state_' in eid:
                kind = 'motion'
            elif domain == 'sensor':
                unit, cls = attrs.get('unit_of_measurement'), attrs.get('device_class')
                if unit in ('°C', '°F'):
                    kind = 'temperature'
                elif cls == 'humidity' and unit == '%':
                    kind = 'humidity'
                elif cls == 'battery' and unit == '%':
                    kind = 'battery'
                    service['low_battery_threshold'] = 20
                else:
                    reason = 'No native Apple Home service for this raw numeric/string/enum measurement; it is not relabelled as temperature, humidity or occupancy.'
            elif domain == 'number':
                reason = 'Apple Home has no generic arbitrary-range numeric control; this parameter is not disguised as a dimmer or thermostat.'
            elif domain == 'text':
                reason = 'Apple Home has no generic text/parameter-array editor.'
            elif domain == 'event':
                reason = 'This diagnostic/instantaneous event has no matching native HomeKit event service. Historical events are not replayed as current sensor state.'
            elif domain == 'notify':
                reason = 'This action requires a message/argument contract that Apple Home cannot enter; no empty or guessed argument is sent.'
            elif domain == 'binary_sensor':
                reason = 'This internal machine/lock flag has no matching native HomeKit sensor meaning; it is not labelled as occupancy/contact.'
            else:
                reason = 'No native service mapping for this HA domain.'
            if kind:
                service['type'] = kind
                device['services'].append(service)
                covered[eid] = 'service:' + service['id']
            else:
                device['unmapped'].append(ref(r) | {'name': original_name, 'reason': reason})
        # Main lamp/relay/sensor first determines the primary service only for new
        # accessories. Existing fan/thermostat primary services remain untouched.
        def rank(s):
            eid = next(iter(s['bindings'].values()))['entity_id']
            main = s['type'] == 'outlet' or s['type'] == 'light' and 'indicator_light' not in eid or s['type'] == 'switch' and '_on_p_2_1' in eid
            return (0 if main else 1 if s['type'] in ('motion', 'temperature', 'stateless_switch') else 2, s['id'])
        device['services'].sort(key=rank)
        if device['profile'] == 'accessory.v1' and not device['services']:
            raise ValueError(f"No native services for {device['name']}")
        result.append(device)
        excluded = {u['entity_id']: u for u in device['unmapped']}
        derived = {s['bindings']['in_use']['entity_id']: 'service:' + s['id'] + '.in_use' for s in device['services'] if s['type'] == 'outlet'}
        for r in sorted(groups[did], key=lambda r: r['entity_id']):
            eid = r['entity_id']
            report.append(ref(r) | {'device_id': device['id'], 'device_name': device['name'], 'name': (entities[eid] or {}).get('attributes', {}).get('friendly_name') or r.get('name') or eid, 'status': 'partial' if eid in covered and eid in excluded or eid in derived else 'native' if eid in covered else 'unsupported', 'mapping': covered.get(eid) or derived.get(eid), 'reason': ('Only active load (watts > 0) is published as OutletInUse. The raw watt measurement has no native Apple Home numeric display.' if eid in derived else excluded.get(eid, {}).get('reason'))})
    counts = dict(collections.Counter(r['status'] for r in report))
    positions = {device['id']: index for index, device in enumerate(current['devices'])}
    result.sort(key=lambda device: positions.get(device['id'], len(positions)))
    audit = {'platform': 'xiaomi_home', 'total_entities': len(registry), 'device_count': len(groups), 'counts': counts, 'entities': report}
    assert len(report) == len(registry) and len({r['registry_id'] for r in report}) == len(registry)
    return {'schema_version': 1, 'devices': result}, audit


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--inventory', required=True, type=Path)
    parser.add_argument('--current-dir', required=True, type=Path)
    parser.add_argument('--output-dir', required=True, type=Path)
    parser.add_argument('--report', required=True, type=Path)
    args = parser.parse_args()
    current, origins = read_sources(args.current_dir)
    definition, audit = organize(json.loads(args.inventory.read_text()), current)
    write_sources(definition, args.output_dir, args.current_dir, origins)
    with open(args.report, 'w', opener=lambda p, flags: os.open(p, flags, 0o600)) as output:
        output.write(json.dumps(audit, ensure_ascii=False, indent=2) + '\n')
    print(json.dumps({k: v for k, v in audit.items() if k != 'entities'}, ensure_ascii=False))


if __name__ == '__main__':
    main()
