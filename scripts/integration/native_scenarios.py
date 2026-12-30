"""Recheck three-process simulator runs before deriving limited per-case proofs."""
import hashlib
import json
import re
import subprocess
import zipfile

from . import cross_combined, cross_device, cross_group, cross_login, cross_retention
from .native_results import (PLATFORMS, _commit, _pairs, _reference, digest,
                             read_json, require)
from .native_runner_adapter import _snapshot, collect_mobile_exports, validate_export_output
from .native_runner_artifacts import _zip_entries, _simulator_arm64

LOGIN = {'fresh_login_registered': (0,0,0,0,0), 'first_message_both_read': (1,0,1,0,1),
         'second_message_both_read': (2,0,2,0,2), 'reply_read': (3,1,2,1,2), 'done': (3,1,2,1,2)}
# Messages, downloads, message/file policy versions, days, delivered/read.
RETENTION = {'long_cached': (3,2,1,1,30,30,5), 'file_short': (3,2,1,2,30,1,5),
             'file_extended_cached': (3,4,1,3,30,30,5), 'processes_stopped': (4,4,2,4,1,1,5),
             'restarted_caught_up': (4,4,2,4,1,1,7),
             'file_extension_cannot_revive_expired_body': (4,4,2,5,1,30,7),
             'done': (4,4,2,5,1,30,7)}
MATRICES = {'messaging': cross_device.MATRIX, 'fresh-login': LOGIN,
            'group-files-devices': cross_group.MATRIX, 'group-revoke-ios': cross_group.MATRIX, 'retention-restart': RETENTION, 'combined': RETENTION}
BOBS = ('bob_ios', 'bob_android')


def case_names(name, platform):
    require(name in MATRICES and platform in ('ios','android'), 'unknown_scenario_or_platform')
    if name == 'group-revoke-ios':
        return ('revocation',) if platform=='ios' else ()
    if name == 'group-files-devices':
        return ('groups','files','revocation') if platform == 'android' else ('groups','files')
    return {'messaging': ('text','receipts','simulator'), 'fresh-login': ('oidc',),
            'retention-restart': ('recovery','retention'), 'combined': ('recovery','retention')}[name]


def equal(a, b):
    # JSON booleans must never satisfy integer counts or actual exits.
    return json.dumps(a, sort_keys=True) == json.dumps(b, sort_keys=True)


def check_header(row, source, snapshot):
    require(row['scenario'] in MATRICES and row['status']=='passed' and row['scenario_passed'] is True
            and row['source_commit']==source and row['source_sha256']==snapshot
            and row['tools_unchanged'] is True and row['source_unchanged'] is True
            and row['integrity_errors']==[] and equal(row['cleanup'], dict(
                failures=[], private_removed=True, root_removed=True)), 'scenario_run_incomplete')


_UNHASHED = object()


class Files:
    def __init__(self, repo, out):
        self.repo, self.out = validate_export_output(repo, out)
        self.raw = {}

    def ref(self, name, expected=_UNHASHED):
        _, path = validate_export_output(self.repo, self.out/name)
        require(path.is_relative_to(self.out) and path.is_file(), 'missing_raw_file')
        rel = path.relative_to(self.repo).as_posix()
        value = digest(path) if expected is _UNHASHED else expected
        ref = dict(path=rel, sha256=value)
        _reference(self.repo, ref)
        require(self.raw.setdefault(rel, value)==value, 'changed_raw_file')
        return ref

    def path(self, name):
        return self.repo/self.ref(name)['path']

    def read(self, name):
        return read_json(self.path(name))


def check_matrix(name, rows):
    matrix = MATRICES[name]
    require(list(rows)==list(matrix), 'scenario_checkpoints_incomplete')
    for phase, facts in rows.items():
        if name=='messaging':
            cross_device.checkpoint(phase, facts)
        elif name in ('group-files-devices','group-revoke-ios'):
            cross_group.checkpoint(phase, facts, revoke_ios=name=='group-revoke-ios')
        elif name=='fresh-login':
            n, a, b, ua, ub = LOGIN[phase]
            roles = {r:dict(delivered=v,read=v) for r,v in [('alice',a),('bob_ios',b),('bob_android',b)]}
            require(equal(facts,dict(messages=n,devices=3,roles=roles,users=dict(alice=ua,bob=ub))),
                    'login_checkpoint_mismatch')
        else:
            n, downloads, mv, fv, md, fd, reads = RETENTION[phase]
            require(equal(facts,dict(messages=n,devices=3,revoked=int(name=='combined' and phase=='done'),downloads=downloads,
                       message_version=mv,file_version=fv,message_days=md,file_days=fd,
                       delivered=reads,read=reads,aged=3,bodies_present=n,cleanup_enabled=False)),
                    'retention_checkpoint_mismatch')


def commands(files, row, lock, group):
    entry = 'cross_group_files_test.dart' if group else 'cross_device_test.dart'
    target = '--target=integration_test/'+entry
    pub = ['pub','get','--offline','--enforce-lockfile']
    steps = {'pub-android':pub,'shared':['test','--no-pub'],'analysis':['analyze','--fatal-infos','--no-pub'],
             'build-android':['build','apk','--debug','--no-pub',target],
             'pub-ios':pub,'build-ios':['build','ios','--simulator','--debug','--no-pub',target]}
    require([c['name'] for c in row['commands']]==list(steps), 'scenario_command_sequence')
    result = []
    tool = row['commands'][0]['argv'][:2]
    for c in row['commands']:
        name, argv = c['name'], c['argv']
        pre = row['preflight']['ios' if name.endswith('-ios') else 'android']
        require(pre['status']=='ready' and pre['sdk_commit']==lock['framework_commit']
                and argv[2:]==steps[name] and argv[:2]==tool and argv[1].endswith('/flutter_tools.snapshot')
                and pre['tool_sha256'][argv[1]]==row['preflight']['android']['tool_sha256'][argv[1]]
                and pre['tool_sha256'][argv[0]]==lock['dart_executable_sha256']
                and equal(c['actual_exit'],0) and c['failures']==[], 'scenario_command_invalid')
        result.append(dict(argv=argv, actual_exit=c['actual_exit'],
                           stdout=files.ref(name+'.log', c['stdout_sha256']),
                           stderr=files.ref(name+'.log.stderr', c['stderr_sha256'])))
    require(re.search(r'\+[1-9][0-9]*: All tests passed!\s*$', (files.out/'shared.log').read_text())
            and 'No issues found!' in (files.out/'analysis.log').read_text(), 'shared_results_missing')
    return result


def check_backend(files, row, snapshot, group):
    backend = row['backend']
    sources = {k:v for k,v in snapshot.items() if k.split('/')[0] in
               ('cmd','internal','db','testdata','go.mod','go.sum')}
    require(backend['platform']=='cross' and equal(backend['actual_exit'],0)
            and backend['source_sha256']==sources and backend['command_failures']==[]
            and all(backend[k] is True for k in ('ready','go_unchanged','source_unchanged','thread_joined'))
            and equal(backend['product_children'],dict(registered=5 if group else 3,lifecycle_verified=True)),
            'scenario_backend_invalid')
    if group:
        exits = backend['scanner_exits']
        require(len(exits)==2 and len({x['pid'] for x in exits})==2
                and all(type(x['pid']) is int and x['pid']>0 and equal(x['actual_exit'],0) for x in exits)
                and backend['scanner_cleanup_failures']==[] and backend['file_tools_unchanged'] is True,
                'scanner_exit_unverified')
    fixture = {'messaging':'DeviceBackend','fresh-login':'FreshLoginBackend'}.get(
        row['scenario'],'GroupFilesDevice')
    log = files.path('backend.log').read_text()+files.path('backend.log.stderr').read_text()
    require('--- PASS: TestCross'+fixture+'Fixture (' in log and '--- SKIP:' not in log
            and '--- FAIL:' not in log, 'backend_test_unverified')
    facts = files.read('backend-facts.json')
    if group:
        revoked = int(row['scenario']!='retention-restart')
        expected = dict(groups=1,memberships=2,organizations=2,attachments=1,files_ready=1,
                        scan_completed=1,downloads_completed=4-2*revoked,downloads_acked=4-2*revoked,
                        revoked=revoked,delivered=7-revoked,read=7-revoked)
        if row['scenario']=='combined':
            expected.update(downloads_completed=4,downloads_acked=4,delivered=7,read=7)
        size = 4
    else:
        expected = dict(alice_sends=2,bob_sends=1,device_delivered=5,device_read=5)
        size = 3
    expected.update(devices=3,distinct_client_ids=size,min_seq=1,max_seq=size,messages=size,user_read=size)
    require(equal(facts, expected), 'scenario_backend_facts')


def check_install(files, role, actor):
    def log(label):
        rows = [c for c in actor['commands'] if c['label']==label]
        require(len(rows)==1 and equal(rows[0]['actual_exit'],0), 'install_command_invalid')
        if role=='bob_ios':
            name = role+('/restart/' if 'restart_before' in actor and label in ('restart-launch','delete') else '/')+label+'.log'
            files.ref(name+'.stderr',rows[0]['stderr_sha256'])
            ref = files.ref(name,rows[0]['stdout_sha256'])
        else:
            ref = files.ref(role+'/android-'+label+'.log',rows[0]['combined_sha256'])
        return (files.repo/ref['path']).read_text().strip()

    pid = str(actor.get('restart_before',actor)['pid'])
    if role=='bob_ios':
        log('install')
        log('delete')
        require(log('launch')=='com.enterpriseim.client: '+pid, 'ios_launch_pid')
        if 'restart_before' in actor:
            require(log('restart-launch')=='com.enterpriseim.client: '+str(actor['pid']), 'ios_restart_pid')
    else:
        require('Success' in log('install') and log('installed-sha256-0').split()[0]==actor['apk_sha256']
                and 'Status: ok' in log('start') and log('initial-pid')==pid
                and 'Success' in log('cleanup-uninstall'), 'android_install_identity')
        if 'restart_before' in actor:
            require(log('restart-pid')==str(actor['pid']), 'android_restart_pid')


def check_actors(files, row):
    actors = row['actors']
    cross_device.validate_participants({role:a['admission'] for role,a in actors.items()})
    require(row['binaries']['credentials_created_after_build'] is True, 'embedded_fixture_risk')
    bindings = {}
    for platform, name in [('android','cross-debug.apk'), ('ios','cross-ios-debug.zip')]:
        binary = row['binaries'][platform]
        require(binary['file']==name, 'unexpected_binary')
        ref = files.ref(name, binary['sha256'])
        with zipfile.ZipFile(files.out/name) as archive:
            _zip_entries(archive)
            if platform=='ios':
                data = archive.read('Runner.app/Runner')
                _simulator_arm64(data)
                executable = hashlib.sha256(data).hexdigest()
            else:
                require({'AndroidManifest.xml','lib/arm64-v8a/libflutter.so'} <= set(archive.namelist()),
                        'expected_arm64_apk')
        bindings[platform] = dict(artifact=ref,build_mode='debug',
                                  artifact_target='android_apk' if platform=='android' else 'ios_simulator')
    for role, a in actors.items():
        check_install(files,role,a)
        require(a['pid']==a['admission']['pid'] and a['cleanup_failures']==[], 'actor_not_closed')
        if role=='bob_ios':
            require(a['executable_sha256']==executable==a['process_identity']['executable_sha256']
                    and a['process_identity']['pid']==a['pid'] and a['owned_simulator_removed'] is True
                    and a['runtime'].startswith('com.apple.CoreSimulator.SimRuntime.iOS-'), 'ios_identity')
        else:
            require(a['apk_sha256']==bindings['android']['artifact']['sha256']
                    and a['configuration']['abi']=='arm64-v8a' and a['configuration']['api']==36
                    and {s['name'] for s in a['launched']}=={'avd-create','adb-server','emulator'} and a['process_start_ticks'], 'android_identity')
    return bindings


def actor_states(files, role, identity, last, restart=False, stopped=False):
    folder = role+'/restart' if restart else role
    result = []
    for i in range(last+1):
        state = files.read(f'{folder}/state-{i}.json')
        cross_device.validate_ack(state, identity, i)
        done = i==last and not stopped
        require(all(state[k]==identity[k] for k in ('platform','user','device_id'))
                and state['status']==('done' if done else 'ok') and state['cleanup'] is done,
                'actor_state_mismatch')
        result.append(state)
    return result


def check_recovery(files, row, role, events):
    actor = row['actors'][role]
    old, new = actor['restart_before'], actor['admission']
    combined = row['scenario']=='combined'
    original = actor_states(files, role, old, 11 if combined or role=='bob_ios' else 10, stopped=True)
    last = (10 if role=='bob_ios' else 9) if combined else 8
    states = actor_states(files, role, new, last, restart=True)
    stop, initial, restored = original[-1]['details'], states[0]['details'], states[1]['details']
    proof = row['restart_proofs'][role]
    cross_retention.restart_proof(dict(old,storage=stop['storage']),proof)
    require(actor['restart_old_absent'] is True and stop['cached_before_stop'] is True
            and initial['cached_before_restore'] is True and initial['preauth_hidden'] is True
            and restored['vault_reused'] is True and restored['cache_erased'] is True
            and restored['cursor']=='3' and restored['storage']==initial['storage']==proof['storage']
            and all(new[k]==proof[k] for k in ('pid','nonce','device_id')) and old['user']==new['user'],
            'restart_identity_mismatch')
    for i in (4,6):
        details = states[i]['details']
        require(details['hidden'] is True and details['cache_absent'] is True
                and states[i+1]['details']['file_denial']==dict(status=404,code='not_found'),
                'expired_content_visible')
    device = new['device_id']
    for key, path in [('renew_events',f'/api/v1/devices/{device}/renew'),
                      ('sync_events','/api/v1/conversations/'+row['group_id']+'/sync')]:
        actual = {e['n'] for e in events if e['device']==device and e['path']==path and e['status']==200}
        require(proof[key] and set(proof[key])<=actual, 'restart_event_missing')
    require(max(proof['renew_events']) < min(proof['sync_events']), 'renew_after_sync')
    return original, states


def check_states(files, row):
    name = row['scenario']
    event_path = files.path('backend-api-events.json')
    require(event_path.stat().st_size<=32*1024*1024, 'events_too_large')
    events = json.loads(event_path.read_text(),object_pairs_hook=_pairs)
    require(isinstance(events,list) and events and all(type(e['n']) is int for e in events)
            and len({e['n'] for e in events})==len(events), 'invalid_events')
    ends = {'messaging':(7,5,6), 'fresh-login':(6,5,3), 'group-files-devices':(10,8,8), 'group-revoke-ios':(10,9,7),
            'retention-restart':(15,), 'combined':(16,)}
    actors = row['actors']
    states = {r:actor_states(files,r,actors[r]['admission'],n)
              for r,n in zip(('alice',*BOBS),ends[name])}
    if name=='messaging':
        network = row['network']
        require(network['rule_removed'] is True and type(network['packets']) is int and network['packets']>0
                and network['offline_seconds']>=3 and str(network['uid'])==actors['bob_android']['installation']['uid']
                and states['alice'][5]['details']['summaries']['2']=='read', 'network_recovery_missing')
        cross_device.validate_offline_observation(states['bob_android'][2])
    elif name=='fresh-login':
        for role, sequence in states.items():
            require(equal(row['login_admissions'][role],sequence[0]), 'login_identity_mismatch')
            cross_login.admission(sequence[0]['details'])
        for path,status,count in [('native/oauth/token',200,3),('native/oauth/refresh',200,0),('devices',201,3)]:
            hits = [e for e in events if e['method']=='POST' and e['path']=='/api/v1/'+path]
            require(len(hits)==count and all(e['status']==status for e in hits), 'login_events_mismatch')
    elif name in ('group-files-devices','group-revoke-ios'):
        for role, sequence in states.items():
            selection = sequence[2 if role=='alice' else 1]['details']
            cross_group.selection(role,selection)
            require(selection['group_id']==row['group_id'], 'group_mismatch')
        for role, i in zip(BOBS,(5,4)):
            details = states[role][i]['details']
            cross_group.download(details, actors[role]['admission']['device_id'])
            require(details['file_id']==row['file_id'], 'attachment_mismatch')
        victim, survivor = BOBS if name=='group-revoke-ios' else BOBS[::-1]
        device = actors[victim]['admission']['device_id']
        require(states[survivor][-3]['details']['revoked_device_id']==device
                and states[victim][-4]['details']['private_artifact_present'] is True, 'wrong_revoked_actor')
        cross_group.terminal(states[victim][-3]['details'])
        quiet = row['revoked_device_quiet']
        count = sum(e['device']==device for e in events)
        require(states[victim][-2]['details']['terminal_still_stopped'] is True and quiet['minimum_quiet_wait_seconds']>=6
                and count==quiet['before']==quiet['after']==row['revoked_device_requests_before_quiet']>0,
                'revoked_actor_not_quiet')
    else:
        require(equal(row['policy_history'], dict(message_history=2,file_history=5,extension_denials=1))
                and row['body_extension_denial']==dict(status=409,code='conflict'), 'retention_extension')
        recoveries = {role:check_recovery(files,row,role,events) for role in BOBS}
        if name=='combined':
            cross_combined.verify(files,row,events,states,recoveries)


def scenario(files, source, snapshot, lock):
    row = files.read('result.json')
    check_header(row,source,snapshot)
    name = row['scenario']
    group = name in ('group-files-devices','group-revoke-ios','retention-restart','combined')
    steps = commands(files,row,lock,group)
    check_backend(files,row,snapshot,group)
    bindings = check_actors(files,row)
    require(row['checkpoints']==list(MATRICES[name]), 'scenario_checkpoint_order')
    check_matrix(name,{p:files.read('checkpoint-'+p+'.json') for p in MATRICES[name]})
    check_states(files,row)
    return name, steps, bindings


def write_new(path, value):
    with path.open('x', encoding='utf-8') as stream:
        json.dump(value, stream, indent=2, sort_keys=True)
        stream.write('\n')
    path.chmod(0o600)


def collect(repo, source, mobile, scenarios, output):
    original_repo = repo
    repo, output = validate_export_output(repo, output)
    _commit(repo, source)
    require(scenarios and len(scenarios)<=len(MATRICES), 'scenario_outputs_required')
    require(not output.exists(), 'derived_directory_exists')
    snapshot = _snapshot(repo,source,[])
    lock = json.loads(subprocess.check_output(
        ['git','-C',str(repo),'show',source+':docs/verification/p5-02-toolchain-lock.json'],timeout=10))
    require(lock['pubspec_lock_sha256']==snapshot['clients/enterprise_im/pubspec.lock'], 'dependency_mismatch')
    manifest = collect_mobile_exports(original_repo,mobile,source) if mobile else dict(
        schema='native_acceptance_input_v1',source_commit=source,backend_source_commit=source,
        platforms={},historical_reports=[])
    proofs = {}
    combined = None
    for folder in scenarios:
        files = Files(original_repo,folder)
        name, steps, bindings = scenario(files,source,snapshot,lock)
        if name=='combined':
            combined = cross_combined.proof(files,source,lock,steps,bindings)
        for platform, binding in bindings.items():
            if not case_names(name,platform):
                continue
            record = manifest['platforms'].setdefault(platform,dict(
                architecture=PLATFORMS[platform],signing='test_only',cases={},**binding))
            for case in case_names(name,platform):
                require((platform,case) not in proofs and case not in record['cases'], 'duplicate_case')
                record.setdefault('case_artifacts',{})[case] = binding
                proofs[platform,case] = dict(
                    schema='native_case_evidence_v1',source_commit=source,backend_source_commit=source,
                    sdk_commit=lock['framework_commit'],sdk_archive_sha256=lock['sdk_source_archive_sha256'],
                    pubspec_lock_sha256=lock['pubspec_lock_sha256'],backend='production_api',platform=platform,
                    architecture=PLATFORMS[platform],case=case,environment='simulator',build_mode='debug',
                    artifact_sha256=binding['artifact']['sha256'],artifact_target=binding['artifact_target'],
                    commands=steps,scenario=name,raw_evidence_sha256=files.raw,check_names=list(MATRICES[name]),
                    count_basis='runner_checks',tests=dict(passed=len(MATRICES[name]),failures=0,errors=0,skips=0),
                    cleanup=dict(removed=True,failures=[]))
    output.mkdir(mode=0o700)
    derived = Files(repo,output)
    for (platform,case), proof in proofs.items():
        filename = platform+'-'+case+'.json'
        write_new(output/filename,proof)
        manifest['platforms'][platform]['cases'][case] = derived.ref(filename)
    if combined:
        write_new(output/'cross-device.json',combined)
        manifest['cross_device']=derived.ref('cross-device.json')
    write_new(output/'manifest.json',manifest)
    return manifest
