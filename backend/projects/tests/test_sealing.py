import subprocess
import uuid
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from django.test import SimpleTestCase, override_settings

from projects.sealing import SecretEncryptionError, seal_secret

from .fixtures import RUNTIME_CIPHERTEXT


class SealingTests(SimpleTestCase):
    def setUp(self):
        self.project_id = uuid.uuid4()
        directory = self.enterContext(TemporaryDirectory())
        self.cert = Path(directory) / "cert.pem"
        self.cert.touch()
        self.enterContext(override_settings(SEALED_SECRETS_CERT_PATH=str(self.cert)))

    @patch("projects.sealing.subprocess.run")
    def test_passes_raw_value_through_stdin(self, run):
        run.return_value.stdout = f"{RUNTIME_CIPHERTEXT}\n".encode()
        value = "пароль\n"
        result = seal_secret(self.project_id, "runtime-secrets", value)
        self.assertEqual(result, RUNTIME_CIPHERTEXT)
        run.assert_called_once_with(
            [
                "kubeseal",
                "--raw",
                "--scope",
                "strict",
                "--cert",
                str(self.cert),
                "--namespace",
                f"openpage-{self.project_id}",
                "--name",
                "runtime-secrets",
                "--from-file=/dev/stdin",
            ],
            input=value.encode(),
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=10,
            check=True,
        )

    @patch("projects.sealing.subprocess.run")
    def test_handles_timeout_bad_output_and_execution_errors(self, run):
        for error in (
            subprocess.TimeoutExpired("kubeseal", 10, output=b"secret"),
            subprocess.CalledProcessError(1, "kubeseal", stderr=b"secret"),
            FileNotFoundError("secret"),
            None,
        ):
            with self.subTest(error=type(error)):
                run.side_effect = error
                run.return_value.stdout = b"secret"
                with self.assertRaises(SecretEncryptionError) as failure:
                    seal_secret(self.project_id, "db-credentials", "secret")
                self.assertNotIn(
                    "secret", str(failure.exception).replace("kubeseal", "")
                )

    @override_settings(SEALED_SECRETS_CERT_PATH="")
    @patch("projects.sealing.subprocess.run")
    def test_requires_a_certificate_file(self, run):
        with self.assertRaisesMessage(
            SecretEncryptionError, "SEALED_SECRETS_CERT_PATH"
        ):
            seal_secret(self.project_id, "runtime-secrets", "secret")
        run.assert_not_called()
