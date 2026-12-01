import json
import subprocess
import uuid
from base64 import b64encode
from pathlib import Path
from tempfile import TemporaryDirectory
from unittest.mock import patch

from django.contrib.auth import get_user_model
from django.core.exceptions import ValidationError
from django.db import connection
from django.test import SimpleTestCase, TransactionTestCase, override_settings
from django.urls import reverse

from .engine_api import (
    EngineAPIError,
    EngineRegistrationError,
    get_project_state,
    send_registration,
)
from .models import Project
from .sealing import SecretEncryptionError, seal_secret
from .services import register_project, retry_registration

RUNTIME_CIPHERTEXT = b64encode(b"\x01\x00" + bytes(272)).decode()
POSTGRESQL_CIPHERTEXT = b64encode(b"\x01\x00" + b"a" * 272).decode()


@override_settings(PROJECTS_BASE_DOMAIN="Пример.РФ")
class RegistrationTests(TransactionTestCase):
    def setUp(self):
        self.owner = get_user_model().objects.create_user(
            email="owner@example.com", name="Владелец"
        )
        self.config = {
            "services": {"backend": {"dockerfile": "Dockerfile"}},
            "postgresql": {"enabled": True},
            "secrets": {"API_TOKEN": "секретное значение"},
        }
        self.fields = dict(
            owner=self.owner,
            name="Демо",
            repo_url="https://git.example.org/team/app.git",
            subdomain="demo",
            config=self.config,
        )

    @patch("projects.services.secrets.token_urlsafe", return_value="пароль")
    @patch("projects.services.seal_secret")
    @patch("projects.services.send_registration")
    def test_saves_ciphertexts_before_request_and_reuses_them(
        self, send, seal, password
    ):
        seal.side_effect = [RUNTIME_CIPHERTEXT, POSTGRESQL_CIPHERTEXT]

        def engine(project, body):
            self.assertTrue(connection.get_autocommit())
            saved = Project.objects.get(pk=project.pk)
            self.assertEqual(saved.pk.version, 4)
            self.assertEqual(saved.config["secrets"], {"API_TOKEN": RUNTIME_CIPHERTEXT})
            self.assertNotIn("hostname", saved.config)
            self.assertEqual(saved.postgresql_encrypted_password, POSTGRESQL_CIPHERTEXT)
            payload = json.loads(body)
            self.assertEqual(
                payload,
                {
                    "id": str(saved.pk),
                    "repo_url": saved.repo_url,
                    "enabled": True,
                    "config": {
                        **saved.config,
                        "hostname": "demo.xn--e1afmkfd.xn--p1ai",
                    },
                },
            )
            if send.call_count == 1:
                self.assertEqual(
                    saved.registration_status, Project.RegistrationStatus.PENDING
                )
                raise EngineRegistrationError("Истекло время ожидания Engine API.")
            return 3

        send.side_effect = engine
        with self.assertRaises(EngineRegistrationError):
            register_project(**self.fields)
        project = Project.objects.get()
        self.assertEqual(project.registration_status, Project.RegistrationStatus.FAILED)
        self.assertEqual(project.config_revision, 1)

        retry_registration(project.pk)
        project.refresh_from_db()
        self.assertEqual(project.config_revision, 3)
        self.assertEqual(
            project.registration_status, Project.RegistrationStatus.REGISTERED
        )
        self.assertEqual(send.call_args_list[0].args[1], send.call_args_list[1].args[1])
        self.assertEqual(seal.call_count, 2)
        self.assertEqual(
            seal.call_args_list[0].args,
            (project.pk, "runtime-secrets", "секретное значение"),
        )
        self.assertEqual(
            seal.call_args_list[1].args, (project.pk, "db-credentials", "пароль")
        )
        password.assert_called_once_with(32)
        self.assertEqual(self.config["secrets"], {"API_TOKEN": "секретное значение"})

    @patch("projects.services.seal_secret")
    @patch("projects.services.send_registration")
    def test_rejects_invalid_input_before_sealing(self, send, seal):
        for changes in (
            {"repo_url": "http://git.example.org/team/app.git"},
            {"repo_url": "https://127.0.0.1/team/app.git"},
            {"repo_url": "https://git.example.org/team/app.git?"},
            {"config": {**self.config, "env": {"DB_USER": "user"}}},
            {"config": {**self.config, "secrets": {"DB_PASSWORD": "plain"}}},
            {"config": {**self.config, "secrets": {"API_TOKEN": False}}},
        ):
            with self.subTest(changes=changes), self.assertRaises(ValidationError):
                register_project(**{**self.fields, **changes})
        seal.assert_not_called()
        send.assert_not_called()
        self.assertFalse(Project.objects.exists())

    @patch("projects.services.seal_secret", side_effect=SecretEncryptionError("Ошибка"))
    @patch("projects.services.send_registration")
    def test_encryption_failure_leaves_no_project(self, send, seal):
        with self.assertRaises(SecretEncryptionError):
            register_project(**self.fields)
        seal.assert_called_once()
        send.assert_not_called()
        self.assertFalse(Project.objects.exists())

    @patch("projects.services.send_registration")
    def test_rejects_a_request_larger_than_engine_limit(self, send):
        self.fields["config"] = {
            "services": {"backend": {"dockerfile": "Dockerfile"}},
            "env": {"LONG_VALUE": "a" * (16 * 1024)},
        }
        with self.assertRaisesMessage(ValidationError, "16 КиБ"):
            register_project(**self.fields)
        send.assert_not_called()
        self.assertFalse(Project.objects.exists())

    @patch("projects.services.seal_secret", return_value=POSTGRESQL_CIPHERTEXT)
    @patch("projects.services.send_registration", return_value=1)
    def test_admin_retries_existing_project_and_initializes_password_once(
        self, send, seal
    ):
        self.config.pop("secrets")
        project = Project.objects.create(**self.fields)
        admin = get_user_model().objects.create_superuser(
            email="admin@example.com", name="Администратор"
        )
        self.client.force_login(admin)
        url = reverse("admin:projects_project_changelist")
        for _ in range(2):
            response = self.client.post(
                url,
                {"action": "retry_engine_registration", "_selected_action": project.pk},
            )
            self.assertRedirects(response, url, fetch_redirect_response=False)

        project.refresh_from_db()
        self.assertEqual(
            project.registration_status, Project.RegistrationStatus.REGISTERED
        )
        self.assertEqual(project.postgresql_encrypted_password, POSTGRESQL_CIPHERTEXT)
        self.assertEqual(seal.call_args.args[:2], (project.pk, "db-credentials"))
        seal.assert_called_once()
        self.assertEqual(send.call_count, 2)

    @patch("projects.services.send_registration")
    def test_late_failure_preserves_success_of_another_attempt(self, send):
        self.config.pop("secrets")
        self.config["postgresql"]["enabled"] = False

        def engine(project, body):
            if send.call_count == 1:
                retry_registration(project.pk)
                raise EngineRegistrationError("Истекло время ожидания Engine API.")
            return 1

        send.side_effect = engine
        with self.assertRaises(EngineRegistrationError):
            register_project(**self.fields)
        project = Project.objects.get()
        self.assertEqual(
            project.registration_status, Project.RegistrationStatus.REGISTERED
        )
        self.assertEqual(project.postgresql_encrypted_password, "")


@override_settings(
    ENGINE_API_URL="http://engine:4444/", ENGINE_PLATFORM_TOKEN="platform-token"
)
class EngineClientTests(SimpleTestCase):
    def setUp(self):
        self.project = Project(repo_url="https://git.example.org/team/app.git")
        self.body = b'{"config":{}}'
        self.result = {
            "id": str(self.project.pk),
            "repo_url": self.project.repo_url,
            "config_revision": 1,
        }

    @patch("projects.engine_api.HTTPConnection")
    def test_reads_the_current_build_with_the_platform_token(self, connection_class):
        connection = connection_class.return_value
        response = connection.getresponse.return_value.__enter__.return_value
        response.status = 200
        state = {
            "id": str(self.project.pk),
            "enabled": True,
            "source_sha": "a" * 40,
            "observed_revision": 2,
            "config_revision": 1,
            "build_status": "succeeded",
        }
        response.read.return_value = json.dumps(state).encode()
        self.assertEqual(get_project_state(self.project.pk), state)
        connection.request.assert_called_once_with(
            "GET",
            f"/internal/v1/projects/{self.project.pk}/state",
            body=None,
            headers={"Authorization": "Bearer platform-token"},
        )
        response.read.return_value = json.dumps({**state, "source_sha": None}).encode()
        with self.assertRaises(EngineAPIError):
            get_project_state(self.project.pk)

    @patch("projects.engine_api.HTTPConnection")
    def test_accepts_created_and_existing_projects(self, connection_class):
        connection = connection_class.return_value
        response = connection.getresponse.return_value.__enter__.return_value
        for status in (201, 200):
            with self.subTest(status=status):
                response.status = status
                response.read.return_value = json.dumps(self.result).encode()
                self.assertEqual(send_registration(self.project, self.body), 1)
        connection_class.assert_called_with("engine", 4444, timeout=10)
        connection.request.assert_called_with(
            "POST",
            "/internal/v1/projects",
            body=self.body,
            headers={
                "Authorization": "Bearer platform-token",
                "Content-Type": "application/json",
            },
        )

    @patch("projects.engine_api.HTTPConnection")
    def test_does_not_read_error_bodies_or_follow_redirects(self, connection_class):
        connection = connection_class.return_value
        response = connection.getresponse.return_value.__enter__.return_value
        for status in (307, 400, 401, 409, 503):
            with (
                self.subTest(status=status),
                self.assertRaisesMessage(EngineRegistrationError, f"HTTP {status}"),
            ):
                response.status = status
                send_registration(self.project, self.body)
        response.read.assert_not_called()
        self.assertEqual(connection.request.call_count, 5)

    @patch("projects.engine_api.HTTPConnection")
    def test_rejects_an_invalid_confirmation(self, connection_class):
        response = connection_class.return_value.getresponse.return_value.__enter__.return_value
        response.status = 200
        for body in (
            b"<html>",
            json.dumps({**self.result, "id": str(uuid.uuid4())}).encode(),
            json.dumps({**self.result, "config_revision": True}).encode(),
        ):
            with self.subTest(body=body), self.assertRaises(EngineRegistrationError):
                response.read.return_value = body
                send_registration(self.project, self.body)

    @patch("projects.engine_api.HTTPConnection")
    def test_handles_transport_errors_without_exposing_details(self, connection_class):
        request = connection_class.return_value.request
        for error, message in (
            (TimeoutError("platform-token"), "Истекло время ожидания Engine API."),
            (
                ConnectionRefusedError("platform-token"),
                "Не удалось выполнить запрос к Engine API.",
            ),
        ):
            with self.subTest(error=type(error)):
                request.side_effect = error
                with self.assertRaises(EngineRegistrationError) as failure:
                    send_registration(self.project, self.body)
                self.assertEqual(str(failure.exception), message)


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
