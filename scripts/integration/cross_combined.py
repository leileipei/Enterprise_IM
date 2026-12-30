"""One owned group, three native clients, one API and one set of database facts."""
import json
import re
import secrets
import time
import uuid

from .cross_device import network_rule
from .native_results import require


def check_transport(events, group, sender, reader, message):
    posts = [e for e in events if e['method']=='POST' and e['path']==f'/api/v1/groups/{group}/messages'
             and e['device']==sender and e.get('ack',{}).get('seq')=='1']
    require(len(posts)==2, 'combined_ack_count')
    for i, event in enumerate(posts):
        require(event['status']==200 and event['device_headers'] is True
                and event['ack']==dict(message_id=message,seq='1',duplicate=bool(i))
                and event['downstream_dropped'] is (i==0), 'combined_ack_proof')
    reads = [e for e in events if e['method']=='PUT' and e['path']==f'/api/v1/conversations/{group}/read'
             and e['device']==reader]
    require(len(reads)>=2, 'combined_retry_missing')
    first,retry = reads[:2]
    require(posts[0]['n']<posts[1]['n']<first['n']<retry['n'] and first['status']==503
            and first['injected'] is True and retry['status']==200 and retry['injected'] is False
            and first['forwarded'] is False and retry['forwarded'] is True and first['retry_after_seconds']==2
            and first['device_headers'] is True and retry['device_headers'] is True
            and re.fullmatch('[0-9a-f]{64}',first['body_sha256']) and first['body_sha256']==retry['body_sha256']
            and retry['elapsed_ms']-first['elapsed_ms']>=1900, 'combined_read_retry')


def begin(actors, backend):
    reader = str(uuid.UUID(actors['bob_ios'].state['admission']['device_id']))
    control = backend.root/'receipt-control.json'
    if json.loads(control.read_text())!={}:
        raise ValueError('receipt_control_busy')
    temp = control.with_suffix('.new')
    with temp.open('x') as stream:
        json.dump({reader+':read':True},stream)
    temp.chmod(0o600)
    temp.replace(control)
    actors['alice'].command('combined_send')


def send_disconnected(actors, payload, sql, result):
    # The filter only applies to the UID of this run's owned Android emulator.
    actor = actors['bob_android']
    uid = int(actor.state['installation']['uid'])
    comment = 'IMCROSS_'+secrets.token_hex(6).upper()
    actor.identity(actor.state['pid'])
    adb = actor.sim.adb
    adb('network-cut',network_rule(uid,comment,'insert'))
    try:
        actor.command('combined_offline')
        sent = actors['alice'].command('file_send',contents=payload.decode())
        time.sleep(3)
        counter = adb('network-counters',['shell','su','0','iptables','-L','OUTPUT','-n','-v','-x'])
        lines = [line for line in counter.stdout.decode().splitlines() if comment in line]
        require(len(lines)==1 and int(lines[0].split()[0])>0,'combined_disconnect_not_observed')
        device = str(uuid.UUID(actor.state['admission']['device_id']))
        facts = json.loads(sql("SELECT json_build_object('messages',(SELECT count(*) FROM messages),"
                               "'delivered',(SELECT count(*) FROM message_device_receipts WHERE device_id='"
                               +device+"'));"))
        require(facts==dict(messages=3,delivered=1),'combined_disconnected_delivery')
        result['network']=dict(uid=uid,comment=comment,packets=int(lines[0].split()[0]),offline_db=facts)
    finally:
        adb('network-restore',network_rule(uid,comment,'delete'))
    absent=adb('network-absent',['shell','su','0','iptables','-C','OUTPUT',
                                *network_rule(uid,comment,'delete')[6:]],required=False)
    require(absent.returncode==1,'combined_filter_remaining')
    result['network']['rule_removed']=True
    return sent


def finish(actors, result, sql, out):
    alice, ios, android = [actors[k] for k in ('alice','bob_ios','bob_android')]
    ios.command('revoke_other',device_id=android.state['admission']['device_id'])
    android.command('combined_revoke')
    alice.command('combined_transfer')
    ios.command('combined_owner')
    group = str(uuid.UUID(result['group_id']))
    facts = json.loads(sql("""
        SELECT json_build_object(
          'organizations',(SELECT json_object_agg(user_id,source_organization_id)
             FROM conversation_membership_intervals WHERE conversation_id='%s' AND leave_seq IS NULL),
          'owner',(SELECT user_id FROM conversation_membership_intervals
             WHERE conversation_id='%s' AND role='owner' AND leave_seq IS NULL),
          'transfers',(SELECT count(*) FROM group_owner_transfer_requests WHERE group_id='%s'),
          'revoked',(SELECT id FROM user_devices WHERE revoked_at IS NOT NULL),
          'message_id',(SELECT id FROM messages WHERE seq=1),
          'client_id',(SELECT client_msg_id FROM messages WHERE seq=1));
        """ % (group,group,group)))
    (out/'combined-facts.json').write_text(json.dumps(facts,sort_keys=True)+'\n')
    check_transport(json.loads((out/'backend-api-events.json').read_text()),group,
                    alice.state['admission']['device_id'],ios.state['admission']['device_id'],facts['message_id'])


def check_group(facts, admissions):
    users = {a['user'] for a in admissions.values()}
    require(facts['owner']==admissions['bob_ios']['user'] and type(facts['transfers']) is int
            and facts['transfers']==1 and facts['revoked']==admissions['bob_android']['device_id']
            and set(facts['organizations'])==users and len(set(facts['organizations'].values()))==2
            and all(facts['organizations'].values()),'combined_group_identity')


def check_access(events, group, alice, ios, revoked):
    root = '/api/v1/groups/'+group
    changes = [i for i,e in enumerate(events) if e['path']==root+'/owner-transfers'
               and e['method']=='POST' and e['status']==201 and e['device']==alice]
    require(len(changes)==1,'combined_transfer_request')
    before,after = events[:changes[0]],events[changes[0]+1:]
    require(any(e['method']=='DELETE' and e['path']=='/api/v1/devices/'+revoked
                and e['status']==204 for e in before),'combined_revoke_request')
    for rows,expected in [(before,{alice:200,ios:403}),(after,{alice:403,ios:200})]:
        observed = {(e['device'],e['status']) for e in rows if e['method']=='GET'
                    and e['path']==root+'/members'}
        require(set(expected.items())<=observed,'combined_roster_access')


def verify(files, row, events, states, recoveries):
    from .cross_group import selection
    facts = files.read('combined-facts.json')
    actors = row['actors']
    admissions = {role:a['admission'] for role,a in actors.items()}
    check_group(facts,admissions)
    alice = states['alice']
    ios_old, ios = recoveries['bob_ios']
    android_old, android = recoveries['bob_android']
    for role, first in [('alice',alice[2]),('bob_ios',ios_old[1]),('bob_android',android_old[1])]:
        selection(role,first['details'])
        require(first['details']['group_id']==row['group_id'], 'combined_group_changed')
    send = alice[3]['details']
    require(send['pending_id']==facts['client_id'] and send['message_id']==facts['message_id']
            and send['pending_after']==0 and send['duplicate'] is True and send['confirmation_saved'] is True,
            'combined_ack_not_saved')
    check_transport(events,row['group_id'],alice[0]['device_id'],ios[0]['device_id'],send['message_id'])
    check_access(events,row['group_id'],alice[0]['device_id'],ios[0]['device_id'],facts['revoked'])
    net = row['network']
    require(str(net['uid'])==actors['bob_android']['installation']['uid']
            and net['rule_removed'] is True and type(net['packets']) is int and net['packets']>0
            and net['offline_db']==dict(messages=3,delivered=1)
            and android_old[3]['details']['offline_error'] in ('unavailable','timeout')
            and '3' not in android_old[3]['details']['seqs'] and '3' in android_old[4]['details']['read_seqs'],
            'combined_disconnect_unproven')
    commands=actors['bob_android']['commands']
    for label, code in [('network-cut',0),('network-counters',0),('network-restore',0),('network-absent',1)]:
        matching=[c for c in commands if c['label']==label]
        require(len(matching)==1 and matching[0]['actual_exit']==code,'combined_network_command')
        cmd=matching[0]
        ref=files.ref('bob_android/android-'+label+'.log',cmd['combined_sha256'])
        if label=='network-counters':
            lines=(files.repo/ref['path']).read_text().splitlines()
            require([int(line.split()[0]) for line in lines if net['comment'] in line]==[net['packets']],
                    'combined_network_counter')
        elif label in ('network-cut','network-restore'):
            action='insert' if label=='network-cut' else 'delete'
            require(cmd['arguments']==network_rule(net['uid'],net['comment'],action),'combined_network_uid')
    require(ios[-3]['details']['revoked_device_id']==facts['revoked']
            and android[-2]['details']['revoked_and_cleared'] is True
            and android[-2]['details']['view_failure_code']=='invalid_device'
            and alice[-2]['details']['group_role']=='member' and alice[-2]['details']['roster_denied']==403
            and ios[-2]['details']['group_role']=='owner' and ios[-2]['details']['roster_count']==2,
            'combined_authority_change')
    for sequence in (alice,ios,android):
        require(sequence[-1]['details']['logged_out_and_vault_empty'] is True,'combined_logout_missing')
    require(files.read('policy-history-facts.json')==row['policy_history'],'combined_history')
    for n in range(1,5):
        require(files.read(f'download-audit-{n}.json')==dict(completed=n,acked_completed=n,unacked=0),
                'combined_audit_missing')


def proof(files, source, lock, steps, bindings):
    import hashlib
    from .native_results import CROSS_CHECKS, PLATFORMS
    def hashed(value):
        return hashlib.sha256(value.encode()).hexdigest()

    row = files.read('result.json')
    orgs = files.read('combined-facts.json')['organizations']
    clients=[]
    for role, actor in row['actors'].items():
        a=actor['admission']
        platform=a['platform']
        binding=bindings[platform]
        clients.append(dict(platform=platform,architecture=PLATFORMS[platform],sdk_commit=lock['framework_commit'],
            sdk_archive_sha256=lock['sdk_source_archive_sha256'],pubspec_lock_sha256=lock['pubspec_lock_sha256'],
            build_mode=binding['build_mode'],artifact_target=binding['artifact_target'],
            artifact_sha256=binding['artifact']['sha256'],device_sha256=hashed(a['device_id']),
            user_sha256=hashed(a['user']),organization_sha256=hashed(orgs[a['user']]),
            process_instance_sha256=hashed(f"{role}/{a['nonce']}/{a['pid']}")))
    checked=['send','delivered','read','disconnect','restart','lost_ack','receipt_retry','logout',
             'revocation','permission_change','retention_change','cross_organization_group']
    require(set(checked)==CROSS_CHECKS,'combined_contract_changed')
    return dict(schema='native_cross_device_v1',source_commit=source,backend_source_commit=source,
                sdk_commit=lock['framework_commit'],backend='production_api',commands=steps,
                checks=checked,clients=clients,count_basis='runner_checks',scenario='combined',
                tests=dict(passed=len(checked),failures=0,errors=0,skips=0),
                raw_evidence_sha256=files.raw,cleanup=dict(removed=True,failures=[]))
