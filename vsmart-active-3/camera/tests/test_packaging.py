from pathlib import Path
import unittest
import xml.etree.ElementTree as ET

CAMERA = Path(__file__).resolve().parents[1]
A = "{http://schemas.android.com/apk/res/android}"

class PackagingTests(unittest.TestCase):
    def test_capture_helper_has_camera_and_microphone_without_media_storage(self):
        manifest = CAMERA / 'android/AndroidManifest.xml'
        self.assertTrue(manifest.is_file(), 'Native helper manifest is missing')
        tree = ET.parse(manifest)
        self.assertEqual({x.get(A+'name') for x in tree.findall('uses-permission')}, {
            'android.permission.CAMERA', 'android.permission.INTERNET', 'android.permission.FOREGROUND_SERVICE',
            'android.permission.RECORD_AUDIO', 'android.permission.RECEIVE_BOOT_COMPLETED', 'android.permission.WAKE_LOCK'})
        app = tree.find('application')
        self.assertEqual(app.get(A+'allowBackup'), 'false')
        self.assertEqual(app.find('service').get(A+'exported'), 'false')
        self.assertEqual(set(app.find('service').get(A+'foregroundServiceType').split('|')), {'camera', 'microphone'})
        actions = {a.get(A+'name') for a in app.findall('receiver/intent-filter/action')}
        self.assertIn('android.intent.action.LOCKED_BOOT_COMPLETED', actions)
        self.assertIn('android.intent.action.MY_PACKAGE_REPLACED', actions)
    def test_web_docker_limits_logs_and_keeps_only_configuration(self):
        import yaml
        manifest = CAMERA / 'compose.yaml'
        self.assertTrue(manifest.is_file(), 'Camera Docker Compose is missing')
        service = yaml.safe_load(manifest.read_text())['services']['camera']
        self.assertTrue(service['read_only'])
        self.assertEqual(service['network_mode'], 'host')
        self.assertIn('max-size', service['logging']['options'])
        self.assertEqual(str(service['logging']['options']['max-file']), '2')
        self.assertTrue(all('record' not in x and 'media' not in x for x in service['volumes']))
