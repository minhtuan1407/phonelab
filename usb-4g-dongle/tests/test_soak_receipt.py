import unittest
from tools.acceptance.check_soak_receipt import valid_receipt


class SoakReceiptTests(unittest.TestCase):
    def setUp(self):
        self.environment = {'MONITOR_UNIT': 'ufi-power-cycle-check.service',
                            'MONITOR_SERVICE_RESULT': 'success',
                            'MONITOR_EXIT_CODE': 'exited', 'MONITOR_EXIT_STATUS': '0'}
        self.receipt = {'complete': True, 'results': [{
            'physical_usb_removal_observed': True, 'new_boot_verified': True,
            'https_authenticated': True, 'hotspot_active': True,
            'retained_settings_verified': True}]}

    def test_successful_watcher_exit_and_complete_physical_receipt_allow_trial(self):
        self.assertTrue(valid_receipt(self.receipt, self.environment))

    def test_stopping_the_watcher_cannot_reuse_an_old_receipt(self):
        self.environment.update(MONITOR_EXIT_CODE='killed', MONITOR_EXIT_STATUS='15')
        self.assertFalse(valid_receipt(self.receipt, self.environment))

    def test_another_unit_or_manual_start_cannot_authorize_trial(self):
        self.assertFalse(valid_receipt(self.receipt, {}))
        self.environment['MONITOR_UNIT'] = 'different.service'
        self.assertFalse(valid_receipt(self.receipt, self.environment))

    def test_partial_or_unverified_receipts_cannot_start_trial(self):
        self.receipt['complete'] = False
        self.assertFalse(valid_receipt(self.receipt, self.environment))
        self.receipt['complete'] = True
        self.receipt['results'][0]['retained_settings_verified'] = False
        self.assertFalse(valid_receipt(self.receipt, self.environment))
        self.receipt['results'] = []
        self.assertFalse(valid_receipt(self.receipt, self.environment))

    def test_malformed_receipt_is_rejected(self):
        for value in (None, [], {'complete': True, 'results': [None]},
                      {'complete': True, 'results': 'invalid'}):
            self.assertFalse(valid_receipt(value, self.environment))
