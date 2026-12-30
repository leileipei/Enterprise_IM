"""The Windows Server job cannot satisfy Windows 10 or signed-distribution gates."""
import hashlib
import io
import json
from pathlib import Path
import sys
import tempfile
import unittest
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
from integration.native_results import EvidenceError
from integration.native_windows_scope import check_windows, STEPS, CASES


def archive(files):
    data = io.BytesIO()
    with zipfile.ZipFile(data, 'w') as bundle:
        for name, content in files.items():
            bundle.writestr(name, content)
    return data.getvalue()


class WindowsScopeTests(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.repo = Path(root.name).resolve()
        self.out = self.repo/'windows'
        self.out.mkdir()
        self.sha = '1'*40
        self.runtime = archive({'enterprise_im.exe':b'exe','flutter_windows.dll':b'dll'})
        self.report = dict(executable_sha256=hashlib.sha256(b'exe').hexdigest(),unchanged=True,
                           failures=0,isolated_test_account=True,
                           cases=[dict(name=name,passed=True,pid=i+101,actual_exit=int(i>0),
                                       cleanup_failed=False,forced_cleanup=False,failure_type=None)
                                  for i,name in enumerate(CASES)])
        self.run = dict(id=987,head_sha=self.sha,event='workflow_dispatch',status='completed',
                        path='.github/workflows/client-desktop.yml',conclusion='success',
                        repository=dict(full_name='leileipei/Enterprise_IM'))
        self.jobs = dict(jobs=[dict(name='windows',head_sha=self.sha,run_id=987,
                                   labels=['windows-2025'],conclusion='success',
                                   steps=[dict(name=n,conclusion='success') for n in STEPS])])

    def save(self):
        outer = archive({'windows-runtime.zip':self.runtime,'startup.json':json.dumps(self.report),
                         'runtime-hash.json':json.dumps(dict(Hash=hashlib.sha256(self.runtime).hexdigest()))})
        (self.out/'artifact.zip').write_bytes(outer)
        item = dict(id=234,name='windows-scoped-native-'+self.sha,expired=False,
                    digest='sha256:'+hashlib.sha256(outer).hexdigest(),workflow_run=dict(id=987,head_sha=self.sha))
        for name, obj in [('run',self.run),('jobs',self.jobs),('artifacts',dict(artifacts=[item]))]:
            (self.out/(name+'.json')).write_text(json.dumps(obj))

    def verify(self):
        return check_windows(self.repo,self.out,self.sha)

    def test_only_scoped_results(self):
        self.save()
        result = self.verify()
        self.assertFalse(result['windows_10_verified'])
        self.assertFalse(result['platform_complete'])
        self.assertEqual(result['startup_exits'],[0]+[1]*8)

    def test_reject_digest_source_and_job_changes(self):
        self.save()
        (self.out/'artifact.zip').write_bytes(b'wrong')
        with self.assertRaises(EvidenceError):
            self.verify()
        self.run['head_sha'] = '2'*40
        self.save()
        with self.assertRaises(EvidenceError):
            self.verify()
        self.run['head_sha'] = self.sha
        self.jobs['jobs'][0]['steps'][2]['conclusion'] = 'skipped'
        self.save()
        with self.assertRaises(EvidenceError):
            self.verify()

    def test_reject_invalid_exit_cleanup_and_binary(self):
        for k,v in [('actual_exit',True),('actual_exit',0),('forced_cleanup',True),
                    ('cleanup_failed',True),('passed',False),('name',CASES[0])]:
            case = self.report['cases'][1]
            old,case[k] = case[k],v
            self.save()
            with self.subTest(field=k), self.assertRaises(EvidenceError):
                self.verify()
            case[k] = old
        self.report['executable_sha256'] = '0'*64
        self.save()
        with self.assertRaises(EvidenceError):
            self.verify()
