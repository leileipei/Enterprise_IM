"""Run the deployment scripts with disposable clients, never a user database."""
import os
from pathlib import Path
import secrets
import subprocess
import tempfile
import unittest


DEPLOY = Path(__file__).resolve().parents[2] / "deploy"


class DeploymentLogs(unittest.TestCase):
    def exercise(self, operation, status):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            marker = secrets.token_hex(16)
            dsn = f"postgresql://example:{marker}@invalid.test/db"
            source = root / "input.sql"
            source.write_text("SELECT 1;\n")
            client = root / ("pg_dump" if operation == "backup" else "psql")
            # Model even a malformed-DSN error which quotes the supplied input.
            client.write_text("""#!/bin/sh
if [ "$1" = "--version" ]; then echo 'pg_dump (PostgreSQL) 16'; exit; fi
found=false
for arg do
  if [ "$arg" = "$IM_DATABASE_URL" ]; then found=true; fi
  case "$arg" in --file=*) dest=${arg#--file=} ;; esac
done
$found || exit 91
if [ "$CLIENT_STATUS" != 0 ]; then
  echo "invalid connection string: $IM_DATABASE_URL" >&2
  exit "$CLIENT_STATUS"
fi
if [ -n "$dest" ]; then echo 'SELECT 1;' > "$dest"; fi
""")
            client.chmod(0o700)
            result = subprocess.run(
                ["sh", str(DEPLOY / (operation + ".sh"))],
                env=dict(PATH=tmp + os.pathsep + os.defpath, IM_DATABASE_URL=dsn,
                         BACKUP_DIR=tmp, BACKUP_LABEL="sample", BACKUP_FILE=str(source),
                         CLIENT_STATUS=str(status)),
                capture_output=True, text=True, timeout=10,
            )
            self.assertEqual(result.returncode, status)
            self.assertFalse(marker in result.stdout + result.stderr, "connection details logged")
            if status:
                self.assertIn(operation, result.stderr)
            if operation == "backup":
                manifest = root / "enterprise_im-sample.manifest.txt"
                self.assertEqual(manifest.exists(), status == 0)
                if not status:
                    self.assertFalse(marker in manifest.read_text())

    def test_backup_keeps_connection_private(self):
        for status in (0, 17):
            with self.subTest(status=status):
                self.exercise("backup", status)

    def test_restore_keeps_connection_private(self):
        for status in (0, 19):
            with self.subTest(status=status):
                self.exercise("restore", status)
