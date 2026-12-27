#!/usr/bin/env python3
"""Offline P6 deployment rehearsal. Only a disposable, networkless PostgreSQL is used."""
from contextlib import contextmanager
from pathlib import Path
import json
import os
import secrets
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parents[1]
LABEL = "im.rehearsal=" + secrets.token_hex(16)
PG = "postgres:16-alpine"
TENANT = "00000000-0000-4000-8000-000000000301"
SEED = f"""
INSERT INTO tenants(id,code,name) VALUES ('{TENANT}','trial','Synthetic');
INSERT INTO legal_entities(id,tenant_id,code,name)
VALUES ('00000000-0000-4000-8000-000000000311','{TENANT}','trial','Synthetic');
INSERT INTO organizations(id,tenant_id,legal_entity_id,org_type,code,name)
VALUES ('00000000-0000-4000-8000-000000000321','{TENANT}',
'00000000-0000-4000-8000-000000000311','company','trial','Synthetic');
"""


def require(ok, message):
    if not ok:
        raise RuntimeError(message)


def docker(*args, data=b"", env=None, optional=False):
    # Suppress child streams, including auth responses and client diagnostics.
    result = subprocess.run(["docker", *args], input=data, capture_output=True,
                            env={**os.environ, **(env or {})}, timeout=90)
    if not optional:
        require(result.returncode == 0, "docker " + args[0] + " failed")
    return result.stdout


@contextmanager
def container(image, *cmd, network="none", env=None, mounts=()):
    flags = [flag for name in (env or {}) for flag in ("-e", name)]
    cid = docker("create", "-i", "--pull=never", "--network", network, "--label", LABEL,
                 "--log-driver=none", *mounts, *flags, image, *cmd, env=env).decode().strip()
    try:
        yield cid
    finally:
        owner = docker("inspect", "-f", '{{index .Config.Labels "im.rehearsal"}}', cid)
        require(owner.decode().strip() == LABEL.split("=")[1], "owner mismatch")
        docker("rm", "-fv", cid)


def sql(pg, db, query):
    return docker("exec", "-i", pg, "psql", "-XAtq", "-U", "postgres", "-d", db,
                  "-v", "ON_ERROR_STOP=1", data=query.encode()).decode().strip()


def request(pg, path, body=None, token=None):
    # No published ports, proxy or external HTTP client. Feed sensitive input via stdin.
    raw = json.dumps(body).encode() if body else b""
    header = f"{'POST' if body else 'GET'} {path} HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n"
    if body:
        header += f"Content-Type: application/json\r\nContent-Length: {len(raw)}\r\n"
    if token:
        header += f"Authorization: Bearer {token}\r\n"
    # Keep stdin open until the response. A TCP half-close from nc can cancel
    # the Go handler's request context before its database work completes.
    read_fd, write_fd = os.pipe()
    with os.fdopen(read_fd, "rb") as reader, os.fdopen(write_fd, "wb") as writer:
        writer.write(header.encode() + b"\r\n" + raw)
        writer.flush()
        response = subprocess.run(
            ["docker", "exec", "-i", pg, "busybox", "nc", "-w", "5", "127.0.0.1", "8080"],
            stdin=reader, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, timeout=20,
        ).stdout
    head, _, payload = response.partition(b"\r\n\r\n")
    return head[9:12], payload


def login(pg, image, db, pw):
    network = "container:" + pg
    common = {"IM_DATABASE_URL": f"postgresql://postgres:{pw}@127.0.0.1:5432/{db}?sslmode=disable"}
    password = secrets.token_hex(24)
    admin = {**common, "IM_BOOTSTRAP_ADMIN_ENABLED": "true",
             "IM_BOOTSTRAP_ADMIN_PASSWORD_FILE": "/tmp/pass"}
    bootstrap = ("set -eu; umask 077; cat > /tmp/pass; "
                 "exec im-bootstrap-admin -tenant trial -organization trial "
                 "-employee-no E001 -display-name Synthetic")
    with container(image, "sh", "-c", bootstrap, env=admin, network=network,
                   mounts=("--tmpfs", "/tmp:mode=1777")) as cid:
        docker("start", "-ai", cid, data=password.encode())
        require(docker("wait", cid).strip() == b"0", "bootstrap failed")
    require(sql(pg, db, "SELECT count(*) FROM user_credentials") == "1", "credential missing")
    require(sql(pg, db, "SELECT count(*) FROM admin_grants WHERE role='group_admin'") == "1",
            "initial administrator grant missing")
    config = {**common, "IM_HTTP_ADDR": "127.0.0.1:8080", "IM_LOCAL_AUTH_ENABLED": "true",
              "IM_LOCAL_AUTH_PRIVATE_KEY_PATH": "/tmp/key", "IM_LOCAL_AUTH_KEY_ID": "trial",
              "IM_LOCAL_AUTH_ISSUER": "https://trial.invalid", "IM_LOCAL_AUTH_AUDIENCE": "trial"}
    key = subprocess.check_output(["openssl", "genrsa", "2048"], stderr=subprocess.DEVNULL)
    with container(image, "sh", "-c", "set -eu; umask 077; cat >/tmp/key; exec im-api",
                   env=config, network=network, mounts=("--tmpfs", "/tmp:mode=1777")) as api:
        with subprocess.Popen(["docker", "start", "-ai", api], stdin=subprocess.PIPE,
                              stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL) as proc:
            try:
                proc.stdin.write(key)
                proc.stdin.close()
                for _ in range(50):
                    require(proc.poll() is None, "api startup failed")
                    if request(pg, "/health/ready")[0] == b"200":
                        break
                    time.sleep(.2)
                else:
                    raise RuntimeError("readiness timeout")
                status, payload = request(pg, "/api/v1/auth/local/login",
                                          {"tenant": "trial", "employee_no": "E001", "password": password})
                if status != b"200":
                    print("login status", int(status) if status.isdigit() else "no response",
                          "auth rows", sql(pg, db, "SELECT count(*) FROM auth_events"),
                          "outcome", sql(pg, db, "SELECT outcome FROM auth_events LIMIT 1"))
                    raise RuntimeError("login failed")
                token = json.loads(payload)["access_token"]
                status, payload = request(pg, "/api/v1/me", token=token)
                require(status == b"200", "me failed")
                identity = json.loads(payload)
                require(identity["tenant_id"] == TENANT and identity["global_employee_no"] == "E001"
                        and len(identity["memberships"]) == 1,
                        "unexpected identity")
                require(sql(pg, db, "SELECT count(*) FROM auth_events WHERE outcome='success'") == "1",
                        "login audit missing")
                print(db, "bootstrap, readiness, login, /me and login audit OK")
            finally:
                if proc.poll() is None:
                    docker("stop", "-t", "10", api)
                    proc.wait(timeout=15)


def rehearse(image):
    db_pass = secrets.token_hex(24)
    migrations = sorted((ROOT / "db/migrations").glob("*.up.sql"))
    require([p.name[:6] for p in migrations] == [f"{i:06}" for i in range(1, 29)],
            "recheck the release migration range")
    with container(image, "sh", "-ec", "test $(id -u) != 0; command -v im-bootstrap-admin; "
                   "! command -v im-local-test-idp") as check:
        docker("start", "-a", check)
        require(docker("wait", check).strip() == b"0", "image packaging mismatch")
    with container(image, "im-bootstrap-admin") as check:
        docker("start", check)
        require(docker("wait", check).strip() == b"1", "bootstrap default gate missing")
    print("non-root image, disabled bootstrap default and test IdP exclusion OK")
    with container(PG, env={"POSTGRES_PASSWORD": db_pass},
                   mounts=("--tmpfs", "/var/lib/postgresql/data:rw,size=1g")) as pg:
        docker("start", pg)
        for _ in range(80):
            if b"accepting connections" in docker("exec", pg, "pg_isready", "-h", "127.0.0.1",
                                                   "-U", "postgres", optional=True):
                break
            time.sleep(.25)
        else:
            raise RuntimeError("PostgreSQL unavailable")
        print("PostgreSQL", sql(pg, "postgres", "SHOW server_version"))
        for db in ("fresh", "legacy", "candidate", "fallback"):
            docker("exec", pg, "createdb", "-U", "postgres", db)
        for name in ("migrate", "backup", "restore"):
            docker("cp", str(ROOT / "deploy" / (name + ".sh")), pg + ":/" + name + ".sh")
        docker("cp", str(ROOT / "db/migrations"), pg + ":/migrations")

        def script(name, db, *options):
            return docker("exec", "-e", f"IM_DATABASE_URL=postgresql:///{db}?user=postgres",
                          *options, pg, "sh", "/" + name + ".sh")

        require(b"applied 28 migration" in script("migrate", "fresh"), "fresh migration mismatch")
        sql(pg, "fresh", SEED)
        for migration in migrations[:26]:
            sql(pg, "legacy", migration.read_text())
        sql(pg, "legacy", SEED)
        tables = "SELECT tablename FROM pg_tables WHERE schemaname='public' ORDER BY 1"
        sample = "SELECT count(*) FROM organizations WHERE code='trial'"
        old = sql(pg, "legacy", tables)
        new = sql(pg, "fresh", tables)
        require(set(new.splitlines()) - set(old.splitlines()) == {"auth_events", "user_credentials"},
                "unexpected schema change")
        script("backup", "legacy", "-e", "BACKUP_DIR=/tmp", "-e", "BACKUP_LABEL=trial")
        dump = "/tmp/enterprise_im-trial.sql"
        checksum = docker("exec", pg, "sha256sum", dump).split()[0]
        manifest = docker("exec", pg, "cat", "/tmp/enterprise_im-trial.manifest.txt")
        require(b"sha256=" + checksum in manifest, "backup checksum mismatch")
        script("restore", "candidate", "-e", "BACKUP_FILE=" + dump)
        require(sql(pg, "candidate", tables) == old, "baseline restore failed")
        for migration in migrations[26:]:
            sql(pg, "candidate", migration.read_text())
        require(sql(pg, "candidate", tables) == new and sql(pg, "candidate", sample) == "1",
                "upgrade validation failed")
        print("26 -> 28, tables", len(old.splitlines()), "->", len(new.splitlines()), "sample preserved")
        for target in ("fresh", "candidate"):
            login(pg, image, target, db_pass)
        script("restore", "fallback", "-e", "BACKUP_FILE=" + dump)
        for target in ("legacy", "fallback"):
            require(sql(pg, target, tables) == old and sql(pg, target, sample) == "1"
                    and sql(pg, target, "SELECT count(*) FROM users") == "0", "rollback mismatch")
        print("pre-upgrade snapshot restored to clean fallback, source unchanged")


if __name__ == "__main__":
    if len(sys.argv) != 2:
        sys.exit("usage: test-deploy-rehearsal.py <local-backend-image>")
    try:
        rehearse(sys.argv[1])
    finally:
        require(not docker("ps", "-aq", "--filter", "label=" + LABEL), "fixture cleanup incomplete")
        print("owned container cleanup verified")
