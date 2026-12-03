import json
from pathlib import Path
import tempfile
import unittest
from organize_xiaomi import organize, read_sources, write_sources


class OrganizationContractTest(unittest.TestCase):
    def test_every_xiaomi_entity_is_accounted_without_state_leak_or_fake_mapping(self):
        rows = [
            dict(id='lamp-reg', entity_id='light.lamp', unique_id='lamp', platform='xiaomi_home', device_id='physical'),
            dict(id='number-reg', entity_id='number.internal', unique_id='internal', platform='xiaomi_home', device_id='physical'),
            dict(id='other-reg', entity_id='sensor.backup', unique_id='backup', platform='backup', device_id='other'),
        ]
        inventory = dict(registry=dict(entities=rows, devices=[dict(id='physical', name='Lamp')]), entities=[
            dict(entity_id='light.lamp', state='on', attributes=dict(friendly_name='Lamp Light', supported_color_modes=['rgb', 'color_temp'])),
            dict(entity_id='number.internal', state='private-state-value', attributes=dict(friendly_name='Internal parameter')),
        ])
        definition, report = organize(inventory, dict(schema_version=1, devices=[]))
        self.assertEqual(report['total_entities'], 2)
        self.assertEqual(report['counts'], dict(partial=1, unsupported=1))
        self.assertEqual({e['registry_id'] for e in report['entities']}, {'lamp-reg', 'number-reg'})
        self.assertNotIn('private-state-value', str(report))
        self.assertNotIn('color_temperature', definition['devices'][0]['services'][0]['features'])
        self.assertTrue(all(e['reason'] for e in report['entities']))
        # A subsequent agent run preserves human-facing identity and has no diff.
        definition['devices'][0]['id'] = 'permanent-id'
        definition['devices'][0]['name'] = 'My chosen name'
        again, _ = organize(inventory, definition)
        self.assertEqual(again, definition)
        # A provider-specific organizer must not delete LG or other providers.
        tv = dict(id='lg-c3', name='LG C3', profile='television.v1',
                  homekit=dict(mode='accessory', port=51827),
                  bindings=dict(media_player=dict(entity_id='media_player.lg', platform='webostv')))
        definition['devices'].append(tv)
        combined, audit = organize(inventory, definition)
        self.assertIn(tv, combined['devices'])
        self.assertEqual(combined['devices'], definition['devices'])
        self.assertEqual(audit['device_count'], 1)

    def test_directory_roundtrip_preserves_unmanaged_provider_and_source_paths(self):
        with tempfile.TemporaryDirectory() as tmp:
            current, output = Path(tmp) / 'current', Path(tmp) / 'candidate'
            (current / 'webos').mkdir(parents=True)
            tv = dict(id='tv', name='TV', profile='television.v1',
                      homekit=dict(mode='accessory', port=51827),
                      bindings=dict(media_player=dict(registry_id='tv-reg', unique_id='tv-uid', platform='webostv')),
                      inputs=[dict(id='hdmi3', identifier=3, name='PC', source='PC', type='hdmi')])
            tv_bytes = json.dumps(tv, separators=(',', ':')) + '\n'
            (current / 'webos/custom-name.json').write_text(tv_bytes)
            inventory = dict(registry=dict(entities=[dict(
                id='switch-reg', entity_id='switch.relay', unique_id='relay',
                platform='xiaomi_home', device_id='physical')], devices=[dict(id='physical', name='Relay')]),
                entities=[dict(entity_id='switch.relay', state='off', attributes=dict(friendly_name='Relay'))])
            maintained, origins = read_sources(current)
            candidate, _ = organize(inventory, maintained)
            write_sources(candidate, output, current, origins)
            combined, next_origins = read_sources(output)
            self.assertEqual(combined, candidate)
            self.assertEqual((output / 'webos/custom-name.json').read_text(), tv_bytes)
            self.assertEqual(next_origins['tv'], Path('webos/custom-name.json'))
            self.assertEqual(next_origins['xiaomi-physical'], Path('xiaomi/xiaomi-physical.json'))
            self.assertFalse((output / 'devices.json').exists())
            self.assertEqual((output / 'xiaomi/xiaomi-physical.json').stat().st_mode & 0o777, 0o600)
            again, _ = organize(inventory, combined)
            write_sources(again, output, output, next_origins)
            self.assertEqual(read_sources(output)[0], combined)
            self.assertEqual((output / 'webos/custom-name.json').read_text(), tv_bytes)

    def test_invalid_or_stale_directories_do_not_become_candidates(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(ValueError, 'no device JSON'):
                read_sources(root)
            (root / 'first.json').write_text('{"id":"one"}')
            (root / 'second.json').write_text('{"id":"one"}')
            with self.assertRaisesRegex(ValueError, 'duplicate device id'):
                read_sources(root)
            (root / 'second.json').write_text('{"id":"two"}')
            with self.assertRaisesRegex(ValueError, 'outside this candidate'):
                write_sources(dict(devices=[dict(id='one')]), root, root, {'one': Path('first.json')})
            self.assertTrue((root / 'second.json').exists())


if __name__ == '__main__':
    unittest.main()
