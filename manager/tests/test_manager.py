import importlib.util
import json
from pathlib import Path
import tempfile
import subprocess
import sys
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('manager', Path(__file__).parents[1] / 'kiro_manager.py')
manager = importlib.util.module_from_spec(spec)
spec.loader.exec_module(manager)

class ManagerTests(unittest.TestCase):
    def test_usage_parsing(self):
        result = manager.parse_usage('Estimated Usage | resets on 2026-12-01 | KIRO PRO\nCredits (188.94 of 1,000 covered in plan), 18.9%\nOverages: Disabled')
        self.assertEqual((result['used'], result['limit'], result['percent'], result['reset']), (188.94, 1000, 18.9, '2026-12-01'))

    def test_unrecognized_usage_is_preserved(self):
        self.assertEqual(manager.parse_usage('New format')['raw'], 'New format')

    def test_home_paths(self):
        self.assertEqual(manager.account_home('/tmp/account/Library/Application Support/kiro-cli/data.sqlite3'), Path('/tmp/account'))
        self.assertEqual(manager.account_home('/tmp/account/.local/share/kiro-cli/data.sqlite3'), Path('/tmp/account'))
        with self.assertRaises(ValueError): manager.account_home('/tmp/unknown.sqlite3')

    def test_model_selection_validates_and_preserves_file(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            with patch.object(manager, 'ROOT', root), patch.object(manager, 'MODEL_FILE', root / 'model'), patch.object(manager, 'available_models', return_value=['one', 'two']):
                self.assertEqual(manager.selected_model(), 'claude-opus-5.5')
                manager.save_model('two')
                self.assertEqual(manager.selected_model(), 'two')
                with self.assertRaises(ValueError): manager.save_model('unknown')
                with self.assertRaises(ValueError): manager.save_model('bad\nname')
                self.assertEqual(manager.selected_model(), 'two')
                self.assertEqual((root / 'model').stat().st_mode & 0o777, 0o600)

    def test_switch_account_saves_order_then_restarts_gateway(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'accounts.json'
            path.write_text(json.dumps({'accounts': [{'name': 'UCube'}, {'name': 'Modoo'}]}))
            with patch.object(manager, 'CONFIG', path), patch.object(sys, 'argv', ['manager', 'switch-account', 'Modoo']), patch.object(manager.subprocess, 'run', return_value=subprocess.CompletedProcess([], 0)) as run:
                self.assertEqual(manager.main(), 0)
                self.assertEqual(json.loads(path.read_text())['accounts'][0]['name'], 'Modoo')
                self.assertEqual(run.call_args.args[0][1:3], ['kickstart', '-k'])

    def test_switch_account_reports_restart_failure(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'accounts.json'
            path.write_text(json.dumps({'accounts': [{'name': 'UCube'}, {'name': 'Modoo'}]}))
            with patch.object(manager, 'CONFIG', path), patch.object(sys, 'argv', ['manager', 'switch-account', 'Modoo']), patch.object(manager.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1)):
                self.assertEqual(manager.main(), 1)
                self.assertEqual(json.loads(path.read_text())['accounts'][0]['name'], 'Modoo')

    def test_priority_preserves_credentials_and_rejects_unknown(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / 'accounts.json'
            original = {'accounts': [{'name': 'UCube', 'db': '/a', 'profile_arn': 'one'}, {'name': 'Modoo', 'db': '/b', 'profile_arn': 'two'}]}
            path.write_text(json.dumps(original))
            with patch.object(manager, 'CONFIG', path):
                manager.set_priority('Modoo')
                result = json.loads(path.read_text())
                self.assertEqual(result['accounts'], list(reversed(original['accounts'])))
                with self.assertRaises(ValueError): manager.set_priority('unknown')
                self.assertEqual(json.loads(path.read_text()), result)
                self.assertEqual(path.stat().st_mode & 0o777, 0o600)

if __name__ == '__main__': unittest.main()
