from unittest.mock import patch

from django.contrib.auth import get_user_model
from django.db import IntegrityError
from django.test import SimpleTestCase, override_settings
from django.urls import reverse
from rest_framework.test import APITestCase
from rest_framework_simplejwt.tokens import AccessToken

from .engine_api import EngineAPIError, EngineRegistrationError
from .models import Project
from .sealing import SecretEncryptionError
from .test_registration import POSTGRESQL_CIPHERTEXT, RUNTIME_CIPHERTEXT

PROJECT_FIELDS = {
    "id",
    "name",
    "repo_url",
    "subdomain",
    "domain",
    "registration_status",
    "deletion_status",
    "build_status",
}


@override_settings(PROJECTS_BASE_DOMAIN="пример.рф")
class ProjectAPITests(APITestCase):
    @classmethod
    def setUpTestData(cls):
        users = get_user_model().objects
        cls.owner = users.create_user(email="owner@example.com", name="Владелец")
        cls.other = users.create_user(email="other@example.com", name="Другой владелец")

    def setUp(self):
        self.url = reverse("projects_list")
        self.client.credentials(
            HTTP_AUTHORIZATION=f"Bearer {AccessToken.for_user(self.owner)}"
        )
        self.data = {
            "name": "Демо",
            "repo_url": "https://git.example.org/team/demo.git",
            "subdomain": "ПриМер",
            "config": {"services": {"frontend": {"dockerfile": "web/Dockerfile"}}},
        }

    def create_project(self, **changes):
        return Project.objects.create(**{"owner": self.owner, **self.data, **changes})

    def post(self, **changes):
        return self.client.post(self.url, {**self.data, **changes}, format="json")

    def test_requires_existing_jwt_authentication(self):
        self.client.credentials()
        self.assertEqual(self.client.get(self.url).status_code, 401)
        self.assertEqual(self.post().status_code, 401)
        self.client.credentials(HTTP_AUTHORIZATION="Bearer broken")
        self.assertEqual(self.client.get(self.url).status_code, 401)

    @patch("projects.serializers.get_project_state")
    def test_list_contains_only_the_current_users_project(self, get_state):
        self.create_project(owner=self.other, subdomain="other")
        self.assertEqual(self.client.get(self.url).json(), [])
        get_state.assert_not_called()
        project = self.create_project()
        get_state.return_value = {"build_status": "succeeded"}
        response = self.client.get(self.url)
        self.assertEqual(
            response.json(),
            [
                {
                    "id": str(project.pk),
                    "name": "Демо",
                    "repo_url": self.data["repo_url"],
                    "subdomain": "пример",
                    "domain": "xn--e1afmkfd.xn--e1afmkfd.xn--p1ai",
                    "registration_status": "pending",
                    "deletion_status": "active",
                    "build_status": "succeeded",
                }
            ],
        )
        get_state.assert_called_once_with(project.pk)

    @override_settings(PROJECTS_BASE_DOMAIN="")
    @patch(
        "projects.serializers.get_project_state", side_effect=EngineAPIError("Таймаут")
    )
    def test_list_is_available_without_engine_or_a_configured_domain(self, get_state):
        project = self.create_project()
        response = self.client.get(self.url)
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()[0]["id"], str(project.pk))
        self.assertIsNone(response.json()[0]["domain"])
        self.assertIsNone(response.json()[0]["build_status"])
        get_state.assert_called_once_with(project.pk)

    @patch(
        "projects.serializers.get_project_state",
        return_value={"build_status": "pending"},
    )
    @patch("projects.services.send_registration", return_value=1)
    @patch(
        "projects.services.seal_secret",
        side_effect=[RUNTIME_CIPHERTEXT, POSTGRESQL_CIPHERTEXT],
    )
    def test_post_uses_registration_service_and_keeps_secrets_out_of_response(
        self, seal, send, get_state
    ):
        response = self.post(
            owner=self.other.pk,
            enabled=False,
            config={
                **self.data["config"],
                "postgresql": {"enabled": True},
                "env": {"APP_MODE": "demo"},
                "secrets": {"API_TOKEN": "open-value"},
            },
        )
        self.assertEqual(response.status_code, 201)
        project = Project.objects.get()
        self.assertEqual(project.owner, self.owner)
        self.assertTrue(project.enabled)
        self.assertEqual(project.subdomain, "xn--e1afmkfd")
        self.assertEqual(project.config["secrets"], {"API_TOKEN": RUNTIME_CIPHERTEXT})
        self.assertEqual(project.postgresql_encrypted_password, POSTGRESQL_CIPHERTEXT)
        self.assertEqual(set(response.json()), PROJECT_FIELDS)
        self.assertEqual(response.json()["id"], str(project.pk))
        self.assertEqual(response.json()["registration_status"], "registered")
        self.assertEqual(response.json()["deletion_status"], "active")
        self.assertEqual(response.json()["build_status"], "pending")
        self.assertEqual(
            seal.call_args_list[0].args, (project.pk, "runtime-secrets", "open-value")
        )
        send.assert_called_once()
        get_state.assert_called_once_with(project.pk)

    @patch("projects.services.send_registration")
    def test_post_returns_validation_errors_from_the_existing_service(self, send):
        for field, value in (
            ("name", 42),
            ("repo_url", "http://git.example.org/team/demo.git"),
            ("subdomain", "bad.example.org"),
            ("config", {"services": {"frontend": {"dockerfile": "../Dockerfile"}}}),
            (
                "config",
                {
                    "services": {
                        "frontend": {"dockerfile": "Dockerfile", "port": "8080"}
                    }
                },
            ),
        ):
            with self.subTest(field=field, value=value):
                response = self.post(**{field: value})
                self.assertEqual(response.status_code, 400)
                self.assertIn(field, response.json())
        send.assert_not_called()
        self.assertFalse(Project.objects.exists())

    @patch("projects.services.send_registration")
    def test_post_detects_normalized_subdomain_conflict_and_project_limit(self, send):
        self.create_project(owner=self.other)
        response = self.post(subdomain="XN--E1AFMKFD")
        self.assertEqual(response.status_code, 409)
        self.assertEqual(response.json()["code"], "subdomain_conflict")
        self.create_project(subdomain="my-project")
        response = self.post(subdomain="new-project")
        self.assertEqual(response.status_code, 409)
        self.assertEqual(response.json()["code"], "project_limit")
        send.assert_not_called()

    @patch("projects.views.register_project")
    def test_post_maps_concurrent_database_conflicts(self, register):
        for owner, subdomain, code in (
            (self.other, "ПриМер", "subdomain_conflict"),
            (self.owner, "my-project", "project_limit"),
        ):

            def commit_competing_project(**kwargs):
                self.create_project(owner=owner, subdomain=subdomain)
                raise IntegrityError

            with self.subTest(code=code):
                register.side_effect = commit_competing_project
                response = self.post()
                self.assertEqual(response.status_code, 409)
                self.assertEqual(response.json()["code"], code)

    @patch(
        "projects.serializers.get_project_state",
        return_value={"build_status": "pending"},
    )
    @patch("projects.services.send_registration", return_value=1)
    @patch("projects.services.get_project_deletion")
    def test_list_refreshes_deletion_and_allows_another_project_after_cleanup(
        self, deletion, send, get_state
    ):
        project = self.create_project(
            registration_status="registered", deletion_status="deleting"
        )
        deletion.side_effect = EngineAPIError("Таймаут")
        response = self.client.get(self.url)
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()[0]["deletion_status"], "deleting")
        self.assertEqual(response.json()[0]["registration_status"], "registered")
        self.assertIsNone(response.json()[0]["build_status"])
        self.assertEqual(
            self.post(subdomain="new-project").json()["code"], "project_limit"
        )
        send.assert_not_called()
        get_state.assert_not_called()

        deletion.side_effect = None
        deletion.return_value = "deleted"
        self.assertEqual(
            self.client.get(self.url).json()[0]["deletion_status"], "deleted"
        )
        project.refresh_from_db()
        self.assertEqual(project.deletion_status, "deleted")
        latest = self.client.get(self.url)
        self.assertEqual(latest.json()[0]["id"], str(project.pk))
        self.assertEqual(deletion.call_count, 2)

        response = self.post(subdomain="new-project")
        self.assertEqual(response.status_code, 201)
        self.assertEqual(self.client.get(self.url).json(), [response.json()])
        self.assertEqual(Project.objects.filter(owner=self.owner).count(), 2)

    @patch(
        "projects.serializers.get_project_state", side_effect=EngineAPIError("Таймаут")
    )
    @patch(
        "projects.services.send_registration",
        side_effect=EngineRegistrationError("Таймаут"),
    )
    def test_post_returns_saved_project_when_engine_does_not_confirm_registration(
        self, send, get_state
    ):
        response = self.post()
        self.assertEqual(response.status_code, 503)
        data = response.json()
        self.assertEqual(data["code"], "engine_registration_failed")
        project = Project.objects.get()
        self.assertEqual(data["project"]["id"], str(project.pk))
        self.assertEqual(data["project"]["registration_status"], "failed")
        self.assertIsNone(data["project"]["build_status"])
        self.assertEqual(set(data["project"]), PROJECT_FIELDS)
        get_state.assert_not_called()
        self.assertEqual(self.client.get(self.url).json(), [data["project"]])
        self.assertEqual(self.post(subdomain="another").json()["code"], "project_limit")
        send.assert_called_once()

    @patch("projects.services.seal_secret", side_effect=SecretEncryptionError("Сбой"))
    def test_post_reports_encryption_failure_without_saving_a_project(self, seal):
        response = self.post(
            config={**self.data["config"], "secrets": {"TOKEN": "open-value"}}
        )
        self.assertEqual(response.status_code, 503)
        self.assertEqual(response.json()["code"], "encryption_unavailable")
        self.assertIsNone(response.json()["project"])
        self.assertFalse(Project.objects.exists())


class ProjectSchemaTests(SimpleTestCase):
    def test_schema_documents_the_write_input_and_safe_project_output(self):
        schema = self.client.get(reverse("schema"), {"format": "json"}).json()
        operations = schema["paths"]["/api/projects/"]
        self.assertEqual(set(operations), {"get", "post"})
        post = operations["post"]
        self.assertEqual(
            set(post["responses"]), {"201", "400", "401", "409", "415", "503"}
        )
        self.assertEqual(post["security"], [{"jwtAuth": []}])
        self.assertEqual(operations["get"]["security"], [{"jwtAuth": []}])

        components = schema["components"]["schemas"]
        write = components["ProjectCreateRequest"]
        self.assertEqual(
            set(write["required"]), {"name", "repo_url", "subdomain", "config"}
        )
        config = write["properties"]["config"]
        self.assertTrue(config["writeOnly"])
        self.assertEqual(config["required"], ["services"])
        self.assertEqual(
            set(config["properties"]["services"]["properties"]), {"frontend", "backend"}
        )
        self.assertEqual(
            config["properties"]["secrets"]["additionalProperties"], {"type": "string"}
        )
        self.assertEqual(set(components["Project"]["properties"]), PROJECT_FIELDS)
        self.assertEqual(
            components["DeletionStatusEnum"]["enum"], ["active", "deleting", "deleted"]
        )
