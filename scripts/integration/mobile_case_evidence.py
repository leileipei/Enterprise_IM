"""Capture only installed, credential-free test apps before the next Flutter install."""
import re
import zipfile
from pathlib import Path

from .native_results import digest, read_json, require
from .native_runner_artifacts import _simulator_arm64, _zip_entries

PACKAGE = 'com.enterpriseim.client'
TARGETS = {'activity':'mobile_lifecycle', 'vault-write':'secure_storage',
           'vault-verify':'secure_storage', 'resume-storage':'native_storage',
           'resume-driver':'mobile_resume'}


def ios_probe_args(name, args, exporting):
    # flutter test normally uninstalls before the host can inspect the app.
    if exporting and name in TARGETS and args[:1]==['test']:
        return [*args, '--no-uninstall']
    return args


def finish_ios_probe(name, udid, simctl):
    # Restore flutter test's normal uninstall before the next test. In
    # particular, the resume controller must not bind the storage app's data.
    if name in TARGETS and name!='resume-driver':
        simctl(['uninstall',udid,PACKAGE])


def capture(out, name, result, *, android=None, simctl=None):
    if name not in TARGETS:
        return
    if android is not None:
        label = 'probe-'+name
        path = android.adb(label+'-path',['shell','pm','path',PACKAGE]).stdout.decode().strip()
        require(re.fullmatch(r'package:/data/app/[^\s]+/base\.apk',path), 'probe_package_path')
        package = android.adb(label,['exec-out','cat',path[8:]],binary=True)
        require(not package.stderr and package.stdout, 'installed_apk_unavailable')
        target = out/(label+'.apk')
        with target.open('xb') as stream:
            stream.write(package.stdout)
    else:
        from .mobile import archive_ios_bundle
        app = Path(simctl(['get_app_container',result['simulator']['udid'],PACKAGE,'app']).strip())
        require(app.is_absolute() and app.name=='Runner.app' and not app.is_symlink()
                and result['simulator']['udid'] in app.parts, 'probe_ios_app_path')
        target = out/('probe-'+name+'.zip')
        require(not target.exists() and not target.is_symlink(), 'probe_archive_exists')
        require(archive_ios_bundle(app,target).returncode==0, 'probe_ios_archive')
    target.chmod(0o600)
    with zipfile.ZipFile(target) as z:
        _zip_entries(z)
        require(not any(Path(p).name in ('cross-input.json','owned_backend.json') for p in z.namelist()),
                'probe_private_asset')
    result.setdefault('installed_probes',{})[name] = digest(target)
    if android is None:
        finish_ios_probe(name,result['simulator']['udid'],simctl)


def verify_vault(row, logs):
    require(row['vault_cleanup_verified'] is True and row['vault_distinct_processes'] is True,
            'vault_restart_or_cleanup_missing')
    pids = []
    for phase in ('write','verify'):
        found = set(re.findall(r'NATIVE_VAULT_PROBE phase='+phase+r' runtime_pid=(\d+)',logs[phase]))
        require(len(found)==1 and int(next(iter(found)))>0, 'vault_pid_missing')
        pids.append(int(found.pop()))
    require(pids[0]!=pids[1], 'vault_restart_missing')
    return pids


def android_start_checks(native, file, ref, raw):
    from .android_simulator import pid_command, pid_frame
    from .mobile_resume import (ANDROID_LAUNCH, WINDOWS, checked_launch, marker_command,
                                check_first_marker, check_drawn_window)
    run = native['mobile_resume']
    pid, probe = run['pid'], run['probe']
    selected = [c for c in native['commands'] if c['label'] in {
        'resume-start','resume-pid','resume-before-confirm','resume-confirm',
        'resume-after-confirm','resume-forward'} or c['label'].startswith('resume-ready-')]
    rows = iter(selected)

    def read(label, arguments=None):
        row = next(rows, None)
        require(row and row['label']==label and type(row['actual_exit']) is int
                and row['actual_exit']==0 and (arguments is None or row['arguments']==arguments)
                and row['combined_sha256']==row['stdout_sha256'], 'resume_start_command')
        path = file('android-'+label+'.log',row['combined_sha256'])
        raw.append(ref(path))
        return row['arguments'], path.read_bytes()

    def identity(label):
        args, data = read(label)
        if native['configuration']['api']==24:
            nonce, observed = pid_frame(data)
            require(args==pid_command(nonce), 'resume_pid_frame')
        else:
            observed = data.decode().strip()
            require(args==['shell','pidof',PACKAGE], 'resume_pid_command')
        require(observed==str(pid), 'resume_start_pid')

    slow = checked_launch(read('resume-start',ANDROID_LAUNCH)[1].decode(),allow_timeout=True)
    identity('resume-pid')
    if slow:
        # Keep the terminal marker, not every missing-file poll, in the case manifest.
        markers = [c for c in selected if c['label'].startswith('resume-ready-')]
        require(markers, 'resume_missing_first_marker')
        args = marker_command(probe)
        for i in range(len(markers)-1):
            row = next(rows, None)
            require(row and row['label']=='resume-ready-'+str(i) and row['arguments']==args
                    and type(row['actual_exit']) is int and row['actual_exit']==1
                    and row['combined_sha256']==row['stderr_sha256'], 'resume_marker_poll')
            path = file('android-'+row['label']+'.log',row['combined_sha256'])
            require(path.read_bytes().strip().endswith(b': No such file or directory'), 'resume_marker_error')
        check_first_marker(read('resume-ready-'+str(len(markers)-1),args)[1],pid,probe)
        identity('resume-before-confirm')
        check_drawn_window(read('resume-confirm',WINDOWS)[1].decode(),pid)
        identity('resume-after-confirm')
    require([c['label'] for c in rows]==['resume-forward'], 'resume_start_order')


def resume_checks(native, log, file, ref, raw):
    from .mobile_resume import PHASES, verify_report
    run = native['mobile_resume']
    require(run['passed'] is True and run['controller_joined'] is True and not run.get('error')
            and type(run['pid']) is int and run['pid']>0 and re.fullmatch('[0-9a-f]{32}',run['probe']),
            'resume_controller_invalid')
    verify_report(run['native_report'],run['pid'],run['probe'],run['phases'],log)
    if 'serial' in native:
        android_start_checks(native, file, ref, raw)
    labels = []
    for i, phase in enumerate(PHASES):
        path = file('resume-phase-'+phase+'.json')
        raw.append(ref(path))
        state = read_json(path)
        require(state['phase']==phase and state['pid']==run['pid'] and state['probe']==run['probe'],
                'resume_phase_identity')
        labels.append('pid-'+str(i))
        if phase!='done':
            labels.append(phase)
        else:
            require(state==run['native_report'],'resume_terminal_mismatch')
    if 'udid' in native.get('simulator',{}):
        labels.append('stop')
    require([c['label'] for c in run['commands']]==labels,'resume_command_order')
    for step in run['commands']:
        require(type(step['actual_exit']) is int and step['actual_exit']==0,'resume_controller_exit')
        raw.append(ref(file('resume-controller-'+step['label']+'.log',step['stdout_sha256'])))


def derive(result, base, record, cases, by_name, file, ref):
    if 'installed_probes' not in result:
        return
    android = base['platform']=='android'
    sim = result['simulator']
    native = sim if android else result
    device = sim['serial' if android else 'udid']
    require(set(result['installed_probes'])==set(TARGETS) and 'scripts/integration/mobile_case_evidence.py'
            in result['implementation_sha256'], 'probe_inventory_invalid')
    require([k for k in by_name if k in TARGETS]==list(TARGETS),'probe_order')
    flutter = by_name['build']['argv'][:2]
    namespace = native['vault_namespace']
    require(re.fullmatch('[a-f0-9]{64}',namespace),'vault_namespace')
    suffix = '.apk' if android else '.zip'
    commands, apps, logs = {}, {}, {}
    for name, target in TARGETS.items():
        app = file('probe-'+name+suffix,result['installed_probes'][name])
        apps[name] = ref(app)
        with zipfile.ZipFile(app) as z:
            _zip_entries(z)
            if android:
                require({'lib/arm64-v8a/libflutter.so','AndroidManifest.xml'}<=set(z.namelist()),'probe_apk')
                rows = [c for c in sim['commands'] if c['label']=='probe-'+name]
                require(len(rows)==1 and rows[0]['actual_exit']==0 and rows[0]['stdout_sha256']==apps[name]['sha256']
                        and rows[0]['arguments'][:2]==['exec-out','cat'], 'installed_apk_mismatch')
            else:
                _simulator_arm64(z.read('Runner.app/Runner'))
        c = by_name[name]
        argv = c['argv']
        entry = 'integration_test/'+target+'_test.dart'
        drive = android or name=='resume-driver'
        start = (['drive','--driver=test_driver/integration_test.dart','--target='+entry] if drive else ['test',entry])
        if android and name=='resume-driver':
            require(re.fullmatch(r'--use-existing-app=http://127\.0\.0\.1:[0-9]+/\S*',argv[5]),
                    'resume_existing_app')
            start.append(argv[5])
        expected = flutter+start+['-d',device,'--no-pub']
        if drive:
            expected += ['--no-dds','--keep-app-running']
            if name=='resume-driver' and not android:
                expected.append('--dart-define=IM_MOBILE_RESUME_PROBE_ID='+native['mobile_resume']['probe'])
            expected.append('-v')
        if name.startswith('vault-'):
            expected += ['--dart-define=IM_VAULT_PROBE_ID='+namespace,
                         '--dart-define=IM_VAULT_PROBE_PHASE='+name[6:]]
        if not drive:
            expected.append('--no-uninstall')
        require(argv==expected,'probe_command_mismatch')
        stdout=file(name+'.log',c['stdout_sha256'])
        logs[name]=stdout.read_text()
        require(('All tests passed.' if drive else 'All tests passed!') in logs[name]
                and 'Failure Details:' not in logs[name], 'probe_test_failed')
        commands[name]=dict(argv=argv,actual_exit=c['actual_exit'],stdout=ref(stdout),
                            stderr=ref(file(name+'.log.stderr',c['stderr_sha256'])))
    pids = verify_vault(native,{k:logs['vault-'+k] for k in ('write','verify')})
    if android:
        from .android_simulator import verify_vault_pair
        verify_vault_pair(*native['vault_phases'])
        require([x['runtime_pid'] for x in native['vault_phases']]==pids,'vault_pid_mismatch')
    else:
        require([by_name['vault-'+p]['runtime_pids'] for p in ('write','verify')]==[[str(i)] for i in pids],
                'vault_pid_mismatch')
    for case, labels in [('storage',['resume-storage','vault-write','vault-verify']),
                         ('lifecycle',['activity','resume-driver'])]:
        raw = [base['upstream_result'],base['upstream_preflight']]+[apps[k] for k in labels]
        if case=='lifecycle':
            resume_checks(native,logs['resume-driver'],file,ref,raw)
        main = apps[labels[-1]]
        record.setdefault('case_artifacts',{})[case] = dict(artifact=main, build_mode='debug',
                                                            artifact_target=base['artifact_target'])
        cases[case]=dict(base,case=case,build_mode='debug',artifact_sha256=main['sha256'],
                         commands=[commands[k] for k in TARGETS if k in labels],check_names=labels,
                         tests=dict(passed=len(labels),failures=0,errors=0,skips=0),
                         installed_probe_files=raw)
