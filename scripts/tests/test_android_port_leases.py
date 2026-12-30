"""Prove isolation even while no emulator or ADB process is listening yet."""
import multiprocessing
from pathlib import Path
import socket
import sys
import tempfile
from types import SimpleNamespace
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from integration.android_simulator import AndroidSimulator


def simulator(root, save=lambda: None):
    return AndroidSimulator(SimpleNamespace(android_sdk=root), root, root, root.name,
                            None, {}, {}, {}, save)


def hold(pipe):
    with tempfile.TemporaryDirectory() as tmp:
        sim = simulator(Path(tmp))
        try:
            pipe.send((sim.console, sim.port))
            if pipe.poll(30):
                pipe.recv()
        finally:
            sim.close()
            pipe.close()


class PortLeaseTests(unittest.TestCase):
    def test_parallel_runners_before_service_bind(self):
        ctx = multiprocessing.get_context('spawn')
        parent, child = ctx.Pipe()
        proc = ctx.Process(target=hold, args=(child,))
        proc.start()
        child.close()
        try:
            self.assertTrue(parent.poll(15))
            console, adb = parent.recv()
            with tempfile.TemporaryDirectory() as tmp:
                sim = simulator(Path(tmp))
                try:
                    self.assertTrue({console, console+1, adb}.isdisjoint(
                        {sim.console, sim.console+1, sim.port}), (console, sim.console))
                finally:
                    sim.close()
        finally:
            parent.send(None)
            parent.close()
            proc.join(15)
        self.assertEqual(proc.exitcode, 0)

    def test_both_tcp_ports_are_probed_and_close_releases(self):
        with tempfile.TemporaryDirectory() as tmp:
            first = simulator(Path(tmp))
            port = first.console
            first.close()
        for offset in (0, 1):
            with socket.socket() as busy, tempfile.TemporaryDirectory() as tmp:
                busy.bind(('127.0.0.1', port+offset))
                other = simulator(Path(tmp))
                try:
                    self.assertNotEqual(other.console, port)
                finally:
                    other.close()
        with tempfile.TemporaryDirectory() as tmp:
            again = simulator(Path(tmp))
            try:
                self.assertEqual(again.console, port)
            finally:
                again.close()


    def test_lease_lifetime_includes_server_and_init_failure(self):
        state = {}
        with tempfile.TemporaryDirectory() as tmp:
            sim = simulator(Path(tmp))
            try:
                for port in (sim.console, sim.console+1, sim.port):
                    with socket.socket(type=socket.SOCK_DGRAM) as lock:
                        with self.assertRaises(OSError):
                            lock.bind(('127.0.0.1', port))
                    with socket.socket() as tcp:
                        tcp.bind(('127.0.0.1', port))
            finally:
                sim.close()
        def fail():
            raise RuntimeError('save_failed')
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            with self.assertRaisesRegex(RuntimeError, 'save_failed'):
                AndroidSimulator(SimpleNamespace(android_sdk=root), root, root, 'test',
                                 None, {}, {}, state, fail)
            for port in (state['console_port'], state['console_port']+1, state['adb_server_port']):
                with socket.socket(type=socket.SOCK_DGRAM) as lock:
                    lock.bind(('127.0.0.1', port))
