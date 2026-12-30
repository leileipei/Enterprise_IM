"""The Android verifier must own the final JDK process, never the SDK cwd."""
import hashlib
import os
from pathlib import Path
import sys
import tempfile
import time
import unittest
from unittest.mock import Mock, patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from integration import commands


class SignerTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        root = Path(tmp.name).resolve()
        self.cwd = root / 'private'
        self.sdk = root / 'tools'
        self.java = root / 'jdk/bin/java'
        self.java.parent.mkdir(parents=True)
        self.java.write_bytes(b'owned-jdk')
        self.digest = hashlib.sha256(self.java.read_bytes()).hexdigest()
        self.proc = Mock(pid=321)
        self.proc.poll.return_value = None
        self.final = dict(pid=321, pgid=321, uid=os.getuid(), start_time='start',
                          workdir=str(self.cwd), executable_path=str(self.java),
                          executable_sha256=self.digest)
        self.shell = dict(self.final, executable_path='/bin/bash', workdir=str(self.sdk))

    def observe(self, *samples):
        with patch.object(commands, 'process_fingerprint', side_effect=samples):
            return commands.signer_identity(self.proc, self.cwd, self.sdk, self.java,
                                            self.digest, time.monotonic()+1)

    def test_only_register_final_owned_java(self):
        for first in [self.shell, dict(self.shell, workdir=str(self.cwd)), self.final]:
            self.assertEqual(self.observe(first, self.final), self.final)

    def test_drift_or_unrelated_workdir_is_terminal(self):
        for key, value in [('pid', 322), ('pgid', 322), ('uid', os.getuid()+1),
                           ('start_time', 'later'), ('workdir', str(self.sdk)),
                           ('executable_path', '/usr/bin/java'), ('executable_sha256', '0'*64)]:
            with self.subTest(field=key), self.assertRaises(ValueError):
                self.observe(self.shell, dict(self.final, **{key:value}), self.final)
        with self.assertRaises(ValueError):
            self.observe(dict(self.shell, workdir='/'), self.final)

    def test_early_exit_and_deadline_cannot_prove_identity(self):
        self.proc.poll.return_value = 0
        with self.assertRaises(ValueError):
            self.observe(self.final)
        self.proc.poll.return_value = None
        with self.assertRaises(ValueError):
            commands.signer_identity(self.proc, self.cwd, self.sdk, self.java, self.digest, 0)

    def test_expected_ready_identity_not_a_synthetic_pid(self):
        from integration import registry
        with patch.object(registry.sys,'platform','darwin'), \
             patch.object(registry, '_capture', side_effect=[(0,'100 Tue Dec 01 09:10:11 2026 java'), (0,'S')]), \
             patch.object(registry,'_cwd',return_value=str(self.cwd)), \
             patch.object(registry.os,'getpgid',return_value=321), \
             patch.object(registry,'_darwin_java_path',return_value=self.java,create=True), \
             patch.object(registry.shutil,'which',return_value=None):
            self.assertEqual(registry.process_fingerprint(321)['executable_path'],str(self.java))

    def test_mismatched_command_never_launches(self):
        env = {'JAVA_HOME':str(self.java.parents[1]), 'ANDROID_SDK_ROOT':str(self.sdk)}
        with patch.object(commands.subprocess, 'Popen') as launch:
            with self.assertRaisesRegex(ValueError, 'unexpected_signer_command'):
                commands.run_command('signature', 'mobile-android', 'abc', ['other','verify'],
                                     self.cwd, env, self.cwd/'log', time.monotonic()+10, Mock(commit='abc'))
            launch.assert_not_called()

    def test_unknown_or_stalled_launcher_cannot_register_or_signal(self):
        self.cwd.mkdir()
        env = {'JAVA_HOME':str(self.java.parents[1]), 'ANDROID_SDK_ROOT':str(self.sdk)}
        argv = [str(self.sdk/'build-tools/36.0.0/apksigner'), 'verify', '--verbose', '--print-certs',
                str(self.cwd/'build/app/outputs/flutter-apk/app-release.apk')]
        reg = Mock(commit='abc')
        self.proc.poll.side_effect = [None, 0]
        with patch.object(commands.subprocess, 'Popen', return_value=self.proc), \
             patch.object(commands, 'process_fingerprint', return_value=None), \
             patch.object(commands.os, 'killpg') as signal:
            with self.assertRaisesRegex(ValueError, 'signer_identity_absent'):
                commands.run_command('signature', 'mobile-android', 'abc', argv, self.cwd,
                                     env, self.cwd/'log', time.monotonic()+10, reg)
            signal.assert_not_called()
            reg.add.assert_not_called()
            self.proc.wait.assert_called_once()

    def test_signer_keeps_jvm_performance_data_process_local(self):
        self.cwd.mkdir()
        env = {'JAVA_HOME':str(self.java.parents[1]), 'ANDROID_SDK_ROOT':str(self.sdk),
               'JAVA_TOOL_OPTIONS':'-Duser.home=/example'}
        argv = [str(self.sdk/'build-tools/36.0.0/apksigner'), 'verify', '--verbose', '--print-certs',
                str(self.cwd/'build/app/outputs/flutter-apk/app-release.apk')]
        self.proc.poll.return_value = 0
        self.proc.returncode = 0
        with patch.object(commands.subprocess, 'Popen', return_value=self.proc) as launch, \
             patch.object(commands, 'signer_identity', return_value=self.final):
            commands.run_command('signature', 'mobile-android', 'abc', argv, self.cwd,
                                 env, self.cwd/'log', time.monotonic()+10, Mock(commit='abc'))
            self.assertEqual(launch.call_args.kwargs['env']['JAVA_TOOL_OPTIONS'],
                             '-Duser.home=/example -XX:+PerfDisableSharedMem')
            self.assertEqual(env['JAVA_TOOL_OPTIONS'], '-Duser.home=/example')
