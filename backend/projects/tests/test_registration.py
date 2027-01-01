import json
from unittest.mock import patch

from django.contrib.auth import get_user_model
from django.core.exceptions import ValidationError
from django.db import connection
from django.test import TransactionTestCase, override_settings
from django.urls import reverse

from projects.engine_api import (
    EngineRegistrationError,
)
from projects.models import Project
from projects.sealing import SecretEncryptionError
from projects.services import register_project, retry_registration

from .fixtures import POSTGRESQL_CIPHERTEXT, RUNTIME_CIPHERTEXT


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

    def test_admin_rejects_duplicate_service_names_and_preserves_saved_config(self):
        admin = get_user_model().objects.create_superuser(
            email="admin@example.com", name="Администратор"
        )
        self.client.force_login(admin)
        url = reverse("admin:projects_project_add")
        fields = {
            **self.fields,
            "owner": self.owner.pk,
            "config": (
                '{"services":{"bot":{"dockerfile":"Dockerfile"},'
                '"bot":{"dockerfile":"Other"}}}'
            ),
        }
        response = self.client.post(url, fields)
        self.assertIn("config", response.context["adminform"].form.errors)
        self.assertFalse(Project.objects.exists())

        fields["config"] = '{"services":{"bot":{"dockerfile":"Dockerfile"}}}'
        self.assertEqual(self.client.post(url, fields).status_code, 302)
        project = Project.objects.get()
        url = reverse("admin:projects_project_change", args=[project.pk])
        fields["config"] = '{"services":{"renamed":{"dockerfile":"Dockerfile"}}}'
        self.assertEqual(self.client.post(url, fields).status_code, 302)
        project.refresh_from_db()
        self.assertEqual(set(project.services), {"bot"})

    @patch("projects.services.secrets.token_urlsafe", return_value="пароль")
    @patch("projects.services.seal_secret")
    @patch("projects.services.send_registration")
    def test_saves_ciphertexts_before_request_and_reuses_them(
        self, send, seal, password
    ):
        self.config["services"] = {
            "api": {"dockerfile": "Dockerfile", "port": 8000, "routes": ["/api"]},
            "bot": {"dockerfile": "bot/Dockerfile", "database_access": True},
        }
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
        service = {"dockerfile": "Dockerfile"}
        for changes in (
            {"config": {**self.config, "services": {"invalid_name": service}}},
            {
                "config": {
                    **self.config,
                    "services": {"bot": {**service, "routes": ["/"]}},
                }
            },
            {
                "config": {
                    **self.config,
                    "services": dict.fromkeys(("api", "bot", "web"), service),
                }
            },
            {"config": {"services": {"bot": {**service, "database_access": True}}}},
            {"repo_url": "http://git.example.org/team/app.git"},
            {"repo_url": "https://127.0.0.1/team/app.git"},
            {"repo_url": "https://git.example.org/team/app.git?"},
            {"config": {**self.config, "env": {"DB_USER": "user"}}},
            {"config": {**self.config, "secrets": {"DB_PASSWORD": "plain"}}},
            {"config": {**self.config, "env": {"DATABASE_URL": "override"}}},
            {"config": {**self.config, "secrets": {"DATABASE_URL": "override"}}},
            {"config": {**self.config, "secrets": {"API_TOKEN": False}}},
        ):
            with self.subTest(changes=changes), self.assertRaises(ValidationError):
                register_project(**{**self.fields, **changes})
        seal.assert_not_called()
        send.assert_not_called()
        self.assertFalse(Project.objects.exists())

    @patch("projects.services.seal_secret", return_value=RUNTIME_CIPHERTEXT)
    @patch("projects.services.send_registration", return_value=1)
    def test_external_database_url_without_managed_postgresql(self, send, seal):
        url = "postgresql://db.example.org/app"
        self.config["postgresql"]["enabled"] = False
        self.config["secrets"] = {"DATABASE_URL": url}
        project = register_project(**self.fields)
        seal.assert_called_once_with(project.pk, "runtime-secrets", url)
        self.assertEqual(
            project.config["secrets"], {"DATABASE_URL": RUNTIME_CIPHERTEXT}
        )
        self.assertFalse(project.postgresql_encrypted_password)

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
