"""FIFO admission for the shared Preview and local installation."""
from contextlib import contextmanager
import fcntl
import os
from pathlib import Path
import re
import time
import uuid


LEASE_SECONDS = 15 * 60


def try_lock(handle):
    try:
        fcntl.flock(handle, fcntl.LOCK_EX | fcntl.LOCK_NB)
        return True
    except BlockingIOError:
        return False


class Queue:
    def __init__(self, public_bin):
        self.directory = Path(public_bin) / 'delivery'

    @contextmanager
    def entries(self):
        # Serialize ticket allocation and handoff only. Each live process
        # keeps its own ticket locked, including during long installations.
        self.directory.mkdir(mode=0o700, parents=True, exist_ok=True)
        with (self.directory / 'queue.lock').open('a') as guard:
            fcntl.flock(guard, fcntl.LOCK_EX)
            active = []
            for path in sorted(self.directory.glob('*.ticket')):
                with path.open() as handle:
                    if try_lock(handle) and path.stat().st_mtime <= time.time():
                        path.unlink()
                        continue
                active.append(path)
            yield active

    def status(self):
        with self.entries() as entries:
            for position, path in enumerate(entries):
                print('当前任务' if position == 0 else f'等待第 {position} 位', path.stem.split('-', 1)[1])
            if not entries:
                print('交付队列空闲')

    @contextmanager
    def acquire(self, name, action='command'):
        if not re.fullmatch(r'[a-zA-Z0-9][a-zA-Z0-9_-]{0,79}', name):
            raise RuntimeError('无效的交付任务名。')
        token = os.environ.get('SASA_DELIVERY_TOKEN')
        if action in ('integrate', 'renew', 'finish') and not token:
            raise RuntimeError('请指定 SASA_DELIVERY_TOKEN。')
        with self.entries() as entries:
            if token:
                if not entries or entries[0].read_text() != token:
                    raise RuntimeError('交付凭据已失效，请重新排队验收。')
                path = entries[0]
                if action != 'command' and path.stem.split('-', 1)[1] != name:
                    raise RuntimeError('交付凭据与验收任务不符。')
                handle = path.open()
                if not try_lock(handle):
                    handle.close()
                    raise RuntimeError('当前任务仍有交付命令运行中。')
                os.utime(path)
            else:
                number = int(entries[-1].name.split('-', 1)[0]) + 1 if entries else 1
                path = self.directory / f'{number:016d}-{name}.ticket'
                handle = path.open('x+')
                fcntl.flock(handle, fcntl.LOCK_EX)
        keep = False
        with handle:
            try:
                if not token:
                    self.wait(path)
                    if action == 'preview':
                        token = uuid.uuid4().hex
                        handle.write(token)
                        handle.flush()
                yield
                keep = bool(token) and action != 'finish'
            finally:
                with self.entries():
                    if keep:
                        # Between commands the agent may disappear. Expire only
                        # idle reservations, never an operation holding flock.
                        expiry = time.time() + LEASE_SECONDS
                        os.utime(path, (expiry, expiry))
                    else:
                        path.unlink()
                    handle.close()
        if keep and action == 'preview':
            print(f'交付凭据 SASA_DELIVERY_TOKEN={token}', flush=True)

    def wait(self, path):
        previous = None
        while True:
            with self.entries() as entries:
                position = entries.index(path)
                if position == 0:
                    return
                owner = entries[0].stem.split('-', 1)[1]
            if (owner, position) != previous:
                print(f'当前任务 {owner}，本任务等待第 {position} 位', flush=True)
                previous = owner, position
            time.sleep(0.5)
