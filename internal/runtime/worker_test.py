import logging
import unittest

from worker import OAuthLogFilter, registry_device
from types import SimpleNamespace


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
