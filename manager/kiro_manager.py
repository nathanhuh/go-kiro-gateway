#!/usr/bin/env python3
"""Shared local account status and terminal interface for Codex Kiro."""
import argparse
from concurrent.futures import ThreadPoolExecutor
import json
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import urllib.request
from datetime import datetime, timezone

ROOT = Path(os.environ.get('KIRO_ACCOUNT_DIR', Path.home() / '.config/kiro-gateway'))
CONFIG = ROOT / 'accounts.json'
CLI = os.environ.get('KIRO_CLI_PATH', str(Path.home() / '.local/bin/kiro-cli'))
HELPER = str(Path.home() / '.local/bin/kiro-account')
MODEL_FILE = ROOT / 'model'
DEFAULT_MODEL = 'claude-opus-5.5'
MODEL_PATTERN = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$')


def read_accounts():
    try:
        with CONFIG.open() as f:
            data = json.load(f)
        return data['accounts']
    except FileNotFoundError:
        return []


def account_home(db):
    path = Path(db).expanduser()
    if not path.is_absolute():
        path = CONFIG.parent / path
    # The CLI uses its home for all configuration and its credential database.
    for suffix in (('Library', 'Application Support', 'kiro-cli', 'data.sqlite3'),
                   ('.local', 'share', 'kiro-cli', 'data.sqlite3')):
        if path.parts[-len(suffix):] == suffix:
            return path.parents[len(suffix)-1]
    raise ValueError('Unsupported Kiro CLI database location')


def parse_usage(text):
    result = {'raw': text.strip()}
    pattern = r'Credits\s*\(([\d,.]+)\s+of\s+([\d,.]+).*?\),\s*([\d.]+)%'
    match = re.search(pattern, text, re.I)
    if match:
        result.update(used=float(match.group(1).replace(',', '')),
                      limit=float(match.group(2).replace(',', '')),
                      percent=float(match.group(3)))
    match = re.search(r'resets on\s+(\d{4}-\d{2}-\d{2})', text, re.I)
    if match:
        result['reset'] = match.group(1)
    return result


def usage(account):
    try:
        home = account_home(account['db'])
        env = os.environ.copy()
        env.update(HOME=str(home), XDG_DATA_HOME=str(home / '.local/share'),
                   XDG_CONFIG_HOME=str(home / '.config'))
        with tempfile.TemporaryDirectory(prefix='kiro-usage-') as directory:
            proc = subprocess.run([CLI, 'chat', '--no-interactive', '/usage'],
                                  env=env, cwd=directory, capture_output=True,
                                  text=True, timeout=45)
        if proc.returncode != 0:
            return {'error': 'Usage lookup failed; check login or network.'}
        result = parse_usage(proc.stdout)
        if not result['raw']:
            return {'error': 'Kiro returned an empty usage response.'}
        return result
    except (OSError, ValueError, KeyError, subprocess.TimeoutExpired) as exc:
        return {'error': str(exc)}


def selected_model():
    try:
        value = MODEL_FILE.read_text().strip()
    except FileNotFoundError:
        return DEFAULT_MODEL
    if not MODEL_PATTERN.fullmatch(value):
        raise ValueError('Invalid saved model name')
    return value


def available_models():
    try:
        key = (ROOT / 'key').read_text().strip()
        request = urllib.request.Request('http://127.0.0.1:18933/v1/models',
            headers={'Authorization': 'Bearer ' + key})
        with urllib.request.urlopen(request, timeout=5) as response:
            data = json.load(response)
        return [m['id'] for m in data.get('data', [])
                if isinstance(m.get('id'), str) and MODEL_PATTERN.fullmatch(m['id'])]
    except (OSError, ValueError, KeyError):
        return []


def save_model(model):
    if not MODEL_PATTERN.fullmatch(model):
        raise ValueError('Invalid model name')
    choices = available_models()
    if not choices:
        raise ValueError('Gateway model list unavailable')
    if model not in choices:
        raise ValueError('Model is not in the gateway model list')
    fd, path = tempfile.mkstemp(dir=ROOT, prefix='.model-')
    try:
        with os.fdopen(fd, 'w') as f:
            f.write(model + '\n')
        os.replace(path, MODEL_FILE)
    finally:
        if os.path.exists(path): os.unlink(path)


def status():
    accounts = read_accounts()
    with ThreadPoolExecutor(max_workers=max(1, min(len(accounts), 4))) as executor:
        usages = list(executor.map(usage, accounts))
    result = [{'name': a['name'], 'priority': i + 1, 'usage': u}
              for i, (a, u) in enumerate(zip(accounts, usages))]
    try:
        with urllib.request.urlopen('http://127.0.0.1:18933/health', timeout=2) as response:
            gateway = 'healthy' if response.status == 200 else 'unavailable'
    except (OSError, ValueError):
        gateway = 'unavailable'
    return {'accounts': result, 'gateway': gateway, 'model': selected_model(),
            'models': available_models(), 'checked_at': datetime.now(timezone.utc).isoformat(),
            'selection_note': 'Priority order; active account is not exposed by the gateway.'}


def render(data):
    print(f"\nCodex Kiro — gateway: {data.get('gateway', 'unknown')}")
    print(f"Model for new sessions: {data['model']}\n")
    if not data['accounts']:
        print('No accounts configured.')
    for a in data['accounts']:
        u = a['usage']
        print(f"{a['priority']}. {a['name']}")
        print('   ' + (u.get('error') or u.get('raw', 'Usage unavailable')).replace('\n', '\n   '))
    print('\nOrder is priority; the active account is not reported by the gateway.')


def set_priority(name):
    with CONFIG.open() as f:
        data = json.load(f)
    accounts = data['accounts']
    matches = [a for a in accounts if a['name'] == name]
    if len(matches) != 1:
        raise ValueError('Account name must match exactly one configured account')
    data['accounts'] = matches + [a for a in accounts if a['name'] != name]
    fd, path = tempfile.mkstemp(dir=CONFIG.parent, prefix='.accounts-')
    try:
        with os.fdopen(fd, 'w') as f:
            json.dump(data, f, indent=2); f.write('\n')
        os.replace(path, CONFIG)
    finally:
        if os.path.exists(path): os.unlink(path)


def tui():
    while True:
        render(status())
        print('\n[r] Refresh  [u] Login UCube  [m] Login Modoo  [p] Set first priority  [q] Quit')
        choice = input('> ').strip().lower()
        if choice == 'q': return
        if choice in ('u', 'm'):
            name = 'UCube' if choice == 'u' else 'Modoo'
            print(f'Opening {name} Identity Center login. Existing accounts cannot be overwritten.')
            subprocess.run([HELPER, 'login', name], check=False)
        elif choice == 'p':
            name = input('Exact account name: ').strip()
            try:
                set_priority(name)
                print('Saved. Restart the gateway to apply the new priority.')
            except (OSError, ValueError, KeyError, json.JSONDecodeError) as exc:
                print(f'Could not change priority: {exc}')
        elif choice != 'r':
            print('Choose r, u, m, p or q.')


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('command', choices=['status', 'tui', 'model', 'switch-account'], nargs='?', default='tui')
    parser.add_argument('model_name', nargs='?')
    parser.add_argument('--json', action='store_true')
    args = parser.parse_args()
    try:
        if args.command == 'tui': tui()
        elif args.command == 'switch-account':
            if not args.model_name:
                raise ValueError('Account name required')
            set_priority(args.model_name)
            result = subprocess.run(['/bin/launchctl', 'kickstart', '-k',
                                     f'gui/{os.getuid()}/dev.nathanhuh.kiro-gateway'],
                                    capture_output=True, text=True)
            if result.returncode != 0:
                raise ValueError('Priority saved, but gateway restart failed; restart it manually')
            print('Account priority saved and gateway restarted')
        elif args.command == 'model':
            if not args.model_name: print(selected_model())
            else: save_model(args.model_name); print(f'Model saved: {args.model_name}')
        elif args.json: print(json.dumps(status(), ensure_ascii=False))
        else: render(status())
    except (OSError, ValueError, KeyError, json.JSONDecodeError) as exc:
        print(f'Account configuration error: {exc}', file=sys.stderr)
        return 1
    except (KeyboardInterrupt, EOFError):
        print(); return 0
    return 0

if __name__ == '__main__':
    sys.exit(main())
