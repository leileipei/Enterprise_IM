"""Supervise commands with a deadline and preserve their actual exit status."""
import hashlib
import os
from pathlib import Path
import signal
import sys
import subprocess
import time
from typing import Dict, List
from .model import GateEvent, ResourceRef
from .registry import Registry, process_fingerprint
from .tools import python_cli


def signer_identity(proc, cwd, tool_dir, java, java_sha256, deadline):
    """Wait for the exec in the pinned SDK launcher, never register its shell."""
    limit = min(deadline, time.monotonic() + 2)
    start = None
    while time.monotonic() < limit and proc.poll() is None:
        fp = process_fingerprint(proc.pid)
        if fp is None:
            raise ValueError('signer_identity_absent')
        if start is None:
            start = fp['start_time']
        if (fp['pid'] != proc.pid or fp['pgid'] != proc.pid or fp['uid'] != os.getuid()
                or not start or fp['start_time'] != start):
            raise ValueError('signer_process_changed')
        workdir = Path(fp['workdir'])
        exe = Path(fp['executable_path'])
        # apksigner temporarily changes into build-tools to locate its JAR.
        # This transient sample never authorizes registration or a signal.
        if exe == Path('/bin/bash') and workdir in (cwd, tool_dir):
            time.sleep(.005)
            continue
        if (exe != java or fp['executable_sha256'] != java_sha256
                or workdir != cwd or proc.poll() is not None or time.monotonic() >= limit):
            raise ValueError('signer_identity_mismatch')
        return fp
    raise ValueError('signer_identity_unproven')


def run_command(name: str,kind: str,source_commit: str,argv: List[str],cwd: Path,
                env: Dict[str,str],log: Path,deadline: float,registry: Registry) -> GateEvent:
    if source_commit!=registry.commit:raise ValueError('command_source_mismatch')
    if time.monotonic()>=deadline:
        return GateEvent(name,kind,source_commit,124,log,failures=['command_deadline'])
    if argv and Path(argv[0]).resolve()==Path(sys.executable).resolve():
        argv=[str(python_cli()),*argv[1:]]
    signer = kind == 'mobile-android' and name == 'signature'
    if signer:
        tool = Path(env['ANDROID_SDK_ROOT']) / 'build-tools/36.0.0/apksigner'
        apk = Path(cwd) / 'build/app/outputs/flutter-apk/app-release.apk'
        if argv != [str(tool), 'verify', '--verbose', '--print-certs', str(apk)]:
            raise ValueError('unexpected_signer_command')
        java = (Path(env['JAVA_HOME']) / 'bin/java').resolve(strict=True)
        java_hash = hashlib.sha256(java.read_bytes()).hexdigest()
        # HotSpot can chdir to hsperfdata while creating the shared file.
        # Keep counters process-local for this verifier only. No additional
        # directory is trusted, and the build JVM's environment is unchanged.
        options = env.get('JAVA_TOOL_OPTIONS', '')
        env = dict(env, JAVA_TOOL_OPTIONS=(options + ' -XX:+PerfDisableSharedMem').strip())
    log=Path(log);log.parent.mkdir(mode=0o700,parents=True,exist_ok=True)
    proc=None;fingerprint=None;registered=False;failure=[]
    fd=os.open(log,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600)
    with os.fdopen(fd,'wb') as stream:
      diagnostic_fd=os.open(str(log)+'.stderr',os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600)
      with os.fdopen(diagnostic_fd,'wb') as diagnostic:
        try:
            proc=subprocess.Popen(argv,cwd=cwd,env=env,stdout=stream,
                                  stderr=diagnostic,start_new_session=True)
            if signer:
                try:
                    fingerprint = signer_identity(proc, Path(cwd).resolve(), tool.parent.resolve(),
                                                  java, java_hash, deadline)
                except ValueError:
                    # Give our own unregistered child time to exit naturally.
                    # An unproven process must never authorize a group signal.
                    try:
                        proc.wait(timeout=max(0, deadline-time.monotonic()))
                    except subprocess.TimeoutExpired:
                        pass
                    raise
            else:
                fingerprint=process_fingerprint(proc.pid)
            if fingerprint:
                registry.add(ResourceRef('process',registry.owner,str(proc.pid),fingerprint));registered=True
            while proc.poll() is None:
                remaining=deadline-time.monotonic()
                if remaining<=0:
                    failure.append('command_deadline');break
                try:proc.wait(timeout=min(0.05,remaining))
                except subprocess.TimeoutExpired:pass
        finally:
            if proc and proc.poll() is None:
                actual=process_fingerprint(proc.pid)
                if actual and actual==fingerprint and actual['pgid']==proc.pid:
                    os.killpg(proc.pid,signal.SIGTERM)
                    try:proc.wait(timeout=1)
                    except subprocess.TimeoutExpired:
                        if process_fingerprint(proc.pid)==fingerprint:os.killpg(proc.pid,signal.SIGKILL)
                        proc.wait(timeout=1)
                else:
                    failure.append('command_identity_unproven')
            if proc and registered:
                registry.lifecycle(str(proc.pid),'exited',{'exit_code':proc.returncode,'gate':name})
    rc=proc.returncode if proc and proc.returncode is not None else 125
    return GateEvent(name,kind,source_commit,rc,log,failures=failure)
