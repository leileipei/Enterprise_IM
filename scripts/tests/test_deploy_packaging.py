"""Deployment image contract for first-admin handoff."""
from pathlib import Path
import shlex
import unittest

ROOT = Path(__file__).resolve().parents[2]


class BootstrapImage(unittest.TestCase):
    def test_image_builds_bootstrap_without_test_idp(self):
        source = (ROOT / 'deploy/Dockerfile').read_text().replace('\\\n', ' ')
        build, = [shlex.split(line) for line in source.splitlines()
                  if line.startswith('RUN ') and 'go build ' in line]
        self.assertIn('./cmd/im-bootstrap-admin', build)
        self.assertNotIn('./cmd/im-local-test-idp', build)
        self.assertIn('USER im', source.splitlines())

    def test_secret_files_excluded_from_build_context(self):
        excluded = (ROOT / 'deploy/Dockerfile.dockerignore').read_text().splitlines()
        for pattern in ('deploy/secrets', '**/*.pem', '**/*.key'):
            self.assertIn(pattern, excluded)
