"""Build and run an isolated Home integration lab on Linux."""

import argparse
from collections import Counter
import json
import os
from pathlib import Path
import secrets
import shutil
import signal
import socket
import subprocess
import tempfile
import time
import urllib.request
from contextlib import contextmanager

HOME = Path(__file__).resolve().parents[2]
HMC = HOME.parent / 'Home-Management-Center'
PANEL = HOME / 'scripts/cpa-panel/panel.sh'
HOST = '127.0.0.1'
PROXY = 'http://127.0.0.1:1'


def build_home(root, env):
    # Route generation and embedding both write files. Keep both trees private.
    ui = root / 'ui'
    ui.mkdir()
    for directory in ('src', 'scripts', 'public'):
        if (HMC / directory).exists():
            shutil.copytree(HMC / directory, ui / directory)
    for pattern in ('*.json', '*.ts', 'index.html', 'bun.lock'):
        for source in HMC.glob(pattern):
            shutil.copy(source, ui)
    if (HMC / 'node_modules').is_dir():
        (ui / 'node_modules').symlink_to(HMC / 'node_modules', target_is_directory=True)
    else:
        subprocess.run(['bun', 'install', '--frozen-lockfile'], cwd=ui, check=True)
    subprocess.run(['bun', 'run', 'build:embedded'], cwd=ui, check=True,
                   stdout=subprocess.DEVNULL, env=dict(os.environ, BUN_CONFIG_NO_INSTALL='1'))
    src = root / 'src'
    src.mkdir()
    for file in ('go.mod', 'go.sum'):
        shutil.copy(HOME / file, src)
    for directory in ('cmd', 'internal'):
        shutil.copytree(HOME / directory, src / directory, ignore=shutil.ignore_patterns('static'))
    shutil.copytree(ui / 'dist', src / 'internal/managementasset/static')
    subprocess.run(['go', 'build', '-mod=readonly', '-o', root / 'home', './cmd/home'],
                   cwd=src, check=True, env=env)


def build(root, binary):
    env = dict(os.environ, GOWORK='off', CGO_ENABLED='1')
    if binary:
        shutil.copy(binary, root / 'home')
    else:
        build_home(root, env)
    arch = subprocess.check_output(['go', 'env', 'GOARCH'], cwd=HOME, env=env, text=True).strip()
    plugin = root / 'plugins/linux' / arch / 'probe-v1.0.0.so'
    plugin.parent.mkdir(parents=True)
    for target, package, flags in [
        (plugin, './internal/cluster/management/testdata/quotaplugin', ['-buildmode=c-shared']),
        (root / 'seed', './scripts/dev-lab', []),
    ]:
        subprocess.run(['go', 'build', '-mod=readonly', *flags, '-o', target, package],
                       cwd=HOME, check=True, env=env)


def port():
    with socket.socket() as sock:
        sock.bind((HOST, 0))
        return sock.getsockname()[1]


@contextmanager
def service(command, root, env):
    with subprocess.Popen(command, cwd=root, env=env, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL) as process:
        try:
            yield process
        finally:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()


def wait_for(process, probe, stage):
    deadline = time.monotonic() + 25
    while process.poll() is None and time.monotonic() < deadline:
        try:
            if probe():
                return
        except OSError:
            pass
        time.sleep(0.2)
    raise RuntimeError(f'{stage} not ready (exit: {process.poll()})')


def run(root, check, binary):
    build(root, binary)
    address = f'{HOST}:{port()}'
    base = 'http://' + address
    secret = secrets.token_urlsafe(24)
    (root / 'management-key').write_text(secret)
    (root / 'auth').mkdir()
    config = {
        'server': {'host': HOST, 'port': int(address.split(':')[1])},
        'management': {'secret-key': secret},
        'oauth': {'auth-dir': str(root / 'auth')},
        'requests': {'proxy-url': PROXY},
        'plugins': {'enabled': True, 'dir': 'plugins', 'configs': {'probe': {'enabled': True}}},
        'api-keys': {'openai-compatibility': [{
            'name': 'fixture', 'base-url': PROXY + '/v1',
            'keys': [{'id': '00000000-0000-4000-8000-000000000001', 'api-key': 'fixture-b'},
                     {'id': '00000000-0000-4000-8000-000000000002', 'api-key': 'fixture-empty'}],
            'models': [{'name': 'fixture-model', 'alias': 'fixture-model'}],
        }]},
    }
    (root / 'config.yaml').write_text(json.dumps(config))
    env = dict(PATH=os.environ['PATH'], HOME=str(root), HTTP_PROXY=PROXY, HTTPS_PROXY=PROXY,
               NO_PROXY=HOST)
    command = ['./home', '-config', 'config.yaml', '-sqlite-path', 'home.db', '-addr', address]
    for args in [command + ['-import'], ['./seed', root / 'home.db']]:
        subprocess.run(args, cwd=root, env=env, stdout=subprocess.DEVNULL,
                       stderr=subprocess.DEVNULL, check=True)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))

    def api(path, data=None):
        req = urllib.request.Request(base + '/v8/management/' + path, data=data,
                                     headers={'Authorization': 'Bearer ' + secret,
                                              'Content-Type': 'application/json'})
        with opener.open(req, timeout=3) as response:
            return json.load(response)

    def quotas():
        summary = api('quota/credentials')['summary']
        return summary['healthy'] == 1 and summary['exhausted'] == 1

    with service(command, root, env) as home:
        wait_for(home, lambda: opener.open(base + '/management.html', timeout=2).read(), 'HMC')
        api('quota/collect', b'{}')
        wait_for(home, quotas, 'plugin quota snapshots')
        if api('request-events')['total'] != 6:
            raise RuntimeError('Expected six request events')
        clients = {item['id']: item.get('display_name') or ''
                   for item in api('access/api-keys')['items']}
        counts = Counter(clients[item['client']['api_key_id']]
                         for item in api('usage/records')['items'])
        if counts != {'研发助手': 3, 'Build bot': 2, '': 1}:
            raise RuntimeError('Unexpected usage breakdown by client name')
        panel_port = str(port())
        url = f'http://{HOST}:{panel_port}/management.html'
        panel_env = dict(os.environ, PORT=panel_port)
        with service(['bash', PANEL, 'serve'], root, panel_env) as panel:
            wait_for(panel, lambda: opener.open(url, timeout=2).read(), 'CPA panel (check gh and cache)')
            print('PASS: HMC, plugin (healthy + exhausted), six usage/request rows, CPA panel', flush=True)
            if not check:
                print(f'HMC: {base}/management.html\nCPA: {url}\nManagement key file: {root}/management-key', flush=True)
                while home.poll() is None and panel.poll() is None:
                    time.sleep(1)
                raise RuntimeError('A lab service exited unexpectedly')


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--check', action='store_true', help='Run smoke checks and exit')
    parser.add_argument('--home-binary', type=Path, help='Use a prebuilt Home with its own embedded HMC')
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, signal.default_int_handler)
    try:
        with tempfile.TemporaryDirectory(prefix='home-lab-') as temp:
            run(Path(temp), args.check, args.home_binary)
    except KeyboardInterrupt:
        pass