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
    return actors['alice'].command('combined_send')['details']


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
