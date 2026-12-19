#!/usr/bin/env python3
"""Allow the Linux host's trial only after this watcher exits normally with proof."""
import json
import os
from pathlib import Path


def valid_receipt(receipt, environment):
    expected = {'MONITOR_UNIT': 'ufi-power-cycle-check.service',
                'MONITOR_SERVICE_RESULT': 'success',
                'MONITOR_EXIT_CODE': 'exited', 'MONITOR_EXIT_STATUS': '0'}
    if any(environment.get(key) != value for key, value in expected.items()):
        return False
    if not isinstance(receipt, dict) or receipt.get('complete') is not True:
        return False
    results = receipt.get('results')
    if not isinstance(results, list) or len(results) != 1 or not isinstance(results[0], dict):
        return False
    return all(results[0].get(key) is True for key in (
        'physical_usb_removal_observed', 'new_boot_verified', 'https_authenticated',
        'hotspot_active', 'retained_settings_verified'))


def main():
    try:
        path = Path(__file__).resolve().parents[2] / 'cache/power-cycle-check.json'
        with path.open() as stream:
            data = stream.read(16385)
        if len(data) > 16384:
            return 1
        return 0 if valid_receipt(json.loads(data), os.environ) else 1
    except (OSError, ValueError, TypeError, RecursionError):
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
