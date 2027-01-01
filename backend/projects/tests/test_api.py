import json
from unittest.mock import call, patch

from django.contrib.auth import get_user_model
from django.db import IntegrityError
from django.test import SimpleTestCase, override_settings
from django.urls import reverse
from rest_framework.test import APITestCase
from rest_framework_simplejwt.tokens import AccessToken

from core.logging import JsonFormatter
from projects.engine_api import EngineAPIError, EngineRegistrationError
from projects.models import Project
from projects.sealing import SecretEncryptionError

from .fixtures import POSTGRESQL_CIPHERTEXT, RUNTIME_CIPHERTEXT

PROJECT_FIELDS = {
    "id",
    "name",
    "repo_url",
    "subdomain",
    "domain",
    "services",
    "postgresql_enabled",
    "registration_status",
    "deletion_status",
    "build_status",
}


@override_settings(
    PROJECTS_BASE_DOMAIN="пример.рф",
    ENGINE_API_URL="http://engine:4444",
    ENGINE_PLATFORM_TOKEN="platform-token",
)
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
        unauthorized = self.client.get(self.url)
        self.assertEqual(unauthorized.status_code, 401)
        self.assertNotIn("X-Projects-Base-Domain", unauthorized.headers)
        self.assertEqual(self.post().status_code, 401)
        self.client.credentials(HTTP_AUTHORIZATION="Bearer broken")
        self.assertEqual(self.client.get(self.url).status_code, 401)

    @override_settings(PROJECTS_BASE_DOMAIN=" Projects.Пример.РФ. ")
    @patch("projects.services.get_project_state", return_value={"build_status": None})
    @patch("projects.services.send_registration", return_value=1)
    def test_domain_preview_matches_registration_and_list(self, send, get_state):
        response = self.client.get(self.url)
        self.assertEqual(response.json(), [])
        self.assertEqual(response["X-Projects-Registration-Available"], "true")
        domain = response["X-Projects-Base-Domain"]
        self.assertEqual(domain, "projects.xn--e1afmkfd.xn--p1ai")
        created = self.post(subdomain="Demo")
        self.assertEqual(created.status_code, 201)
        self.assertEqual(created.json()["domain"], f"demo.{domain}")
        payload = json.loads(send.call_args.args[1])
        self.assertEqual(payload["config"]["hostname"], created.json()["domain"])
        self.assertEqual(self.client.get(self.url).json(), [created.json()])

    @patch("projects.views.register_project")
    def test_registration_not_configured_does_not_consume_project_limit(self, register):
        for field, value in (
            ("PROJECTS_BASE_DOMAIN", ""),
            ("PROJECTS_BASE_DOMAIN", "bad.example/path"),
            ("PROJECTS_BASE_DOMAIN", "127.0.0.1"),
            ("ENGINE_API_URL", ""),
            ("ENGINE_API_URL", "http://engine:bogus"),
            ("ENGINE_PLATFORM_TOKEN", ""),
            ("ENGINE_PLATFORM_TOKEN", "invalid token"),
        ):
            with (
                self.subTest(field=field, value=value),
                override_settings(**{field: value}),
            ):
                response = self.client.get(self.url)
                self.assertEqual(response.json(), [])
                self.assertEqual(response["X-Projects-Registration-Available"], "false")
                self.assertNotIn("X-Projects-Base-Domain", response.headers)
                error = self.post()
                self.assertEqual(error.status_code, 503)
                self.assertEqual(error.json()["code"], "registration_unavailable")
                self.assertIsNone(error.json()["project"])
                self.assertNotIn(field, error.json()["detail"])
        register.assert_not_called()
        self.assertFalse(Project.objects.exists())

    @patch("projects.services.get_project_state")
    def test_current_project_takes_priority_over_previous_deletion(self, get_state):
        self.create_project(subdomain="old", deletion_status="deleted")
        active = self.create_project()
        get_state.return_value = {"build_status": None}
        response = self.client.get(self.url)
        self.assertEqual([p["id"] for p in response.json()], [str(active.pk)])
        get_state.assert_called_once_with(active.pk)

    @patch("projects.services.get_project_state")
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
                    "services": project.services,
                    "postgresql_enabled": False,
                    "registration_status": "pending",
                    "deletion_status": "active",
                    "build_status": "succeeded",
                }
            ],
        )
        get_state.assert_called_once_with(project.pk)

    @override_settings(PROJECTS_BASE_DOMAIN="")
    @patch("projects.services.get_project_state", side_effect=EngineAPIError("Таймаут"))
    def test_list_is_available_without_engine_or_a_configured_domain(self, get_state):
        project = self.create_project()
        response = self.client.get(self.url)
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()[0]["id"], str(project.pk))
        self.assertIsNone(response.json()[0]["domain"])
        self.assertIsNone(response.json()[0]["build_status"])
        get_state.assert_called_once_with(project.pk)

    @patch(
        "projects.services.get_project_state",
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
        services = {
            "api": {
                "dockerfile": "http/Dockerfile",
                "context": ".",
                "port": 8000,
                "routes": ["/api", "/auth"],
            },
            "queue-worker": {"dockerfile": "jobs/Dockerfile", "database_access": True},
        }
        with self.assertLogs("projects.services", level="INFO") as logs:
            response = self.post(
                owner=self.other.pk,
                enabled=False,
                config={
                    "services": services,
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
        body = send.call_args.args[1]
        self.assertEqual(json.loads(body)["config"]["services"], services)
        self.assertNotIn(POSTGRESQL_CIPHERTEXT, body.decode())
        self.assertTrue(response.json()["postgresql_enabled"])
        self.assertEqual(
            response.json()["services"],
            {
                "api": {
                    **services["api"],
                    "database_access": False,
                    "id": project.services["api"]["id"],
                },
                "queue-worker": {
                    **services["queue-worker"],
                    "context": "jobs",
                    "routes": [],
                    "port": None,
                    "id": project.services["queue-worker"]["id"],
                },
            },
        )
        self.assertEqual(self.client.get(self.url).json(), [response.json()])
        (event,) = logs.records
        log = JsonFormatter().format(event)
        self.assertEqual(json.loads(log)["service_names"], ["api", "queue-worker"])
        for value in (
            "open-value",
            "API_TOKEN",
            "APP_MODE",
            RUNTIME_CIPHERTEXT,
            POSTGRESQL_CIPHERTEXT,
        ):
            self.assertNotIn(value, response.content.decode())
            self.assertNotIn(value, log)

    @patch("projects.services.send_registration")
    def test_post_rejects_duplicate_service_keys_before_json_can_overwrite_them(
        self, send
    ):
        duplicate = json.dumps(self.data).replace(
            '"frontend":', '"frontend":{"dockerfile":"Other"},"frontend":'
        )
        for body in (duplicate, "{"):
            response = self.client.post(self.url, body, content_type="application/json")
            self.assertEqual(response.status_code, 400)
            self.assertIn("detail", response.json())
        send.assert_not_called()
        self.assertFalse(Project.objects.exists())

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
        "projects.services.get_project_state",
        return_value={"build_status": "pending"},
    )
    @patch("projects.services.send_registration", return_value=1)
    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion")
    def test_list_refreshes_deletion_and_allows_another_project_after_cleanup(
        self, deletion, purge, send, get_state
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
        purge.side_effect = [EngineAPIError("Таймаут"), None]
        self.assertEqual(
            self.client.get(self.url).json()[0]["deletion_status"], "deleting"
        )
        self.assertEqual(
            self.post(subdomain="new-project").json()["code"], "project_limit"
        )
        self.assertEqual(self.client.get(self.url).json(), [])
        self.assertEqual(self.client.get(self.url).json(), [])
        self.assertFalse(Project.objects.filter(pk=project.pk).exists())
        self.assertEqual(deletion.call_count, 3)
        self.assertEqual(purge.call_args_list, [call(project.pk)] * 2)

        response = self.post()
        self.assertEqual(response.status_code, 201)
        self.assertEqual(self.client.get(self.url).json(), [response.json()])
        self.assertEqual(Project.objects.filter(owner=self.owner).count(), 1)

    @patch("projects.services.get_project_state", side_effect=EngineAPIError("Таймаут"))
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
        self.assertEqual(data["project"]["services"], project.services)
        self.assertIsNone(data["project"]["build_status"])
        self.assertEqual(set(data["project"]), PROJECT_FIELDS)
        get_state.assert_not_called()
        self.assertEqual(self.client.get(self.url).json(), [data["project"]])
        self.assertEqual(self.post(subdomain="another").json()["code"], "project_limit")
        send.assert_called_once()

    @patch("projects.engine_api.HTTPConnection")
    def test_only_confirmed_purged_uuid_reconciles_active_ghost(self, connection):
        project = self.create_project(registration_status="registered")
        response = (
            connection.return_value.getresponse.return_value.__enter__.return_value
        )
        response.status = 404
        self.assertEqual(self.client.get(self.url).json()[0]["id"], str(project.pk))
        project.refresh_from_db()
        self.assertEqual(project.deletion_status, "active")
        self.assertEqual(connection.return_value.request.call_count, 2)

        def respond(method, path, **kwargs):
            response.status = {
                ("GET", "state"): 404,
                ("GET", "deletion"): 200,
                ("POST", "purge"): 204,
            }[(method, path.split("/")[-1])]
            response.read.return_value = json.dumps(
                {"id": str(project.pk), "status": "deleted"}
            ).encode()

        connection.return_value.request.side_effect = respond
        self.assertEqual(self.client.get(self.url).json(), [])
        self.assertFalse(Project.objects.exists())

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
        headers = operations["get"]["responses"]["200"]["headers"]
        self.assertEqual(headers["X-Projects-Base-Domain"]["schema"]["type"], "string")
        self.assertEqual(
            headers["X-Projects-Registration-Available"]["schema"]["type"], "boolean"
        )

        components = schema["components"]["schemas"]
        write = components["ProjectCreateRequest"]
        self.assertEqual(
            set(write["required"]), {"name", "repo_url", "subdomain", "config"}
        )
        config = write["properties"]["config"]
        self.assertTrue(config["writeOnly"])
        self.assertEqual(config["required"], ["services"])
        services = config["properties"]["services"]
        self.assertEqual(services["minProperties"], 1)
        self.assertEqual(services["maxProperties"], 2)
        service = services["additionalProperties"]
        self.assertEqual(service["required"], ["dockerfile"])
        self.assertFalse(service["additionalProperties"])
        self.assertEqual(
            set(service["properties"]),
            {"dockerfile", "context", "port", "routes", "database_access"},
        )
        self.assertTrue(service["properties"]["port"]["nullable"])
        self.assertEqual(service["properties"]["routes"]["maxItems"], 16)
        self.assertEqual(
            config["properties"]["secrets"]["additionalProperties"], {"type": "string"}
        )
        project = components["Project"]["properties"]
        self.assertEqual(set(project), PROJECT_FIELDS)
        self.assertTrue(project["services"]["readOnly"])
        self.assertEqual(
            set(components["ProjectService"]["properties"]),
            set(service["properties"]) | {"id"},
        )
        self.assertEqual(
            components["DeletionStatusEnum"]["enum"], ["active", "deleting", "deleted"]
        )
