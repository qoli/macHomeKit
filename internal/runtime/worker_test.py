import logging
import unittest

from worker import OAuthLogFilter, registry_device, serialize_entity, flow_metadata, options_flow
from types import MappingProxyType, SimpleNamespace
from unittest.mock import AsyncMock, Mock
from datetime import datetime, timezone


class LightSerializationTest(unittest.TestCase):
    def setUp(self):
        self.attributes = {'brightness': None, 'color_mode': None, 'hs_color': None,
                           'rgb_color': None, 'color_temp_kelvin': None}
        self.state = SimpleNamespace(domain='light', state='off',
                                     last_reported=datetime(2026, 12, 6, 0, 0, tzinfo=timezone.utc),
                                     as_dict=lambda: MappingProxyType({'state': self.state.state, 'attributes': self.attributes}))
        self.light = SimpleNamespace(available=True, is_on=False, brightness=64, color_mode='rgb',
                                     color_temp_kelvin=3000,
                                     _light_internal_convert_color=Mock(return_value={'hs_color': (240, 75),
                                                                                    'rgb_color': (64, 64, 255)}))

    def test_off_state_exports_actual_entity_properties_without_mutating_ha(self):
        data = serialize_entity(self.state, self.light)
        self.assertEqual(data['state'], 'off')
        self.assertEqual(data['attributes']['brightness'], 64)
        self.assertEqual(data['attributes']['hs_color'], (240, 75))
        self.assertIsNone(data['attributes']['color_temp_kelvin'])
        self.assertEqual(data['last_updated'], '2026-12-06T00:00:00+00:00')
        self.light._light_internal_convert_color.assert_called_once_with('rgb')
        self.assertIsNone(self.attributes['brightness'])
        self.light.brightness = 128
        self.assertEqual(serialize_entity(self.state, self.light)['attributes']['brightness'], 128)

    def test_missing_settings_remain_missing_instead_of_reusing_an_earlier_read(self):
        serialize_entity(self.state, self.light)
        self.light.brightness = None
        self.light.color_mode = None
        data = serialize_entity(self.state, self.light)
        self.assertIsNone(data['attributes']['brightness'])
        self.assertIsNone(data['attributes']['hs_color'])

    def test_off_color_temperature_uses_only_the_current_color_mode(self):
        self.light.color_mode = 'color_temp'
        self.light._light_internal_convert_color.return_value = {'hs_color': (27.83, 56.76)}
        data = serialize_entity(self.state, self.light)
        self.assertEqual(data['attributes']['color_temp_kelvin'], 3000)
        self.assertEqual(data['attributes']['hs_color'], (27.83, 56.76))

    def test_unavailable_unknown_on_and_removed_lights_keep_the_original_state(self):
        for state in ('unavailable', 'unknown', 'on'):
            self.state.state = state
            self.assertEqual(serialize_entity(self.state, self.light), self.state.as_dict())
        self.state.state = 'off'
        self.assertEqual(serialize_entity(self.state), self.state.as_dict())
        self.light.available = False
        self.assertEqual(serialize_entity(self.state, self.light), self.state.as_dict())
        self.light.available = True
        self.light.is_on = True
        self.assertEqual(serialize_entity(self.state, self.light), self.state.as_dict())
        self.light._light_internal_convert_color.assert_not_called()


class OptionsFlowTest(unittest.IsolatedAsyncioTestCase):
    async def test_options_reuse_entry_and_do_not_start_a_config_flow(self):
        manager = SimpleNamespace(async_init=AsyncMock(return_value={'flow_id': 'options-id'}),
                                  async_configure=AsyncMock(return_value={'type': 'create_entry', 'result': {}}),
                                  async_abort=Mock())
        config_flow = SimpleNamespace(async_init=AsyncMock())
        hass = SimpleNamespace(config_entries=SimpleNamespace(options=manager, flow=config_flow))
        self.assertEqual(await options_flow(hass, 'options.start', {'entry_id': 'existing-entry'}),
                         {'flow_id': 'options-id'})
        manager.async_init.assert_awaited_once_with('existing-entry')
        config_flow.async_init.assert_not_awaited()
        values = {'update_devices': True}
        result = await options_flow(hass, 'options.configure', {'flow_id': 'options-id', 'data': values})
        manager.async_configure.assert_awaited_once_with('options-id', values)
        self.assertEqual(flow_metadata(result), {'type': 'create_entry'})
        self.assertEqual(await options_flow(hass, 'options.abort', {'flow_id': 'options-id'}), {'aborted': True})
        manager.async_abort.assert_called_once_with('options-id')

    async def test_upstream_options_error_is_preserved_without_retry(self):
        manager = SimpleNamespace(async_configure=AsyncMock(side_effect=ValueError('device list unavailable')))
        hass = SimpleNamespace(config_entries=SimpleNamespace(options=manager))
        with self.assertRaisesRegex(ValueError, 'device list unavailable'):
            await options_flow(hass, 'options.configure', {'flow_id': 'options-id'})
        manager.async_configure.assert_awaited_once_with('options-id', None)

    def test_config_entry_status_is_kept_but_private_flow_data_is_omitted(self):
        entry = SimpleNamespace(entry_id='entry-id', state='LOADED', reason=None)
        for result in (entry, {'private-option': 'secret'}):
            metadata = flow_metadata({'type': 'create_entry', 'result': result,
                                      'data': {'token': 'secret'}, 'context': {'private': True}})
            self.assertNotIn('secret', str(metadata))
            self.assertNotIn('context', metadata)
            if result is entry:
                self.assertEqual(metadata, {'type': 'create_entry', 'entry_id': 'entry-id',
                                            'entry_state': 'LOADED', 'entry_reason': None})
            else:
                self.assertEqual(metadata, {'type': 'create_entry'})


class OAuthLoggingTest(unittest.TestCase):
    def test_oauth_secrets_are_not_formatted_into_logs(self):
        for message in ('webhook code: %s', 'async_step_oauth, oauth_url: %s', 'get_homeinfos response: %s'):
            record = logging.LogRecord(
                'custom_components.xiaomi_home.config_flow', logging.INFO,
                __file__, 1, message, ('private-test-value',), None,
            )
            self.assertTrue(OAuthLogFilter().filter(record))
            self.assertNotIn('private-test-value', record.getMessage())
            self.assertIn('redacted', record.getMessage())

    def test_diagnostic_errors_remain_visible(self):
        record = logging.LogRecord('custom_components.xiaomi_home.config_flow',
                                   logging.ERROR, __file__, 1,
                                   'configuration failed: %s', ('network unavailable',), None)
        self.assertTrue(OAuthLogFilter().filter(record))
        self.assertEqual(record.getMessage(), 'configuration failed: network unavailable')


class RegistrySerializationTest(unittest.TestCase):
    def test_child_device_does_not_access_parent_only_fields(self):
        class Child:
            __slots__ = ('id', 'name_by_user', 'name', 'parent_device_id')
        child = Child()
        child.id, child.name_by_user, child.name, child.parent_device_id = 'child', None, 'Child', 'parent'
        self.assertEqual(registry_device(child, Child),
                         {'id': 'child', 'name': 'Child', 'parent_device_id': 'parent'})
        normal = SimpleNamespace(id='parent', name_by_user='Friendly', name='Original',
                                 manufacturer='Maker', model='Model')
        self.assertEqual(registry_device(normal, Child),
                         {'id': 'parent', 'name': 'Friendly', 'manufacturer': 'Maker', 'model': 'Model'})


if __name__ == '__main__':
    unittest.main()
