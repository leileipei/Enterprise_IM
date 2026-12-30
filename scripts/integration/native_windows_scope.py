"""Read a GitHub Windows Server run and nested artifacts without executing them."""
import hashlib
import io
import json
import zipfile

from .native_results import _pairs, require
from .native_runner_artifacts import _zip_entries
from .native_scenarios import Files

CASES = ('plain_launch', 'token_flag', 'split_token', 'business_https', 'loopback_in_argv',
         'custom_uri', 'file_path', 'empty_argument', 'cold_com_activation')
STEPS = ('Prepare exact Flutter source and package cache',
         'Resolve fixed lock, shared tests, analyzer and release build',
         'Real executable startup and rejected input',
         'Native loopback and secure-vault write process',
         'Restarted vault verify and owned-record deletion',
         'Archive release runtime')


def check_windows(repo, folder, source):
    files = Files(repo, folder)
    run = files.read('run.json')
    require(run['repository']['full_name']=='leileipei/Enterprise_IM'
            and run['path']=='.github/workflows/client-desktop.yml' and run['event']=='workflow_dispatch'
            and run['status']=='completed' and run['conclusion']=='success' and run['head_sha']==source
            and type(run['id']) is int and run['id']>0, 'windows_run_mismatch')
    jobs = [j for j in files.read('jobs.json')['jobs'] if j['name']=='windows']
    require(len(jobs)==1, 'windows_job_required')
    job = jobs[0]
    require(job['run_id']==run['id'] and job['head_sha']==source and job['conclusion']=='success'
            and job['labels']==['windows-2025'] and
            [(s['name'],s['conclusion']) for s in job['steps'] if s['name'] in STEPS]
            ==[(n,'success') for n in STEPS], 'windows_steps_incomplete')
    items = [a for a in files.read('artifacts.json')['artifacts'] if a['name']=='windows-scoped-native-'+source]
    require(len(items)==1 and items[0]['workflow_run']['id']==run['id']
            and items[0]['workflow_run']['head_sha']==source and items[0]['expired'] is False
            and type(items[0]['id']) is int and items[0]['id']>0, 'windows_artifact_mismatch')
    ref = files.ref('artifact.zip')
    require('sha256:'+ref['sha256']==items[0]['digest'], 'windows_digest_mismatch')
    with zipfile.ZipFile(files.repo/ref['path']) as outer:
        _zip_entries(outer)
        require(set(outer.namelist())=={'windows-runtime.zip','startup.json','runtime-hash.json'},
                'windows_artifact_members')
        def read(name):
            require(outer.getinfo(name).file_size<=1024*1024, 'windows_json_too_large')
            return json.loads(outer.read(name),object_pairs_hook=_pairs)
        report = read('startup.json')
        runtime = outer.read('windows-runtime.zip')
        runtime_sha = hashlib.sha256(runtime).hexdigest()
        require(runtime_sha==read('runtime-hash.json')['Hash'].lower(), 'windows_runtime_mismatch')
    with zipfile.ZipFile(io.BytesIO(runtime)) as inner:
        entries = _zip_entries(inner)
        require(inner.testzip() is None and 'flutter_windows.dll' in inner.namelist() and
                hashlib.sha256(inner.read('enterprise_im.exe')).hexdigest()==report['executable_sha256'],
                'windows_executable_mismatch')
    require(report['unchanged'] is True and report['isolated_test_account'] is True
            and type(report['failures']) is int and report['failures']==0
            and [case['name'] for case in report['cases']]==list(CASES), 'windows_startup_incomplete')
    for i, case in enumerate(report['cases']):
        require(case['passed'] is True and case['forced_cleanup'] is False and case['cleanup_failed'] is False
                and case['failure_type'] is None and type(case['pid']) is int and case['pid']>0
                and type(case['actual_exit']) is int and case['actual_exit']==int(i!=0), 'windows_exit_invalid')
    return dict(scope='windows-2025 CI steps and release startup only', windows_10_verified=False,
                platform_complete=False, run_id=run['id'], artifact_id=items[0]['id'], runtime_sha256=runtime_sha,
                executable_sha256=report['executable_sha256'], runtime_entries=len(entries),
                startup_exits=[case['actual_exit'] for case in report['cases']], raw_evidence_sha256=files.raw)
