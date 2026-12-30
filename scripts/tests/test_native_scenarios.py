"""Offline regressions for scenario imports. No native acceptance from fixtures."""
import copy
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from integration.native_results import EvidenceError
from integration.native_scenarios import Files, check_header, case_names, check_matrix


class ScenarioImportTests(unittest.TestCase):
    def test_scope(self):
        self.assertEqual(case_names('messaging', 'ios'), ('text', 'receipts', 'simulator'))
        self.assertEqual(case_names('group-files-devices', 'ios'), ('groups', 'files'))
        self.assertIn('revocation', case_names('group-files-devices', 'android'))
        self.assertEqual(case_names('retention-restart', 'android'), ('recovery', 'retention'))
        for name in ('unknown', 'mobile-notifications-api24'):
            with self.assertRaises(EvidenceError):
                case_names(name, 'ios')

    def test_reject_wrong_source_or_incomplete_runner(self):
        row = dict(status='passed', scenario='messaging', scenario_passed=True,
                   source_commit='a'*40, source_sha256={'a':'b'}, source_unchanged=True,
                   tools_unchanged=True, integrity_errors=[],
                   cleanup=dict(root_removed=True, private_removed=True, failures=[]))
        check_header(row, 'a'*40, {'a':'b'})
        for key, value in [('status','failed'), ('scenario_passed',1), ('source_commit','b'*40),
                           ('source_sha256',{}), ('tools_unchanged',False), ('source_unchanged',False),
                           ('integrity_errors',['bad']), ('cleanup',dict(root_removed=True,failures=[]))]:
            with self.subTest(key=key), self.assertRaises(EvidenceError):
                check_header({**row,key:value}, 'a'*40, {'a':'b'})

    def test_file_boundary_and_hash(self):
        with tempfile.TemporaryDirectory() as root:
            repo = Path(root).resolve()
            out = repo / 'run'
            out.mkdir()
            (out/'raw').write_bytes(b'log')
            (out/'linked').symlink_to(out/'raw')
            files = Files(repo, out)
            ref = files.ref('raw')
            for name in ('linked','../run/raw','missing'):
                with self.assertRaises(EvidenceError):
                    files.ref(name)
            (out/'raw').write_bytes(b'changed')
            with self.assertRaises(EvidenceError):
                files.ref('raw', ref['sha256'])

    def test_group_matrix_rejects_missing_or_forged_checkpoint(self):
        from integration.cross_group import MATRIX, expected_facts
        rows = {phase: expected_facts(phase) for phase in MATRIX}
        check_matrix('group-files-devices', rows)
        for key in ('organizations', 'downloads_acked', 'revoked'):
            tampered = copy.deepcopy(rows)
            tampered['done'][key] = 0
            with self.assertRaises(ValueError):
                check_matrix('group-files-devices', tampered)
        del rows['device_revoked']
        with self.assertRaises(EvidenceError):
            check_matrix('group-files-devices', rows)

    def test_missing_expected_hash_cannot_be_recomputed_as_trusted(self):
        with tempfile.TemporaryDirectory() as root:
            repo = Path(root).resolve()
            out = repo/'run'
            out.mkdir()
            (out/'log').write_bytes(b'new')
            with self.assertRaises(EvidenceError):
                Files(repo,out).ref('log',None)

    def test_actor_log_hash_and_pid_are_both_required(self):
        from integration.native_scenarios import check_install
        import hashlib
        with tempfile.TemporaryDirectory() as root:
            repo = Path(root).resolve()
            out = repo/'run'
            folder = out/'alice'
            folder.mkdir(parents=True)
            apk = 'a'*64
            actor = dict(pid=120,apk_sha256=apk,commands=[])
            for label, value in [('install','Success'),('installed-sha256-0',apk+'  /data/base.apk'),
                                 ('start','Status: ok'),('initial-pid','120'),('cleanup-uninstall','Success')]:
                (folder/('android-'+label+'.log')).write_text(value)
                actor['commands'].append(dict(label=label,actual_exit=0,
                                               combined_sha256=hashlib.sha256(value.encode()).hexdigest()))
            check_install(Files(repo,out),'alice',actor)
            actor['pid']=999
            with self.assertRaises(EvidenceError):
                check_install(Files(repo,out),'alice',actor)
            actor['pid']=120
            (folder/'android-start.log').write_text('changed')
            with self.assertRaises(EvidenceError):
                check_install(Files(repo,out),'alice',actor)

    def test_replay_cannot_credit_an_unrelated_case_or_modified_raw_input(self):
        import json
        from integration.native_results import _case, digest
        from integration.native_scenarios import MATRICES
        with tempfile.TemporaryDirectory() as root:
            repo = Path(root).resolve()
            raw = repo/'checkpoint.json'
            raw.write_text('{}')
            raw_ref = dict(path=raw.name,sha256=digest(raw))
            record = dict(artifact=raw_ref,build_mode='debug',artifact_target='android_apk')
            source, sdk, archive, lock = 'a'*40,'b'*40,'c'*64,'d'*64
            proof = dict(schema='native_case_evidence_v1',source_commit=source,
                         backend_source_commit=source, sdk_commit=sdk,sdk_archive_sha256=archive,
                         pubspec_lock_sha256=lock,platform='android',architecture='arm64-v8a',
                         artifact_sha256=raw_ref['sha256'],build_mode='debug',artifact_target='android_apk',
                         environment='simulator',backend='production_api',scenario='messaging',
                         check_names=list(MATRICES['messaging']),count_basis='runner_checks',
                         commands=[dict(argv=['build'],actual_exit=0,stdout=raw_ref,stderr=raw_ref)],
                         tests=dict(passed=11,failures=0,errors=0,skips=0),cleanup=dict(removed=True,failures=[]))
            def replay(case):
                path = repo/'proof.json'
                path.write_text(json.dumps(dict(proof,case=case)))
                return _case(repo,dict(path=path.name,sha256=digest(path)),source,source,sdk,archive,lock,
                             'android','arm64-v8a',case,record)
            proof['raw_evidence_sha256'] = {raw.name:raw_ref['sha256']}
            self.assertEqual(replay('text')['verified_raw_files'],1)
            with self.assertRaises(EvidenceError):
                replay('oidc')
            proof['raw_evidence_sha256'][raw.name] = 'f'*64
            with self.assertRaises(EvidenceError):
                replay('text')
