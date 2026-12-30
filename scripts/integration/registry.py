"""Private resource ledger; cleanup requires actual identity and ownership."""
import ctypes
import datetime
import errno
import functools
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import time
from .model import CleanupResult, ResourceRef


def _capture(argv):
    result=subprocess.run(argv,capture_output=True,text=True,timeout=5,
                          env={'PATH':'/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin','TZ':'UTC','LANG':'en_US.UTF-8','LC_CTYPE':'en_US.UTF-8'})
    return result.returncode,result.stdout


@functools.lru_cache(maxsize=1)
def _pidinfo():
    query=ctypes.CDLL('/usr/lib/libproc.dylib',use_errno=True).proc_pidinfo
    query.argtypes=[ctypes.c_int,ctypes.c_int,ctypes.c_uint64,ctypes.c_void_p,ctypes.c_int]
    query.restype=ctypes.c_int
    return query


def _darwin_cwd(pid):
    # sys/proc_info.h: PROC_PIDVNODEPATHINFO returns two vnode_info_path
    # records. Each contains vnode_info followed by a MAXPATHLEN buffer.
    header=152
    path_size=1024
    info=ctypes.create_string_buffer(2*(header+path_size))
    # During exec the kernel may transiently deny the query. Only ESRCH
    # proves absence. A persistent denial must block directory removal.
    query=_pidinfo()
    for delay in (0,0.01,0.04,0.1):
        if delay:time.sleep(delay)
        ctypes.set_errno(0)
        size=query(pid,9,0,info,len(info))
        if size!=0 or ctypes.get_errno()!=errno.EPERM:break
    if size==0 and ctypes.get_errno()==errno.ESRCH:return None
    path,terminator,_=info.raw[header:header+path_size].partition(b'\0')
    if size!=len(info) or not terminator or not path.startswith(b'/'):
        raise ValueError('unproven_process_workdir')
    return os.fsdecode(path)


def _start_epoch(value):
    return datetime.datetime.strptime(value,'%a %b %d %H:%M:%S %Y').replace(
        tzinfo=datetime.timezone.utc).timestamp()


def _darwin_candidates(root,earliest):
    # Filter with the same second-resolution start time used for ownership.
    # Looking up all open files via lsof can block on unrelated mounts.
    # Darwin ps -U selects real UID, while process_fingerprint checks
    # effective UID. Filter on the latter before reading protected paths.
    rc,out=_capture(['/bin/ps','-A','-o','uid=,pid=,stat=,lstart='])
    if rc:raise ValueError('unproven_process_inventory')
    candidates=[]
    saw_self=False
    for line in out.splitlines():
        uid,number,state,started=line.split(None,3)
        if int(uid)!=os.getuid():continue
        pid=int(number)
        if pid==os.getpid():saw_self=True
        if state.startswith('Z') or _start_epoch(started.strip())<earliest:continue
        cwd=_cwd(pid)
        if cwd and Path(cwd).resolve().is_relative_to(root):
            candidates.append(pid)
    if not saw_self:raise ValueError('unproven_process_inventory')
    return candidates


def _cwd(pid):
    if sys.platform=='darwin':return _darwin_cwd(pid)
    proc=Path('/proc')/str(pid)/'cwd'
    if Path('/proc').exists():
        try:return str(proc.resolve(strict=True))
        except OSError:return None
    _,out=_capture(['/usr/sbin/lsof','-a','-p',str(pid),'-d','cwd','-Fn'])
    return next((line[1:] for line in out.splitlines() if line.startswith('n')),None)


def _darwin_java_path(pid):
    # ps can report only "java". The supervisor's PATH may point to Apple's
    # launcher instead of the VM selected in the child's isolated environment.
    query = ctypes.CDLL('/usr/lib/libproc.dylib', use_errno=True).proc_pidpath
    query.argtypes = [ctypes.c_int, ctypes.c_void_p, ctypes.c_uint32]
    query.restype = ctypes.c_int
    buf = ctypes.create_string_buffer(4096)
    if query(pid, buf, len(buf)) <= 0:
        if ctypes.get_errno() == errno.ESRCH:
            return None
        raise ValueError('unknown_process_executable')
    binary = Path(os.fsdecode(buf.value))
    if not binary.is_absolute() or binary.name != 'java':
        raise ValueError('unknown_process_executable')
    return binary


def process_fingerprint(pid):
    rc,out=_capture(['/bin/ps','-p',str(pid),'-o','uid=,lstart=,comm='])
    if rc or not out.strip():return None
    rc,state=_capture(['/bin/ps','-p',str(pid),'-o','stat='])
    if rc or state.strip().startswith('Z'):return None
    parts=out.strip().split(None,6)
    if len(parts)!=7:raise ValueError('invalid_process_identity')
    executable=Path(parts[6])
    if sys.platform == 'darwin' and executable.name == 'java':
        executable = _darwin_java_path(pid)
        if executable is None:
            return None
    elif not executable.is_absolute():
        found=shutil.which(str(executable))
        if not found:raise ValueError('unknown_process_executable')
        executable=Path(found)
    executable=executable.resolve()
    cwd=_cwd(pid)
    if cwd is None:
        rc,current_state=_capture(['/bin/ps','-p',str(pid),'-o','stat='])
        if rc or not current_state.strip() or current_state.strip().startswith('Z'):return None
        raise ValueError('unproven_process_workdir')
    try:pgid=os.getpgid(pid)
    except ProcessLookupError:return None
    return dict(pid=pid,uid=int(parts[0]),start_time=' '.join(parts[1:6]),
                executable_path=str(executable),
                executable_sha256=hashlib.sha256(executable.read_bytes()).hexdigest(),
                workdir=str(Path(cwd).resolve()),pgid=pgid)


class Registry:
    def __init__(self,path: Path,owner: str,commit: str,recover_containers=True):
        if not re.fullmatch('[a-f0-9]{32}',owner) or not re.fullmatch('[a-f0-9]{40}',commit):
            raise ValueError('invalid_registry_identity')
        self.path=Path(path);self.owner=owner;self.commit=commit
        self.recover_containers=recover_containers
        self._children={}
        if self.path.is_symlink() or self.path.parent.is_symlink():raise ValueError('registry_link')
        self.path.parent.mkdir(mode=0o700,parents=True,exist_ok=True)
        if self.path.parent.stat().st_mode & 0o077:raise ValueError('registry_root_not_private')
        self.root=self.path.parent.resolve()
        if self.path.exists():
            if self.path.stat().st_mode & 0o077:raise ValueError('registry_not_private')
            self.records()
        else:
            fd=os.open(self.path,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600);os.close(fd)
            self.reserve(owner)

    def write(self,event,owner,identity='',kind='',fingerprint=None,detail=None):
        row=dict(schema_version=1,owner=owner,source_commit=self.commit,event=event,
                 identity=identity,kind=kind,fingerprint=fingerprint or {},detail=detail or {},time=time.time())
        fd=os.open(self.path,os.O_WRONLY|os.O_APPEND|os.O_NOFOLLOW)
        try:
            fcntl.flock(fd,fcntl.LOCK_EX)
            payload=(json.dumps(row,sort_keys=True)+'\n').encode()
            with os.fdopen(os.dup(fd),'ab') as stream:stream.write(payload);stream.flush()
            os.fsync(fd)
        finally:os.close(fd)

    def records(self):
        if self.path.is_symlink() or self.path.stat().st_mode & 0o077:raise ValueError('unsafe_registry')
        rows=[]
        with self.path.open() as stream:
            fcntl.flock(stream,fcntl.LOCK_SH)
            for line in stream:
                try:row=json.loads(line)
                except ValueError as exc:raise ValueError('corrupt_registry') from exc
                if (not isinstance(row,dict) or row.get('schema_version')!=1 or
                    row.get('source_commit')!=self.commit or
                    not re.fullmatch('[a-f0-9]{32}',str(row.get('owner','')))):
                    raise ValueError('foreign_registry_record')
                rows.append(row)
        return rows

    def reserve(self,child_owner):
        if not re.fullmatch('[a-f0-9]{32}',child_owner):raise ValueError('invalid_child_owner')
        if any(r['event']=='reserve' and r['owner']==child_owner for r in self.records()):return
        private=self.root/child_owner
        if private.exists() or private.is_symlink():raise ValueError('child_private_path_exists')
        private.mkdir(mode=0o700)
        self.write('reserve',child_owner,kind='directory',fingerprint={'private_root':str(private)})

    def add(self,ref: ResourceRef,*,child=None):
        reserved={r['owner'] for r in self.records() if r['event']=='reserve'}
        if ref.owner not in reserved:raise ValueError('owner_not_reserved')
        if ref.kind not in {'process','container','directory'}:raise ValueError('unknown_resource_kind')
        if child is not None and (ref.kind!='process' or not isinstance(child,subprocess.Popen)
                                  or str(child.pid)!=ref.identity or child.pid!=ref.fingerprint.get('pid')):
            raise ValueError('child_binding_mismatch')
        if ref.kind=='process':
            f=ref.fingerprint
            if f.get('uid')!=os.getuid():raise ValueError('foreign_process_uid')
            if not any(Path(f.get(k,'/')).is_relative_to(self.root) for k in ('workdir','executable_path')):
                raise ValueError('process_outside_owned_root')
        if ref.kind=='directory':
            target=Path(ref.identity)
            if target.is_symlink() or not target.is_relative_to(self.root) or target==self.root:
                raise ValueError('foreign_directory')
        self.write('registered',ref.owner,ref.identity,ref.kind,ref.fingerprint,{'state':ref.state})

        # Keep the parent-owned handle in memory only. Reopened ledgers must
        # still establish identity through the normal recovery path.
        if child is not None:
            self._children[child.pid]=(ref.owner,dict(ref.fingerprint),child)

    def lifecycle(self,identity,event,detail):
        if event not in {'ready','exited'}:raise ValueError('unknown_process_event')
        rows=self.records()
        matched=next((r for r in reversed(rows) if r['identity']==identity and r['event']=='registered'),None)
        if not matched:raise ValueError('unregistered_lifecycle')
        self.write(event,matched['owner'],identity,matched['kind'],detail=detail)

    def docker(self,args):
        cli=shutil.which('docker')
        if not cli:raise ValueError('docker_unavailable_for_cleanup')
        from .services import docker_environment
        result=subprocess.run([cli,*args],capture_output=True,text=True,timeout=5,env=docker_environment())
        if args[0]=='ps':
            if result.returncode:raise ValueError('docker_list_failed')
            return result.stdout.splitlines()
        if args[:2]==['volume','inspect']:
            if result.returncode:
                message=result.stderr.strip().lower()
                if (len(args)==3 and result.stdout.strip() in ('','[]') and
                    (message.endswith('no such volume: '+args[2].lower()) or
                     message.endswith('get '+args[2].lower()+': no such volume'))):return None
                raise ValueError('docker_volume_inspect_failed')
            values=json.loads(result.stdout)
            if not isinstance(values,list) or len(values)!=1 or values[0].get('Name')!=args[2]:
                raise ValueError('docker_volume_identity_mismatch')
            return values[0]
        if args[0]=='inspect':
            if result.returncode:
                message=result.stderr.strip().lower()
                if (result.stdout.strip() in ('','[]') and len(args)==2 and
                    any(message.endswith(prefix+args[1].lower()) for prefix in
                        ('no such object: ','no such container: '))):return None
                raise ValueError('docker_inspect_failed')
            return json.loads(result.stdout)[0]
        if result.returncode:raise ValueError('docker_cleanup_failed')
        return None

    def _owned_container(self,identity,owner):
        actual=self.docker(['inspect',identity])
        if actual is None:return None
        labels=actual.get('Config',{}).get('Labels',{}) or {}
        cid=actual.get('Id','')
        if (not re.fullmatch('[a-f0-9]{64}',cid) or not cid.startswith(identity) or
            labels.get('im.integration.owner')!=owner or labels.get('im.integration.source')!=self.commit):
            raise ValueError('container_identity_mismatch')
        return actual

    def _container_mount_fingerprint(self,identity,owner,actual):
        if (actual.get('Id')!=identity or
            actual.get('Config',{}).get('Labels',{}).get('im.integration.owner')!=owner or
            actual.get('Config',{}).get('Labels',{}).get('im.integration.source')!=self.commit):
            raise ValueError('container_identity_mismatch')
        mounts=actual.get('Mounts');host=actual.get('HostConfig')
        if not isinstance(mounts,list) or not isinstance(host,dict):
            raise ValueError('container_mounts_unproven')
        binds=host.get('Binds') or [];configured=host.get('Mounts') or []
        if not isinstance(binds,list) or not isinstance(configured,list) or host.get('VolumesFrom'):
            raise ValueError('container_mount_ownership_unproven')
        explicit=set()
        for bind in binds:
            if not isinstance(bind,str):raise ValueError('container_mounts_unproven')
            parts=bind.split(':')
            if len(parts) in (2,3) and parts[1].startswith('/'):explicit.add(parts[1])
            elif not (len(parts) in (1,2) and parts[0].startswith('/')):
                raise ValueError('container_mounts_unproven')
        for mount in configured:
            if not isinstance(mount,dict) or not isinstance(mount.get('Target'),str):
                raise ValueError('container_mounts_unproven')
            if mount.get('Source'):explicit.add(mount['Target'])
        anonymous=[]
        for mount in mounts:
            if not isinstance(mount,dict) or not isinstance(mount.get('Destination'),str):
                raise ValueError('container_mounts_unproven')
            if mount.get('Type')=='volume' and mount['Destination'] not in explicit:
                name=mount.get('Name','')
                if not isinstance(name,str) or not re.fullmatch('[a-f0-9]{64}',name):
                    raise ValueError('anonymous_volume_identity_unproven')
                anonymous.append(name)
        # Freeze the actual mapping in the private, fsynced ledger before rm can remove it.
        return json.loads(json.dumps({'container_id':identity,
            'mounts':sorted(mounts,key=lambda m:json.dumps(m,sort_keys=True)),
            'mount_configuration':{'Binds':sorted(binds),
                'Mounts':sorted(configured,key=lambda m:json.dumps(m,sort_keys=True))},
            'anonymous_volumes':sorted(set(anonymous))}))

    def record_container_mounts(self,identity,actual):
        rows=self.records()
        row=next((r for r in reversed(rows) if r['event']=='registered' and
                  r['kind']=='container' and r['identity']==identity),None)
        if row is None:raise ValueError('container_not_registered')
        fingerprint=self._container_mount_fingerprint(identity,row['owner'],actual)
        self.add(ResourceRef('container',row['owner'],identity,fingerprint))
        return fingerprint

    def _stop_container(self,row,deadline):
        identity=row['identity'];fingerprint=row['fingerprint']
        actual=self._owned_container(identity,row['owner'])
        if actual is not None:
            observed=self._container_mount_fingerprint(identity,row['owner'],actual)
            if 'mounts' not in fingerprint:
                fingerprint=self.record_container_mounts(identity,actual)
            elif observed!=fingerprint:raise ValueError('container_mount_identity_mismatch')
        if ('mounts' not in fingerprint or 'mount_configuration' not in fingerprint or
            not isinstance(fingerprint.get('anonymous_volumes'),list)):
            raise ValueError('container_mounts_unproven')
        if actual and actual.get('State',{}).get('Status')!='removing':
            # Docker removes only this container's anonymous volumes; named/bind mounts survive.
            self.docker(['rm','-f','-v',identity])
        while actual is not None and time.monotonic()<deadline:
            time.sleep(0.02);actual=self._owned_container(identity,row['owner'])
        if actual is not None:raise ValueError('container_still_present')
        for name in fingerprint['anonymous_volumes']:
            if not isinstance(name,str) or not re.fullmatch('[a-f0-9]{64}',name):
                raise ValueError('anonymous_volume_identity_unproven')
            if self.docker(['volume','inspect',name]) is not None:
                # Keep the ticket for investigation. Never infer ownership of a standalone volume.
                raise ValueError('anonymous_volume_still_present:'+name)

    def cleanup_container(self,identity,deadline):
        rows=self.records()
        row=next((r for r in reversed(rows) if r['event']=='registered' and
                  r['kind']=='container' and r['identity']==identity),None)
        if row is None or not any(r['event']=='reserve' and r['owner']==row['owner'] for r in rows):
            raise ValueError('container_not_registered')
        self._stop_container(row,deadline)

    def _recover(self,rows):
        known={r['identity'] for r in rows if r['event']=='registered'}
        # Reserved, private child directories prove process ownership in the create/register gap.
        if sys.platform=='darwin':
            earliest=min(int(r['time']) for r in rows if r['event']=='reserve')
            candidates=_darwin_candidates(self.root,earliest)
        elif Path('/proc').exists():
            candidates=[int(p.name) for p in Path('/proc').iterdir() if p.name.isdigit()]
        else:
            _,out=_capture(['/usr/sbin/lsof','-a','-u',str(os.getuid()),'-d','cwd','-Fpn'])
            candidates=[];pid=None
            for line in out.splitlines():
                if line.startswith('p'):pid=int(line[1:])
                elif line.startswith('n') and pid and Path(line[1:]).resolve().is_relative_to(self.root):
                    candidates.append(pid)
        for reserved in [r for r in rows if r['event']=='reserve']:
            owner=reserved['owner'];directory=Path(reserved['fingerprint']['private_root'])
            if directory!=self.root/owner or directory.is_symlink():raise ValueError('invalid_reserved_private_root')
            if directory.exists() and (directory.stat().st_uid!=os.getuid() or directory.stat().st_mode & 0o077):raise ValueError('unsafe_reserved_private_root')
            source_root=self.root/'source'
            source_owned=(owner==self.owner and source_root.exists() and not source_root.is_symlink() and source_root.stat().st_uid==os.getuid() and not source_root.stat().st_mode & 0o077)
            for pid in candidates:
                if str(pid) in known:continue
                f=process_fingerprint(pid)
                if not f or f['uid']!=os.getuid():continue
                owned=any(Path(f[k]).is_relative_to(directory) for k in ('workdir','executable_path'))
                if not owned and not (source_owned and Path(f['workdir']).is_relative_to(source_root)):continue
                start=_start_epoch(f['start_time'])
                if start<int(reserved['time']):continue
                self.add(ResourceRef('process',owner,str(pid),f));known.add(str(pid))
            for cid in (self.docker(['ps','-a','--filter','label=im.integration.owner='+owner,'--format','{{.ID}}']) if self.recover_containers else []):
                actual=self._owned_container(cid,owner)
                if actual and actual['Id'] not in known:
                    self.add(ResourceRef('container',owner,actual['Id'],
                        self._container_mount_fingerprint(actual['Id'],owner,actual)))
                    known.add(actual['Id'])

    def _proven_pid_reuse(self,row,exited,actual):
        # The same numeric PID can be recycled during a long run. A different
        # fingerprint alone never proves the original process was reaped.
        if not exited or any(row[k]!=exited[k] for k in
                ('owner','source_commit','kind','identity','fingerprint')):return False
        detail=exited['detail']
        if any(not row['detail'].get(k) or row['detail'][k]!=detail.get(k)
               for k in ('gate','test')):return False
        if not detail.get('actual_exit') or detail['actual_exit']!=detail.get('expected_exit'):return False
        if not row['time']<=exited['time']<_start_epoch(actual['start_time']):return False
        return not any(Path(actual[k]).resolve().is_relative_to(self.root)
                       for k in ('workdir','executable_path'))

    def _stop_process(self,row,deadline,exited):
        pid=int(row['identity']);expected=row['fingerprint'];actual=process_fingerprint(pid)
        binding=self._children.get(pid)
        if binding and binding[:2]!=(row['owner'],expected):
            raise ValueError('child_binding_mismatch')
        child=binding[2] if binding else None
        if actual is None:
            if child is not None and child.poll() is None:
                raise ValueError('live_child_identity_unproven')
            return
        if actual!=expected or actual['uid']!=os.getuid():
            if self._proven_pid_reuse(row,exited,actual):return
            raise ValueError('process_identity_mismatch')
        if not any(Path(actual[k]).resolve().is_relative_to(self.root) for k in ('workdir','executable_path')):
            raise ValueError('process_outside_owned_root')
        if child is not None and child.poll() is not None:
            raise ValueError('process_identity_changed_before_signal')
        # Signal only the verified process; command supervisor owns group cancellation.
        try:os.kill(pid,signal.SIGTERM)
        except ProcessLookupError:
            if child is not None:
                if child.poll() is not None:return
            elif process_fingerprint(pid) is None:return
            raise ValueError('process_identity_changed_before_signal')
        if child is not None:
            # During exit macOS may discard the executable or cwd before ps
            # reports a zombie. Wait for this exact child, never signal again.
            try:child.wait(timeout=max(0,deadline-time.monotonic()))
            except subprocess.TimeoutExpired as exc:
                raise ValueError('process_still_running') from exc
            return
        while time.monotonic()<deadline:
            current=process_fingerprint(pid)
            if current is None:return
            if current!=expected:raise ValueError('process_identity_changed')
            time.sleep(0.02)
        raise ValueError('process_still_running')

    def cleanup(self,deadline,preserve_directories=False):
        failures=[]
        try:rows=self.records()
        except (ValueError,OSError,subprocess.SubprocessError) as exc:
            return CleanupResult(False,[str(exc)])
        try:self._recover(rows)
        except (ValueError,OSError,subprocess.SubprocessError) as exc:
            failures.append(str(exc))
        # A failed discovery is not permission to skip known, independently bound resources.
        try:rows=self.records()
        except (ValueError,OSError,subprocess.SubprocessError) as exc:
            failures.append(str(exc))
        reserved={r['owner'] for r in rows if r['event']=='reserve'}
        resources={}
        exits={}
        for record in rows:
            identity=record['identity']
            if record['event']=='registered':
                resources[identity]=record
                exits.pop(identity,None)
            elif record['event']=='exited' and record['kind']=='process':
                exits[identity]=record
        for row in sorted(resources.values(),key=lambda r:r['kind']=='directory'):
            if row['kind']=='directory' and (failures or preserve_directories):continue
            try:
                if row['owner'] not in reserved:raise ValueError('owner_not_reserved')
                if row['kind']=='process':self._stop_process(row,deadline,exits.get(row['identity']))
                elif row['kind']=='container':
                    self._stop_container(row,deadline)
                elif row['kind']=='directory':
                    path=Path(row['identity'])
                    if path.is_symlink() or not path.resolve().is_relative_to(self.root) or path.resolve()==self.root:
                        raise ValueError('directory_outside_owned_root')
                    if path.exists():
                        actual=path.stat()
                        expected=row['fingerprint']
                        if path.is_symlink() or actual.st_uid!=os.getuid() or (actual.st_dev,actual.st_ino)!=(expected.get('device'),expected.get('inode')):
                            raise ValueError('directory_identity_mismatch')
                        directories=[]
                        for parent,children,files in os.walk(path,followlinks=False):
                            current=Path(parent);stat=current.stat()
                            if stat.st_uid!=os.getuid() or stat.st_dev!=actual.st_dev:
                                raise ValueError('directory_member_identity_mismatch')
                            directories.append(current)
                            children[:]=[name for name in children if not (current/name).is_symlink()]
                        # Go module cache directories are readonly; change only verified owned
                        # directories, never a symlink target or a shared cache.
                        for directory in directories:directory.chmod(0o700)
                        shutil.rmtree(path)
            except (ValueError,OSError,subprocess.SubprocessError) as exc:
                failures.append(row['kind']+':'+row['identity']+':'+str(exc))
        return CleanupResult(not failures,failures)
