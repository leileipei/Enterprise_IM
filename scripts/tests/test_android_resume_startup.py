"""Cold readiness after am's own timeout must never hide a restart."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from integration import mobile_resume as resume

PROBE = 'a'*32
ACTIVITY = 'Activity: com.enterpriseim.client/.MainActivity'
OK = 'Status: ok\n' + ACTIVITY + '\nComplete\n'
SLOW = 'Status: timeout\nLaunchState: UNKNOWN (-1)\n' + ACTIVITY + '\nWaitTime: 10215\nComplete\n'
CONFIRM = ('  Window #7 Window{c972594 u0 com.enterpriseim.client/com.enterpriseim.client.MainActivity}:\n'
           '    mDisplayId=0 taskId=8 mSession=Session{d99dd01 123:u0a10150}\n'
           '    mObscured=false\n    Surface: shown=true mDrawState=HAS_DRAWN mLastHidden=false\n'
           '    isOnScreen=true\n    isVisible=true\n')
MARKER = dict(status='running', probe=PROBE, pid=123, phase='pause-read', lifecycle=[], background_ms=[])


class Device:
    serial = 'emulator-5554'
    configuration = {'api': 36}

    def __init__(self, out, overrides):
        self.out = out
        self.state = {}
        self.calls = []
        self.replies = {'resume-start': SLOW, 'resume-pid': '123', 'resume-ready-0': json.dumps(MARKER),
                        'resume-before-confirm': '123', 'resume-confirm': CONFIRM,
                        'resume-after-confirm': '123', 'resume-forward': '51234',
                        'resume-vm': 'I/flutter ( 123): The Dart VM service is listening on http://127.0.0.1:1234/own=/',
                        **overrides}

    def adb(self, label, args, **kwargs):
        self.calls.append(label)
        if label=='resume-confirm' and args!=['shell','dumpsys','window','windows']:
            raise AssertionError('confirmation must not send a second launch intent')
        text = self.replies.get(label, '')
        if isinstance(text, subprocess.CompletedProcess):
            return text
        return subprocess.CompletedProcess(args, 0, stdout=text.encode(), stderr=b'')

    def stop_app(self, label): pass
    def save(self): pass


class AndroidResumeStartupTests(unittest.TestCase):
    def run_case(self, **overrides):
        with tempfile.TemporaryDirectory() as tmp, patch.object(resume.secrets, 'token_hex', return_value=PROBE), \
                patch.object(resume, 'runner') as runner:
            out = Path(tmp)
            (out/'resume-storage.log').write_text('All tests passed.')
            self.sim = Device(out, overrides)
            resume.run_android(self.sim, ['flutter'], lambda *args: None, out)
            runner.assert_called_once()
            return self.sim.calls

    def test_same_live_activity_confirmed_once_before_forward(self):
        calls = self.run_case()
        self.assertEqual(calls.count('resume-start'), 1)
        self.assertEqual(calls.count('resume-confirm'), 1)
        self.assertLess(calls.index('resume-after-confirm'), calls.index('resume-forward'))

    def test_regular_start_does_not_resend_main(self):
        calls = self.run_case(**{'resume-start':OK})
        self.assertNotIn('resume-confirm', calls)

    def test_bad_launch_and_wrong_marker_never_relaunch(self):
        for raw in (SLOW.replace('.MainActivity','.Other'), SLOW+'Error: rejected', OK+SLOW,
                    'Status: timeout', SLOW.replace('Complete',''), 'Status: unknown'):
            with self.subTest(raw=raw), self.assertRaises(ValueError):
                self.run_case(**{'resume-start':raw})
            self.assertNotIn('resume-confirm', self.sim.calls)
        for key, bad in [('pid',124),('phase','done'),('status','failed'),('probe','b'*32),
                         ('lifecycle',['paused']),('background_ms',[1000])]:
            with self.subTest(key=key), self.assertRaises(ValueError):
                self.run_case(**{'resume-ready-0':json.dumps({**MARKER,key:bad})})
            self.assertNotIn('resume-confirm', self.sim.calls)

    def test_marker_not_yet_written_and_transport_failure_are_distinct(self):
        missing = subprocess.CompletedProcess([],1,stdout=b'',stderr=b'cat: marker: No such file or directory\n')
        calls = self.run_case(**{'resume-ready-0':missing,'resume-ready-1':json.dumps(MARKER)})
        self.assertEqual(calls.count('resume-confirm'),1)
        offline = subprocess.CompletedProcess([],1,stdout=b'',stderr=b'adb: device offline')
        with self.assertRaises(ValueError):
            self.run_case(**{'resume-ready-0':offline,'resume-ready-1':json.dumps(MARKER)})
        self.assertNotIn('resume-confirm', self.sim.calls)

    def test_pid_change_repeat_timeout_or_new_activity_blocks_attach(self):
        for label, value in [('resume-before-confirm','124'),('resume-after-confirm','124'),
                             ('resume-confirm',SLOW),('resume-confirm',OK),
                             ('resume-confirm',CONFIRM.replace('.MainActivity','.Other')),
                             ('resume-confirm',CONFIRM.replace('123:', '1234:')),
                             ('resume-confirm',CONFIRM.replace('isVisible=true','isVisible=false')+
                              CONFIRM.replace('.MainActivity','.Other')),
                             ('resume-confirm',CONFIRM.replace('HAS_DRAWN','DRAW_PENDING')),
                             ('resume-confirm',CONFIRM+CONFIRM)]:
            with self.subTest(label=label,value=value), self.assertRaises(ValueError):
                self.run_case(**{label:value})
            self.assertNotIn('resume-forward', self.sim.calls)

    def test_wait_is_bounded(self):
        with patch.object(resume.time,'monotonic',side_effect=[0, 1000, 1001]), self.assertRaises(TimeoutError):
            self.run_case()
        self.assertNotIn('resume-confirm', self.sim.calls)

    def test_export_rechecks_startup_observations(self):
        import hashlib
        from integration.mobile_case_evidence import android_start_checks
        with tempfile.TemporaryDirectory() as tmp:
            def file(name, digest):
                path = Path(tmp)/name
                self.assertEqual(hashlib.sha256(path.read_bytes()).hexdigest(),digest)
                return path

            def replay(**overrides):
                device = Device(tmp, overrides)
                rows = []
                def add(label, args):
                    data = device.replies[label].encode()
                    (Path(tmp)/('android-'+label+'.log')).write_bytes(data)
                    digest = hashlib.sha256(data).hexdigest()
                    rows.append(dict(label=label, arguments=args, actual_exit=0,
                                     combined_sha256=digest, stdout_sha256=digest))
                pid_args = ['shell','pidof',resume.PACKAGE]
                add('resume-start',resume.ANDROID_LAUNCH)
                add('resume-pid',pid_args)
                add('resume-ready-0',resume.marker_command(PROBE))
                add('resume-before-confirm',pid_args)
                add('resume-confirm',resume.WINDOWS)
                add('resume-after-confirm',pid_args)
                rows.append(dict(label='resume-forward'))
                raw = []
                android_start_checks(dict(commands=rows, configuration=device.configuration,
                                          mobile_resume=MARKER), file, str, raw)
                return raw

            self.assertEqual(len(replay()),6)
            for label, bad in [('resume-confirm',OK),('resume-start',OK),('resume-after-confirm','999'),
                               ('resume-ready-0',json.dumps({**MARKER,'probe':'b'*32}))]:
                with self.subTest(label=label), self.assertRaises(ValueError):
                    replay(**{label:bad})
