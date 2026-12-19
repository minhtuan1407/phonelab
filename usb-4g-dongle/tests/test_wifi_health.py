import importlib.util
from pathlib import Path
import unittest


spec = importlib.util.spec_from_file_location('wifi_device_check', Path(__file__).resolve().parents[1] / 'router/tests/device_check.py')
device_check = importlib.util.module_from_spec(spec)
spec.loader.exec_module(device_check)


class WiFiHealthTests(unittest.TestCase):
    def test_joined_client_requires_dhcp_while_hotspot_remains_compatible(self):
        healthy = getattr(device_check, 'healthy_sample', lambda sample: False)
        sample = {'reachable': True, 'stale': False, 'cores': 4,
                  'wifi_state': 'connected', 'wifi_mode': 'AP'}
        self.assertTrue(healthy(sample))
        sample['wifi_mode'] = 'managed'
        self.assertFalse(healthy(sample))
        sample['wifi_ipv4_addresses'] = ['192.0.2.44']
        self.assertTrue(healthy(sample))
        sample['wifi_state'] = 'disconnected'
        self.assertFalse(healthy(sample))

    def test_stale_and_unreachable_clients_are_not_healthy(self):
        healthy = getattr(device_check, 'healthy_sample', lambda sample: False)
        sample = {'reachable': True, 'stale': False, 'cores': 4,
                  'wifi_state': 'connected', 'wifi_mode': 'managed',
                  'wifi_ipv4_addresses': ['192.0.2.44']}
        self.assertTrue(healthy(sample))
        for edit in ({'stale': True}, {'reachable': False}, {'cores': 1}):
            self.assertFalse(healthy({**sample, **edit}))


if __name__ == '__main__':
    unittest.main()
