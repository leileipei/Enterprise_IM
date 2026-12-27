"""Run P6 authentication packages and named integration cases without silent skips."""
from collections import Counter
import json
import os
import subprocess
import sys

MODULE = "github.com/leileipei/Enterprise_IM/"
# Run all tests in these packages. A sentinel per package also catches a rename
# or accidental build constraint, even when another test still passes.
AUTH = {
    "cmd/im-bootstrap-admin": ["TestRunSeedsInitialCredentialFromFile"],
    "internal/authaudit": ["TestRecordEachOutcome"],
    "internal/credential": ["TestHashPasswordRoundTrip"],
    "internal/compositeauth": ["TestAuthenticateRoutesByIssuer"],
    "internal/localauth": ["TestLoginFreshCredentialSuccess", "TestAuthenticateLockedCredential"],
    "internal/localauthconfig": ["TestConfigFromEnvDefaultsOff"],
    "internal/localauthhttp": ["TestLocalLoginEndToEndThroughComposite", "TestLoginWrongPassword"],
    "internal/localauthtoken": ["TestIssueThenAuthenticateRoundTrip"],
}
# The rest of these packages require the separate controlled full-suite runner.
NAMED = {
    "internal/access": ["TestBootstrapGroupAdminRollsBackCredentialWhenAuditFails",
                        "TestUserCredentialMigrationRollsBackAndReapplies"],
    "internal/httpserver": ["TestRealDatabaseTokenChainFreezeAndRestoreCycle"],
    "internal/policystore": ["TestClientPolicyAuditFailureRollsBack"],
    "internal/testfixtures": ["TestBrowserEnvironmentIsolation"],
    "internal/webclient": ["TestWebAuditRecordsBrowser", "TestWebLegalHoldActionsBrowser",
                           "TestWebLegalHoldsBrowser", "TestWebRetentionHistoryBrowser",
                           "TestWebRetentionPolicyBrowser", "TestWebRetentionRecordsBrowser"],
}


def verify(events, required):
    starts, successes, packages = Counter(), Counter(), Counter()
    for row in events:
        action = row["Action"]
        package, name = row.get("Package"), row.get("Test")
        if action in ("skip", "fail", "build-fail"):
            raise ValueError(f"{action}: {package} {name}")
        if name and action == "run":
            starts[package, name] += 1
        if action == "pass":
            if name:
                successes[package, name] += 1
            else:
                packages[package] += 1
    if packages != Counter({pkg: 1 for pkg, _ in required}):
        raise ValueError("missing or duplicate package result")
    for case in sorted(required):
        if starts[case] != 1 or successes[case] != 1:
            raise ValueError(f"missing or duplicate required test: {case}")
    if starts != successes:
        raise ValueError("incomplete test results")
    return len(successes)


def run(group, named=False):
    required = {(MODULE + pkg, test) for pkg, names in group.items() for test in names}
    command = ["go", "test", "-mod=readonly", "-json", "-p", "1", "-count=1", "-timeout=600s"]
    if named:
        command += ["-run", "^(" + "|".join(sorted(t for _, t in required)) + ")$"]
    # Never forward fixture output or database connection errors into a public log.
    result = subprocess.run(command + ["./" + pkg for pkg in group], stdout=subprocess.PIPE)
    count = verify((json.loads(line) for line in result.stdout.splitlines()), required)
    result.check_returncode()
    for pkg, test in sorted(required):
        print("PASS", pkg, test)
    print(f"{len(group)} packages, {count} tests including subtests, zero skips")


if __name__ == "__main__":
    for key in ("IM_TEST_DATABASE_URL", "IM_TEST_BROWSER_NODE", "CHROMIUM_EXECUTABLE", "NODE_PATH"):
        if not os.environ.get(key):
            sys.exit(f"missing required fixture: {key}")
    run(AUTH)
    run(NAMED, named=True)
