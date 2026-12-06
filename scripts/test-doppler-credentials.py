import base64
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).with_name("fetch-deploy-credentials.sh").resolve()
PRODUCTION = Path(__file__).with_name("fetch-production-configuration.sh").resolve()
TOKEN = "fixture-doppler-token"
PASSWORD = "fixture-deploy-password"

MOCK_CURL = r'''
import json
import os
import sys

data = sys.stdin.buffer.read()
assert data == ("Authorization: Bearer " + os.environ["FIXTURE_DOPPLER_TOKEN"] + "\n").encode()
assert "DOPPLER_TOKEN" not in os.environ
assert "fixture-doppler-token" not in " ".join(sys.argv)
assert "--output" not in sys.argv
requested = next(arg for arg in sys.argv if arg.startswith("secrets="))
assert "TEST_STUDENT_" not in requested and "TEST_MENTOR_" not in requested
case = os.environ["DOPPLER_FIXTURE_CASE"]
if case == "curl error":
    raise SystemExit(22)
if case == "invalid JSON":
    sys.stdout.write("!invalid")
    raise SystemExit(0)
values = {
    "DEPLOY_SSH_HOST": "fixture.test",
    "DEPLOY_SSH_PORT": "22",
    "DEPLOY_SSH_USER": "fixture",
    "DEPLOY_SSH_PASSWORD": "fixture-deploy-password",
    "DEPLOY_SSH_KNOWN_HOSTS": "first line\nsecond line\n",
    "OTHER_SECRET": "fixture-other-secret",
    "DATABASE_RUNTIME_URL": "postgres://nebula_runtime:runtime-password@postgres:5432/nebula?sslmode=disable",
    "NEBULA_TERMINAL_PENDING_POLICY": "off",
    "API_KEY_HASH_PEPPER_NEXT": "next-pepper",
    "CONTROL_MAX_REQUEST_BYTES": "1048576",
    "GATEWAY_REQUEST_BODY_TIMEOUT_SECONDS": "120",
    "HTTP_TRUSTED_PROXY_CIDRS": "172.31.10.2/32",
    "TEST_MENTOR_1_EMAIL": "old-mentor@example.test",
}
if case == "missing field":
    values.pop("DEPLOY_SSH_USER")
if case == "invalid field":
    values["DEPLOY_SSH_USER"] = "fixture\0invalid"
payload = {"secrets": {key: {"raw": value} for key, value in values.items()}}
sys.stdout.write(json.dumps(payload))
'''

DEPLOY_COMMAND = r'''
import os
assert "DOPPLER_TOKEN" not in os.environ and "OTHER_SECRET" not in os.environ
assert os.environ["DEPLOY_SSH_HOST"] == "fixture.test"
assert os.environ["DEPLOY_SSH_PORT"] == "22"
assert os.environ["DEPLOY_SSH_USER"] == "fixture"
assert os.environ["DEPLOY_SSH_PASSWORD"] == "fixture-deploy-password"
assert os.environ["DEPLOY_SSH_KNOWN_HOSTS"] == "first line\nsecond line\n"
print("deployment fixture reached")
'''

PRODUCTION_COMMAND = r'''
import os
assert "DOPPLER_TOKEN" not in os.environ
assert "TEST_STUDENT_1_EMAIL" not in os.environ and "TEST_MENTOR_1_EMAIL" not in os.environ
assert "ALLOW_TEST_ACCOUNT_BOOTSTRAP" not in os.environ
assert os.environ["DATABASE_RUNTIME_URL"].startswith("postgres://nebula_runtime:")
assert os.environ["HTTP_TRUSTED_PROXY_CIDRS"] == "172.31.10.2/32"
assert os.environ["CONTROL_MAX_REQUEST_BYTES"] == "1048576"
print("production fixture reached")
'''

class DopplerCredentialTests(unittest.TestCase):
    def fixture(self, temporary):
        directory = Path(temporary)
        mock = directory / "curl_mock.py"
        mock.write_text(MOCK_CURL, encoding="utf-8")
        sitecustomize = directory / "sitecustomize.py"
        sitecustomize.write_text(
            "import os, subprocess\n"
            "if os.name == 'nt':\n"
            "    def _execvpe(file, args, env):\n"
            "        raise SystemExit(subprocess.Popen(args, env=env).wait())\n"
            "    os.execvpe = _execvpe\n",
            encoding="utf-8",
        )
        curl = directory / "curl"
        curl.write_bytes(b'#!/bin/sh\nexec "$NEBULA_FIXTURE_PYTHON" "$NEBULA_FIXTURE_CURL" "$@"\n')
        curl.chmod(0o700)
        python3 = directory / "python3"
        python3.write_bytes(b'#!/bin/sh\nexec "$NEBULA_FIXTURE_PYTHON" "$@"\n')
        python3.chmod(0o700)
        scratch = directory / "scratch"
        scratch.mkdir()
        return directory, mock, scratch

    def run_script(self, script, case, target, directory, mock, scratch):
        env = dict(os.environ)
        env.update({
            "PATH": directory.as_posix() + os.pathsep + env["PATH"],
            "TMPDIR": str(scratch),
            "PYTHONDONTWRITEBYTECODE": "1",
            "PYTHONPATH": str(directory),
            "NEBULA_FIXTURE_PYTHON": sys.executable,
            "NEBULA_FIXTURE_CURL": str(mock),
            "FIXTURE_DOPPLER_TOKEN": TOKEN,
            "DOPPLER_FIXTURE_CASE": case,
            "DOPPLER_TOKEN": TOKEN + ("\ninvalid" if case == "header newline" else ""),
            "DEPLOY_SSH_PASSWORD": "stale-fixture",
            "TEST_STUDENT_1_EMAIL": "inherited-student@example.test",
            "ALLOW_TEST_ACCOUNT_BOOTSTRAP": "1",
        })
        bash = Path(os.environ["ProgramFiles"]) / "Git" / "usr" / "bin" / "bash.exe" if os.name == "nt" else shutil.which("bash")
        return subprocess.run([str(bash), "--noprofile", "--norc", "-x", str(script), *target],
                              env=env, capture_output=True, text=True, timeout=15)

    def assert_secret_free(self, result, scratch):
        output = result.stdout + result.stderr
        self.assertNotIn(TOKEN, output)
        self.assertNotIn(PASSWORD, output)
        for secret in (TOKEN, PASSWORD):
            self.assertNotIn(base64.b64encode(secret.encode()).decode(), output)
        self.assertEqual(list(scratch.iterdir()), [])

    def test_fetch_deploy_without_artifacts_or_secret_output(self):
        with tempfile.TemporaryDirectory(prefix="nebula-doppler-test-") as temporary:
            directory, mock, scratch = self.fixture(temporary)
            command = directory / "deploy_fixture.py"
            command.write_text(DEPLOY_COMMAND, encoding="utf-8")
            cases = ["success", "curl error", "invalid JSON", "missing field", "invalid field", "exec error"]
            if os.name != "nt":
                cases.append("header newline")
            for case in cases:
                with self.subTest(case=case):
                    target = [sys.executable, str(command)]
                    if case == "exec error":
                        target = ["nebula-fixture-missing-command"]
                    result = self.run_script(SCRIPT, case, target, directory, mock, scratch)
                    self.assert_secret_free(result, scratch)
                    if case == "success":
                        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
                        self.assertIn("deployment fixture reached", result.stdout)
                    else:
                        self.assertNotEqual(result.returncode, 0)
                        self.assertNotIn("deployment fixture reached", result.stdout)
                        expected = {
                            "curl error": "request failed",
                            "invalid JSON": "invalid JSON",
                            "missing field": "missing deployment credential",
                            "invalid field": "contains a NUL byte",
                            "exec error": "Unable to start",
                            "header newline": "valid DOPPLER_TOKEN",
                        }[case]
                        self.assertIn(expected, result.stdout + result.stderr)

    def test_production_configuration_trace_is_secret_free(self):
        with tempfile.TemporaryDirectory(prefix="nebula-production-doppler-") as temporary:
            directory, mock, scratch = self.fixture(temporary)
            command = directory / "production_fixture.py"
            command.write_text(PRODUCTION_COMMAND, encoding="utf-8")
            result = self.run_script(PRODUCTION, "success", [sys.executable, str(command)], directory, mock, scratch)
            self.assert_secret_free(result, scratch)
            self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
            self.assertIn("production fixture reached", result.stdout)

if __name__ == "__main__":
    unittest.main()
