"""The PR gate must fail even when 'go test' silently skips a required fixture."""
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "scripts"))
import ci_required as gate


class RequiredTests(unittest.TestCase):
    def setUp(self):
        self.pkg = "github.com/leileipei/Enterprise_IM/internal/localauth"
        self.case = {"Package": self.pkg, "Test": "TestLoginFreshCredentialSuccess"}
        self.events = [dict(self.case, Action="run"), dict(self.case, Action="pass"),
                       {"Package": self.pkg, "Action": "pass"}]
        self.required = {(self.pkg, self.case["Test"])}

    def test_complete(self):
        self.assertEqual(gate.verify(self.events, self.required), 1)

    def test_require_run_and_package_success(self):
        for i in range(3):
            with self.subTest(i=i), self.assertRaises(ValueError):
                gate.verify(self.events[:i] + self.events[i + 1:], self.required)

    def test_skip_failure_duplicate_and_cross_package_are_rejected(self):
        for item in [dict(self.case, Action="skip"), dict(self.case, Action="fail"),
                     dict(self.case, Action="pass"),
                     dict(self.case, Test="TestLoginFreshCredentialSuccess/sub", Action="skip")]:
            with self.subTest(item=item), self.assertRaises(ValueError):
                gate.verify(self.events + [item], self.required)
        with self.assertRaises(ValueError):
            gate.verify(self.events, {("other", self.case["Test"])})

    def test_workflow_calls_the_gate(self):
        workflow = (ROOT / ".github/workflows/repo-gates.yml").read_text()
        self.assertIn("python3 scripts/ci_required.py", workflow)
        self.assertIn("test_deploy_logging.py", workflow)
        self.assertIn("IM_TEST_DATABASE_URL", workflow)
        self.assertIn("IM_TEST_BROWSER_NODE", workflow)
