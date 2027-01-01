import json
import uuid
from unittest.mock import patch

from django.test import SimpleTestCase, override_settings

from projects.engine_api import (
    EngineAPIError,
    EngineRegistrationError,
    get_project_state,
    send_registration,
)
from projects.models import Project


@override_settings(
    ENGINE_API_URL="http://engine:4444/", ENGINE_PLATFORM_TOKEN="platform-token"
)
class EngineClientTests(SimpleTestCase):
    def setUp(self):
        self.project = Project(
            id=uuid.UUID("0812951a-c377-4045-8c09-83595bd5222d"),
            repo_url="https://git.example.org/team/app.git",
            config={"services": {"api": {"dockerfile": "http/./Dockerfile"}}},
        )
        self.body = json.dumps({"config": self.project.config}).encode()
        self.result = {
            "id": str(self.project.pk),
            "repo_url": self.project.repo_url,
            "config_revision": 1,
            "config": {
                "services": {
                    "api": {
                        "id": "9cbad76ec79404898d6e1f84ed4712f9",
                        "dockerfile": "http/Dockerfile",
                        "context": "http",
                        "port": None,
                        "routes": [],
                        "database_access": False,
                    }
                }
            },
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
        service = self.result["config"]["services"]["api"]
        for body in (
            b"<html>",
            json.dumps({**self.result, "id": str(uuid.uuid4())}).encode(),
            json.dumps({**self.result, "config_revision": True}).encode(),
            json.dumps({**self.result, "config": None}).encode(),
            json.dumps({**self.result, "config": {"services": {}}}).encode(),
            json.dumps(
                {
                    **self.result,
                    "config": {"services": {"api": {**service, "id": "0" * 32}}},
                }
            ).encode(),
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
