import os
from pathlib import Path
import select
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

from delivery import Queue


class DeliveryTests(unittest.TestCase):
    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.queue = Queue(temporary.name)
        env = patch.dict(os.environ, SASA_DELIVERY_TOKEN='')
        env.start()
        self.addCleanup(env.stop)

    def worker(self, name):
        program = """
import sys
from delivery import Queue
with Queue(sys.argv[1]).acquire(sys.argv[2]):
    print('entered', flush=True)
    sys.stdin.readline()
"""
        process = subprocess.Popen(
            [sys.executable, '-B', '-c', program, str(self.queue.directory.parent), name],
            cwd=Path(__file__).parent, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)
        self.addCleanup(process.communicate)
        self.addCleanup(process.kill)
        return process

    def expect(self, process, message):
        self.assertTrue(select.select([process.stdout], [], [], 8)[0], message)
        self.assertIn(message, process.stdout.readline())

    def test_fifo_across_processes_and_crash_recovery(self):
        first = self.worker('first')
        self.expect(first, 'entered')
        second = self.worker('second')
        self.expect(second, 'first，本任务等待第 1 位')
        third = self.worker('third')
        self.expect(third, 'first，本任务等待第 2 位')
        first.kill()
        first.wait(timeout=5)
        self.expect(second, 'entered')
        self.expect(third, 'second，本任务等待第 1 位')
        second.communicate(input='done\n', timeout=5)
        self.expect(third, 'entered')

    def test_preview_reservation_survives_commands_and_yields_on_failure(self):
        with self.queue.acquire('first', 'preview'):
            pass
        ticket, = self.queue.directory.glob('*.ticket')
        waiter = self.worker('second')
        self.expect(waiter, 'first，本任务等待第 1 位')
        os.environ['SASA_DELIVERY_TOKEN'] = ticket.read_text()
        with self.assertRaisesRegex(RuntimeError, '不符'), self.queue.acquire('second', 'finish'):
            pass
        with self.queue.acquire('first', 'renew'):
            pass
        with self.queue.acquire('build'):
            with self.assertRaisesRegex(RuntimeError, '运行中'), self.queue.acquire('promote'):
                pass
        with self.assertRaisesRegex(RuntimeError, 'failed'), self.queue.acquire('promote'):
            raise RuntimeError('failed')
        self.expect(waiter, 'entered')
        with self.assertRaisesRegex(RuntimeError, '失效'), self.queue.acquire('run-preview'):
            pass

    def test_expired_owner_cannot_resume_or_release_a_new_reservation(self):
        with self.queue.acquire('first', 'preview'):
            pass
        ticket, = self.queue.directory.glob('*.ticket')
        old = ticket.read_text()
        os.utime(ticket, (0, 0))
        with self.queue.acquire('first', 'preview'):
            pass
        os.environ['SASA_DELIVERY_TOKEN'] = old
        with self.assertRaisesRegex(RuntimeError, '失效'), self.queue.acquire('first', 'finish'):
            pass
        os.environ['SASA_DELIVERY_TOKEN'] = ticket.read_text()
        with self.queue.acquire('first', 'finish'):
            pass
        self.assertFalse(ticket.exists())
