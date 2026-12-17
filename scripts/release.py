#!/usr/bin/env python3
import argparse
from contextlib import closing, contextmanager
import ctypes
from datetime import datetime, timezone
import fcntl
import hashlib
import json
import os
from pathlib import Path
import plistlib
import shutil
import socket
import sqlite3
import struct
import subprocess
import sys
import tempfile
import time
import uuid
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parent.parent
BIN = ROOT / 'bin'
CANDIDATES = BIN / 'candidates'
SUPPORT = Path.home() / 'Library/Application Support'
DEFAULT_DATA = SUPPORT / 'Sasa'
DEFAULT_APP = Path('/Applications/Sasa.app')
LEGACY_APP = Path('/Applications/Sasa.app')
PREVIEW_APP = BIN / 'Sasa Preview.app'
IDENTITY = Path('Contents/Resources/release.json')
EXECUTABLE = Path('Contents/MacOS/Sasa')
GITHUB_REPOSITORY = 'shenming0821/Sasa'
GITHUB_UPDATE_FEED = f'https://github.com/{GITHUB_REPOSITORY}/releases/latest/download'


def run(*args, **kwargs):
    return subprocess.run([str(arg) for arg in args], check=True, **kwargs)


def read_json(path):
    return json.loads(path.read_text())


def write_json(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False, indent=2) + '\n')
    path.chmod(0o600)


@contextmanager
def locked(path):
    path.parent.mkdir(parents=True, mode=0o700, exist_ok=True)
    with open(path, 'a', opener=lambda name, flags: os.open(name, flags, 0o600)) as handle:
        try:
            fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise RuntimeError(f'正在使用，稍后重试：{path}') from None
        yield


def digest_file(path):
    digest = hashlib.sha256()
    with path.open('rb') as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b''):
            digest.update(chunk)
    return digest.hexdigest()


def set_executable_uuid(executable, value):
    content = bytearray(executable.read_bytes())
    if len(value) != 16 or len(content) < 32 or content[:4] != b'\xcf\xfa\xed\xfe':
        raise RuntimeError('主程序必须是包含 UUID 的 64 位 Mach-O。')
    commands, size = struct.unpack_from('<II', content, 16)
    end = 32 + size
    if end > len(content):
        raise RuntimeError('主程序 Mach-O 加载命令不完整。')
    offset, uuid_offset = 32, None
    for _ in range(commands):
        if offset + 8 > end:
            raise RuntimeError('主程序 Mach-O 加载命令不完整。')
        command, length = struct.unpack_from('<II', content, offset)
        if length < 8 or offset + length > end:
            raise RuntimeError('主程序 Mach-O 加载命令长度无效。')
        if command == 0x1b:
            if length != 24 or uuid_offset is not None:
                raise RuntimeError('主程序必须只包含一个有效 UUID。')
            uuid_offset = offset + 8
        offset += length
    if offset != end or uuid_offset is None:
        raise RuntimeError('主程序必须只包含一个有效 UUID。')
    content[uuid_offset:uuid_offset + 16] = value
    executable.write_bytes(content)


def executable_payload(app):
    with tempfile.TemporaryDirectory(prefix='sasa-payload-') as temporary:
        executable = Path(temporary) / 'Sasa'
        shutil.copy2(app / EXECUTABLE, executable)
        run('codesign', '--remove-signature', executable)
        set_executable_uuid(executable, bytes(16))
        return digest_file(executable)


def inventory(folder):
    records = {}
    for path in sorted(folder.rglob('*')):
        relative = path.relative_to(folder).as_posix()
        if path.is_symlink():
            raise RuntimeError(f'候选版本包含符号链接：{relative}')
        if path.is_file():
            records[relative] = {'sha256': digest_file(path), 'mode': path.stat().st_mode & 0o777}
    return records


def source_identity():
    revision = run('git', 'rev-parse', 'HEAD', cwd=ROOT, capture_output=True, text=True).stdout.strip()
    names = run('git', 'ls-files', '-z', '--cached', '--others', '--exclude-standard', cwd=ROOT, capture_output=True).stdout.split(b'\0')
    digest = hashlib.sha256()
    for name in sorted(set(names) - {b''}):
        path = ROOT / os.fsdecode(name)
        digest.update(name + b'\0')
        if path.is_symlink():
            digest.update(b'link:' + os.fsencode(os.readlink(path)))
        elif path.is_file():
            digest.update(str(path.stat().st_mode & 0o777).encode() + b':' + digest_file(path).encode())
        elif not path.exists():
            digest.update(b'deleted')
        else:
            raise RuntimeError(f'不支持的源码项：{path}')
    return revision, digest.hexdigest()


def configure_channel(app, identity, channel):
    identity = dict(identity, channel=channel)
    write_json(app / IDENTITY, identity)
    preview = channel == 'preview'
    name = 'Sasa Preview' if preview else 'Sasa'
    bundle_id = 'com.shenming.sasa.preview' if preview else 'com.shenming.sasa'
    set_executable_uuid(app / EXECUTABLE, uuid.uuid5(uuid.NAMESPACE_URL, bundle_id + '/' + identity['buildID']).bytes)
    metadata = {
        'CFBundleExecutable': 'Sasa', 'CFBundleIdentifier': bundle_id,
        'CFBundleName': name, 'CFBundleDisplayName': name,
        'CFBundleIconFile': 'SasaPreview.icns' if preview else 'Sasa.icns',
        'CFBundlePackageType': 'APPL', 'CFBundleShortVersionString': identity['version'],
        'CFBundleVersion': identity['buildNumber'], 'NSHighResolutionCapable': True,
        'NSLocalNetworkUsageDescription': 'Sasa 需要连接你配置的局域网模型服务，以发送任务并接收回复。',
    }
    with (app / 'Contents/Info.plist').open('wb') as handle:
        plistlib.dump(metadata, handle)


def sign(app):
    signing = os.environ.get('SASA_CODESIGN_IDENTITY')
    if signing is None:
        probe = subprocess.run(['security', 'find-certificate', '-c', 'Sasa Dev', '-Z', os.path.expanduser('~/Library/Keychains/login.keychain-db')], capture_output=True)
        signing = 'Sasa Dev' if probe.returncode == 0 else '-'
    with (app / 'Contents/Info.plist').open('rb') as handle:
        identifier = plistlib.load(handle)['CFBundleIdentifier']
    options = ['--timestamp', '--options', 'runtime'] if signing.startswith('Developer ID Application:') else ['--timestamp=none']
    run('codesign', '--force', '--sign', signing, *options, app / 'Contents/Frameworks/libghostty.dylib')
    run('codesign', '--force', '--sign', signing, *options, '--identifier', identifier, app)
    run('codesign', '--verify', '--deep', '--strict', app)


def register(app):
    tool = Path('/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister')
    if tool.exists():
        with (app / 'Contents/Info.plist').open('rb') as handle:
            identifier = plistlib.load(handle)['CFBundleIdentifier']
        backups = app.parent / '.Sasa-releases'
        for metadata in sorted(backups.glob('*/*.app/Contents/Info.plist')):
            with metadata.open('rb') as handle:
                backup_identifier = plistlib.load(handle).get('CFBundleIdentifier')
            if backup_identifier == identifier:
                subprocess.run([str(tool), '-u', str(metadata.parents[1])],
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        run(tool, '-f', app)


def make_icons(resources, temporary):
    base = ROOT / 'assets/app-icon.png'
    badge = temporary / 'preview.svg'
    svg = (ROOT / 'assets/app-icon.svg').read_text()
    badge.write_text(svg.replace('</svg>', '<rect x="716" y="716" width="288" height="288" rx="70" fill="#7544C4"/><path d="M806 934V786H865C934 786 934 870 865 870H806" fill="none" stroke="white" stroke-width="25" stroke-linejoin="round"/></svg>'))
    preview = temporary / 'preview.png'
    run('sips', '-s', 'format', 'png', badge, '--out', preview, stdout=subprocess.DEVNULL)
    for source, name in [(base, 'Sasa'), (preview, 'SasaPreview')]:
        iconset = temporary / f'{name}.iconset'
        iconset.mkdir()
        for size in [16, 32, 128, 256, 512]:
            for scale, suffix in [(1, ''), (2, '@2x')]:
                pixels = size * scale
                run('sips', '-z', pixels, pixels, source, '--out', iconset / f'icon_{size}x{size}{suffix}.png', stdout=subprocess.DEVNULL)
        run('iconutil', '-c', 'icns', iconset, '-o', resources / f'{name}.icns')


def build():
    revision, source_digest = source_identity()
    now = datetime.now(timezone.utc)
    build_id = now.strftime('%Y%m%dT%H%M%SZ') + '-' + source_digest[:10] + '-' + uuid.uuid4().hex[:6]
    identity = {
        'channel': 'preview', 'buildID': build_id, 'sourceVersion': revision,
        'sourceDigest': source_digest, 'version': '0.1.0', 'schemaVersion': 10,
        'buildNumber': f'{(now.date() - datetime(2026, 1, 1).date()).days + 1}.{now.hour}.{now.minute}', 'builtAt': now.isoformat(),
    }
    feed = os.environ.get('SASA_UPDATE_FEED', GITHUB_UPDATE_FEED).rstrip('/')
    if feed:
        address = urlsplit(feed)
        if address.scheme != 'https' or not address.hostname or address.username or address.password or address.query or address.fragment:
            raise RuntimeError('SASA_UPDATE_FEED 需要 HTTPS 静态目录地址。')
        identity['updateFeed'] = feed
    CANDIDATES.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='.build-', dir=CANDIDATES) as temporary:
        temporary = Path(temporary)
        app = temporary / 'Sasa Preview.app'
        contents = app / 'Contents'
        resources = contents / 'Resources'
        (contents / 'MacOS').mkdir(parents=True)
        (resources / 'licenses').mkdir(parents=True)
        shutil.copy2(ROOT / 'internal/ui/fonts/OFL.txt', resources / 'licenses/MPLUSCodeLatin-OFL.txt')
        shutil.copy2(ROOT / 'THIRD_PARTY_NOTICES/Mayoi-LICENSE', resources / 'licenses/Mayoi-MIT.txt')
        shutil.copy2(ROOT / 'THIRD_PARTY_NOTICES/Lucide-LICENSE', resources / 'licenses/Lucide-ISC-and-Feather-MIT.txt')
        run('python3', ROOT / 'scripts/prepare-ghostty.py', contents)
        package = 'github.com/shenming0821/Sasa/internal/release'
        flags = f'-X {package}.BuildID={build_id} -X {package}.SourceVersion={revision} -X {package}.SourceDigest={source_digest}'
        run(ROOT / 'scripts/go', 'build', '-ldflags', flags, '-o', app / EXECUTABLE, './cmd/desktop', cwd=ROOT)
        make_icons(resources, temporary)
        configure_channel(app, identity, 'preview')
        sign(app)
        if source_identity() != (revision, source_digest):
            raise RuntimeError('构建期间源码发生变化，请重新构建候选版本。')
        write_json(temporary / 'candidate.json', {'identity': identity, 'files': inventory(app), 'payloadDigest': executable_payload(app)})
        for extra in temporary.iterdir():
            if extra.name not in {'Sasa Preview.app', 'candidate.json'}:
                if extra.is_dir():
                    shutil.rmtree(extra)
                else:
                    extra.unlink()
        destination = CANDIDATES / build_id
        temporary.rename(destination)
    link = BIN / 'sasa-preview'
    if link.exists() and not link.is_symlink():
        raise RuntimeError(f'保留既有文件，请手动处理：{link}')
    link.unlink(missing_ok=True)
    link.symlink_to('Sasa Preview.app/Contents/MacOS/Sasa')
    prune_candidates({active_preview_id(), build_id})
    print(f'Preview 候选版本：{build_id}\n启动：./scripts/run-preview {build_id}\n发布：./scripts/promote {build_id}')
    return build_id


def active_preview_id():
    path = PREVIEW_APP / IDENTITY
    return read_json(path)['buildID'] if path.is_file() else None


def prune_candidates(keep):
    for folder in CANDIDATES.iterdir():
        if folder.name in keep or folder.name.startswith('.') or folder.is_symlink() or not folder.is_dir():
            continue
        if {entry.name for entry in folder.iterdir()} != {'candidate.json', PREVIEW_APP.name}:
            continue
        manifest = folder / 'candidate.json'
        if manifest.is_symlink() or not manifest.is_file():
            continue
        try:
            identity = read_json(manifest)['identity']
        except (ValueError, KeyError, TypeError):
            continue
        if not isinstance(identity, dict):
            continue
        if identity.get('channel') == 'preview' and identity.get('buildID') == folder.name:
            shutil.rmtree(folder)


def link_active_candidate(build_id):
    app, identity, files = candidate(build_id)
    if app.is_symlink():
        return
    if read_json(PREVIEW_APP / IDENTITY) != identity or inventory(PREVIEW_APP) != files:
        raise RuntimeError('公共 Preview 与候选产物不一致。')
    with tempfile.TemporaryDirectory(prefix='.deduplicate-', dir=BIN) as temporary:
        backup = Path(temporary) / app.name
        app.rename(backup)
        try:
            app.symlink_to(os.path.relpath(PREVIEW_APP, app.parent), target_is_directory=True)
        except BaseException:
            backup.rename(app)
            raise


def candidate(build_id):
    if not build_id or Path(build_id).name != build_id or build_id in {'.', '..'}:
        raise RuntimeError('请提供完整的候选构建 ID。')
    folder = CANDIDATES / build_id
    if folder.is_symlink():
        raise RuntimeError('候选版本目录不能为符号链接。')
    manifest = read_json(folder / 'candidate.json')
    app = folder / 'Sasa Preview.app'
    if app.is_symlink() and app.resolve() != PREVIEW_APP.resolve():
        raise RuntimeError('候选版本链接必须指向公共 Preview。')
    if not app.exists():
        raise RuntimeError('此候选使用旧版应用命名，请重新构建 Sasa Preview。')
    if manifest['identity']['buildID'] != build_id or manifest['identity']['channel'] != 'preview':
        raise RuntimeError('候选版本身份不匹配。')
    if inventory(app) != manifest['files'] or read_json(app / IDENTITY) != manifest['identity']:
        raise RuntimeError('候选产物校验失败，请重新构建和验收。')
    run('codesign', '--verify', '--deep', '--strict', app)
    return app, manifest['identity'], manifest['files']


def application_executable(app):
    # Rollback and the existing Preview may still contain the pre-rename binary.
    metadata = app / 'Contents/Info.plist'
    if metadata.exists():
        with metadata.open('rb') as handle:
            name = plistlib.load(handle).get('CFBundleExecutable')
        if name not in {'Sasa', 'Sasa'}:
            raise RuntimeError(f'应用主程序名称无效：{app}')
        return app / 'Contents/MacOS' / name
    return app / EXECUTABLE


class MacOS:
    def running(self, app):
        executable = str(application_executable(app).resolve())
        library = ctypes.CDLL('/usr/lib/libproc.dylib')
        library.proc_pidpath.argtypes = [ctypes.c_int, ctypes.c_void_p, ctypes.c_uint32]
        library.proc_pidpath.restype = ctypes.c_int
        pids = run('/bin/ps', '-axo', 'pid=', capture_output=True, text=True).stdout.split()
        matches = []
        for value in pids:
            buffer = ctypes.create_string_buffer(4096)
            if library.proc_pidpath(int(value), buffer, len(buffer)) > 0 and os.fsdecode(buffer.value) == executable:
                matches.append(int(value))
        return matches

    def stop(self, app, timeout):
        pids = self.running(app)
        for pid in pids:
            control = Path.home() / f'Library/Caches/Sasa/control/{pid}.sock'
            if control.exists():
                with socket.socket(socket.AF_UNIX) as connection:
                    connection.settimeout(2)
                    connection.connect(str(control))
                    connection.sendall(json.dumps({'action': 'quit', 'executable': str(application_executable(app).resolve())}).encode() + b'\n')
                    if connection.recv(64) != b'accepted\n':
                        raise RuntimeError(f'应用拒绝退出请求：{app}')
            else:
                script = f"ObjC.import('AppKit'); var app = $.NSRunningApplication.runningApplicationWithProcessIdentifier({pid}); if (!app.isNil()) app.terminate();"
                run('osascript', '-l', 'JavaScript', '-e', script, timeout=10, capture_output=True)
        deadline = time.monotonic() + timeout
        while self.running(app):
            if time.monotonic() >= deadline:
                raise RuntimeError(f'应用尚未正常退出，请处理窗口中的任务或未保存内容提示；旧版请按 ⌘Q 退出后重试：{app}')
            time.sleep(0.3)

    def open_app(self, app, arguments, log):
        command = ['/usr/bin/open', '-n', '-a', str(app.resolve()), '--stdout', str(log), '--stderr', str(log)]
        for name in ['PATH', 'CODEX_HOME', 'CLAUDE_CONFIG_DIR']:
            if name in os.environ:
                command.extend(['--env', f'{name}={os.environ[name]}'])
        run(*command, '--args', *arguments, timeout=15, capture_output=True, text=True)

    def launch(self, app, data, identity, timeout, work):
        token = uuid.uuid4().hex
        ready = work / ('ready-' + token + '.json')
        log = work / ('startup-' + token + '.log')
        self.open_app(app, ['-data-dir', str(data), '-ready-file', str(ready), '-launch-token', token], log)
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if ready.exists():
                ack = read_json(ready)
                if ack.get('token') != token or ack.get('pid') not in self.running(app) or ack.get('buildID') != identity['buildID'] or ack.get('channel') != identity['channel'] or Path(ack.get('dataDir', '')).resolve() != data.resolve():
                    raise RuntimeError(f'启动确认不匹配：{ready}')
                time.sleep(1)
                if ack['pid'] in self.running(app):
                    return
                raise RuntimeError(f'窗口初始化后进程退出，日志：{log}')
            time.sleep(0.2)
        raise RuntimeError(f'等待窗口初始化超时，日志：{log}')

    def reopen(self, app, data, work):
        log = work / ('reopen-' + uuid.uuid4().hex[:8] + '.log')
        self.open_app(app, ['-data-dir', str(data)], log)
        time.sleep(1)
        if not self.running(app):
            raise RuntimeError(f'上一版已恢复，但重开失败，日志：{log}')


def snapshot_data(data, backup):
    backup.mkdir(mode=0o700)
    for source in data.iterdir():
        if source.name in {'sasa.lock', 'sasa.db', 'sasa.db-wal', 'sasa.db-shm'}:
            continue
        if source.is_symlink():
            raise RuntimeError(f'数据目录含符号链接，请先处理：{source}')
        if source.is_dir():
            shutil.copytree(source, backup / source.name, symlinks=True)
        else:
            shutil.copy2(source, backup / source.name)
    database = data / 'sasa.db'
    if database.exists():
        with closing(sqlite3.connect(database.as_uri() + '?mode=rw', uri=True)) as source:
            source.execute('PRAGMA query_only=ON')
            with closing(sqlite3.connect(backup / 'sasa.db')) as target:
                source.backup(target)
                if target.execute('PRAGMA quick_check').fetchone()[0] != 'ok':
                    raise RuntimeError('数据库备份校验失败。')
        (backup / 'sasa.db').chmod(0o600)


def restore_data(data, backup):
    for entry in data.iterdir():
        if entry.name != 'sasa.lock':
            if entry.is_dir() and not entry.is_symlink():
                shutil.rmtree(entry)
            else:
                entry.unlink()
    for entry in backup.iterdir():
        if entry.is_dir():
            shutil.copytree(entry, data / entry.name, symlinks=True)
        else:
            shutil.copy2(entry, data / entry.name)


def validate_destination(app, data):
    if app.suffix != '.app' or app.is_symlink() or data.is_symlink():
        raise RuntimeError('应用必须是普通 .app 目录，应用和数据目录不能是符号链接。')
    if app == PREVIEW_APP or CANDIDATES in app.parents or app in data.parents or data in app.parents or app == data:
        raise RuntimeError('正式版安装位置、候选目录与数据目录必须相互独立。')
    backups = app.parent / '.Sasa-releases'
    if backups == data or backups in data.parents or data in backups.parents:
        raise RuntimeError('正式版数据目录与发布备份目录必须相互独立。')
    marker = data / 'release-channel'
    if data.resolve() == (SUPPORT / 'Sasa Preview').resolve() or (marker.exists() and marker.read_text().strip() != 'stable'):
        raise RuntimeError('正式版必须使用正式版数据目录。')
    if app.exists():
        with (app / 'Contents/Info.plist').open('rb') as handle:
            if plistlib.load(handle).get('CFBundleIdentifier') != 'com.shenming.sasa':
                raise RuntimeError('目标位置已有其他应用，请选择 Sasa 正式版位置。')


def point_installed_entries(app):
    if LEGACY_APP != app and LEGACY_APP.is_symlink() and LEGACY_APP.resolve() == app.resolve():
        LEGACY_APP.unlink()
    named = BIN / 'Sasa.app'
    if not named.exists() and not named.is_symlink():
        named.symlink_to(app, target_is_directory=True)
    command = BIN / 'sasa'
    if command.is_symlink() and os.readlink(command) == 'Sasa.app/Contents/MacOS/Sasa':
        command.unlink()


def prune_release_snapshots(current, app, data):
    platform = MacOS()
    try:
        folders = list(current.parent.iterdir())
    except OSError as error:
        print(f'无法枚举旧快照：{error}', file=sys.stderr)
        return
    for folder in folders:
        if folder == current or folder.is_symlink() or not folder.is_dir():
            continue
        build_id, _, suffix = folder.name.rpartition('-')
        if not build_id or len(suffix) != 8 or any(c not in '0123456789abcdef' for c in suffix):
            continue
        record = folder / 'receipt.json'
        try:
            if record.is_symlink() or not record.is_file():
                continue
            receipt = read_json(record)
            if (not isinstance(receipt, dict) or receipt.get('buildID') != build_id
                    or receipt.get('app') != str(app) or receipt.get('data') != str(data)
                    or receipt.get('state') not in ('installed', 'rolled-back')):
                continue
            if any(platform.running(bundle) for bundle in folder.glob('*.app')):
                print(f'旧版应用仍在运行，快照留待下次安装清理：{folder}', file=sys.stderr)
                continue
            # Keep the receipt until the payload is gone so failed deletions can be retried.
            for entry in folder.iterdir():
                if entry == record:
                    continue
                if entry.is_dir() and not entry.is_symlink():
                    shutil.rmtree(entry)
                else:
                    entry.unlink()
            record.unlink()
            folder.rmdir()
        except (OSError, ValueError, RuntimeError, subprocess.SubprocessError, plistlib.InvalidFileException) as error:
            print(f'旧快照清理暂缓：{folder}（{error}）', file=sys.stderr)


def promote(build_id, app, data, check=False):
    source, identity, expected_files = candidate(build_id)
    validate_destination(app, data)
    legacy_install = app == DEFAULT_APP and app != LEGACY_APP and LEGACY_APP.exists() and not LEGACY_APP.is_symlink()
    if legacy_install:
        validate_destination(LEGACY_APP, data)
    if check:
        print(json.dumps({'candidate': identity, 'app': str(app), 'data': str(data)}, ensure_ascii=False, indent=2))
        return
    app.parent.mkdir(parents=True, exist_ok=True)
    releases = app.parent / '.Sasa-releases'
    releases.mkdir(mode=0o700, exist_ok=True)
    with locked(releases / 'release.lock'):
        work = releases / (build_id + '-' + uuid.uuid4().hex[:8])
        work.mkdir(mode=0o700)
        stage = work / 'Sasa.app'
        shutil.copytree(source, stage)
        if inventory(stage) != expected_files:
            raise RuntimeError('复制期间候选产物发生变化，请重新核对候选版本。')
        configure_channel(stage, identity, 'stable')
        sign(stage)
        if executable_payload(source) != executable_payload(stage):
            raise RuntimeError('晋升后的程序与候选版本不一致。')
        snapshot_data(data, work / 'data-before')
        receipt = {'buildID': build_id, 'app': str(app), 'data': str(data), 'identity': dict(identity, channel='stable'), 'state': 'prepared'}
        write_json(work / 'receipt.json', receipt)
        legacy = BIN / 'Sasa.app'
        if app.exists():
            app.rename(work / 'previous.app')
        elif legacy_install:
            shutil.copytree(LEGACY_APP, work / 'previous.app')
        elif data == DEFAULT_DATA and legacy != app and legacy.exists():
            shutil.copytree(legacy, work / 'previous.app')
        try:
            stage.rename(app)
        except BaseException:
            if (work / 'previous.app').exists():
                (work / 'previous.app').rename(app)
            raise
        receipt['state'] = 'installed'
        receipt['installedFiles'] = inventory(app)
        write_json(work / 'receipt.json', receipt)
        write_json(releases / 'latest.json', {'transaction': work.name})
        try:
            register(app)
        except (OSError, subprocess.SubprocessError) as error:
            print(f'正式版已就位，启动服务注册失败：{error}。', file=sys.stderr)
        if app == DEFAULT_APP and data == DEFAULT_DATA:
            try:
                point_installed_entries(app)
                if app != LEGACY_APP and LEGACY_APP.exists() and not LEGACY_APP.is_symlink():
                    LEGACY_APP.rename(work / 'legacy-installed.app')
            except OSError as alias_error:
                print(f'正式版已更新，应用入口清理失败：{alias_error}。请从 {app} 启动。', file=sys.stderr)
        prune_release_snapshots(work, app, data)
        print(f'正式版已就位，将在下次启动时生效：{build_id}\n应用：{app}\n恢复资料：{work}')


def rollback(app, data, timeout, restore=False, platform=None):
    validate_destination(app, data)
    platform = platform or MacOS()
    releases = app.parent / '.Sasa-releases'
    with locked(releases / 'release.lock'):
        name = read_json(releases / 'latest.json')['transaction']
        if Path(name).name != name or name in {'.', '..'}:
            raise RuntimeError('恢复记录路径无效。')
        work = releases / name
        receipt = read_json(work / 'receipt.json')
        previous = work / 'previous.app'
        if receipt['state'] != 'installed' or receipt['app'] != str(app) or receipt['data'] != str(data) or not previous.exists():
            raise RuntimeError('没有可用于此应用及数据目录的上一版应用。')
        if inventory(app) != receipt['installedFiles']:
            raise RuntimeError('正式版文件已变化，请先核对恢复记录。')
        platform.stop(app, timeout)
        with locked(data / 'sasa.lock'):
            before_db = work / 'data-before/sasa.db'
            current_db = data / 'sasa.db'
            versions = []
            for database in [before_db, current_db]:
                if database.exists():
                    with closing(sqlite3.connect(database.as_uri() + '?mode=rw', uri=True)) as connection:
                        connection.execute('PRAGMA query_only=ON')
                        versions.append(connection.execute('PRAGMA user_version').fetchone()[0])
                else:
                    versions.append(0)
            if versions[0] != versions[1] and not restore:
                raise RuntimeError('数据格式已变化。核对升级后的新增内容后，使用 --restore-data 恢复升级前的数据。')
            snapshot_data(data, work / ('data-before-rollback-' + uuid.uuid4().hex[:8]))
            app.rename(work / 'rolled-back.app')
            try:
                previous.rename(app)
            except BaseException:
                (work / 'rolled-back.app').rename(app)
                raise
            if restore:
                restore_data(data, work / 'data-before')
        receipt['state'] = 'rolled-back'
        write_json(work / 'receipt.json', receipt)
        register(app)
        if app == DEFAULT_APP and data == DEFAULT_DATA:
            point_installed_entries(app)
        platform.reopen(app, data, work)
        print(f'已恢复上一版：{app}\n恢复记录：{work}')


def run_preview(build_id, timeout):
    source, identity, expected_files = candidate(build_id)
    platform = MacOS()
    with locked(BIN / 'preview.lock'):
        previous_id = active_preview_id()
        logs = SUPPORT / 'Sasa Preview/release-logs'
        logs.mkdir(parents=True, mode=0o700, exist_ok=True)
        with tempfile.TemporaryDirectory(prefix='.preview-', dir=BIN) as temporary:
            stage = Path(temporary) / 'Sasa Preview.app'
            previous = Path(temporary) / 'previous.app'
            if not source.is_symlink():
                shutil.copytree(source, stage)
                if inventory(stage) != expected_files:
                    raise RuntimeError('复制期间候选产物发生变化，请重新核对候选版本。')
            platform.stop(PREVIEW_APP, timeout)
            if stage.exists() and PREVIEW_APP.exists():
                PREVIEW_APP.rename(previous)
            try:
                if stage.exists():
                    stage.rename(PREVIEW_APP)
                register(PREVIEW_APP)
                platform.launch(PREVIEW_APP, SUPPORT / 'Sasa Preview', identity, timeout, logs)
            except BaseException:
                if not source.is_symlink() and PREVIEW_APP.exists() and not stage.exists():
                    PREVIEW_APP.rename(stage)
                if previous.exists():
                    previous.rename(PREVIEW_APP)
                raise
        link_active_candidate(build_id)
        if previous_id != build_id:
            prune_candidates({build_id})
        print(f'Preview 已启动：{build_id}\n正式版继续运行。')


def main():
    parser = argparse.ArgumentParser(description='Sasa 本机 Preview 构建、验收与正式版晋升')
    commands = parser.add_subparsers(dest='command', required=True)
    builder = commands.add_parser('build')
    builder.add_argument('channel', nargs='?', choices=['preview'], default='preview')
    for command in ['run-preview', 'promote', 'rollback']:
        action = commands.add_parser(command)
        if command != 'rollback':
            action.add_argument('build_id', nargs='?' if command == 'run-preview' else None)
        if command != 'promote':
            action.add_argument('--timeout', type=float, default=30)
        if command != 'run-preview':
            action.add_argument('--app', type=Path, default=DEFAULT_APP)
            action.add_argument('--data-dir', type=Path, default=DEFAULT_DATA)
        if command == 'promote':
            action.add_argument('--check', action='store_true')
        if command == 'rollback':
            action.add_argument('--restore-data', action='store_true')
    args = parser.parse_args()
    if getattr(args, 'timeout', 1) <= 0:
        parser.error('--timeout 必须大于 0。')
    from delivery import Queue
    with Queue(BIN).acquire(args.command):
        execute(args)


def execute(args):
    if args.command == 'rollback':
        rollback(args.app.expanduser().absolute(), args.data_dir.expanduser().absolute(), args.timeout, args.restore_data)
        return
    with locked(BIN / 'build.lock'):
        if args.command == 'build':
            build()
        elif args.command == 'run-preview':
            build_id = args.build_id
            if build_id is None:
                entries = sorted(path.name for path in CANDIDATES.iterdir() if not path.name.startswith('.') and (path / 'candidate.json').is_file())
                if not entries:
                    raise RuntimeError('请先执行 ./scripts/build preview。')
                active_id = active_preview_id()
                if len(entries) == 2 and active_id in entries:
                    entries.remove(active_id)
                build_id = entries[-1]
            run_preview(build_id, args.timeout)
        else:
            promote(args.build_id, args.app.expanduser().absolute(), args.data_dir.expanduser().absolute(), args.check)


if __name__ == '__main__':
    try:
        main()
    except (OSError, ValueError, KeyError, RuntimeError, subprocess.SubprocessError, sqlite3.Error) as error:
        print(f'Sasa：{error}', file=sys.stderr)
        sys.exit(1)
