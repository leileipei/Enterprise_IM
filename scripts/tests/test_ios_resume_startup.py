"""A cold Xcode build precedes the first iOS phase. It cannot extend later phases."""
from pathlib import Path
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from integration.mobile_resume import control


class IOSStartupTests(unittest.TestCase):
    def simulate(self, start_at, **options):
        result = {'phases':[]}
        actions = []
        stopped = threading.Event()
        elapsed = [0]
        def read():
            elapsed[0] += 10
            if elapsed[0] < start_at:
                return {}
            return dict(phase='pause-read',pid=35,probe='owned')
        with tempfile.TemporaryDirectory() as folder, patch.object(stopped,'wait',return_value=False), \
                patch('integration.mobile_resume.time.monotonic', side_effect=lambda:elapsed[0]):
            control(result,Path(folder),'owned',stopped,read,lambda pid:self.assertEqual(pid,35),
                    actions.append,actions.append,**options)
        return result, actions, elapsed[0]

    def test_slow_build_does_not_consume_runtime_deadline(self):
        result, actions, elapsed = self.simulate(130, install_deadline=900)
        self.assertEqual(actions,['pause-read'])
        self.assertEqual(result['phases'],['pause-read'])
        self.assertEqual(result['first_marker_ms'],130000)
        self.assertEqual(result['error'],'TimeoutError:mobile_resume_phase_resume-fresh')
        self.assertEqual(elapsed,230)

    def test_missing_first_marker_still_times_out(self):
        result, actions, elapsed = self.simulate(1000, install_deadline=900)
        self.assertEqual(actions,[])
        self.assertEqual(result['error'],'TimeoutError:mobile_resume_phase_pause-read')
        self.assertEqual(elapsed,900)

    def test_preinstalled_android_keeps_phase_limit(self):
        result, actions, elapsed = self.simulate(130)
        self.assertEqual(actions,[])
        self.assertEqual(result['error'],'TimeoutError:mobile_resume_phase_pause-read')
        self.assertEqual(elapsed,100)
