import json
from unittest.mock import patch

from django.contrib.auth import get_user_model
from django.test import override_settings
from django.urls import reverse
from rest_framework.test import APITestCase

from projects.models import Project


@override_settings(
    ENGINE_API_URL="http://engine:4444", ENGINE_PLATFORM_TOKEN="test-only"
)
class ProjectBuildTests(APITestCase):
    def setUp(self):
        self.owner = get_user_model().objects.create_user(
            email="build@example.org", name="Dev"
        )
        self.project = Project.objects.create(
            name="Build",
            owner=self.owner,
            subdomain="build",
            repo_url="https://example.org/repo",
            config={"services": {"queue-worker": {"dockerfile": "Dockerfile"}}},
            registration_status="registered",
        )
        self.url = reverse("project_builds", args=[self.project.pk])
        self.client.force_authenticate(self.owner)
        self.body = {
            "observed_revision": 2,
            "config_revision": 3,
            "last_build_id": None,
        }

    @patch("projects.engine_api._request")
    def test_owner_only(self, call):
        self.client.force_authenticate(None)
        self.assertEqual(self.client.get(self.url).status_code, 401)
        self.client.force_authenticate(
            get_user_model().objects.create_user(
                email="other@example.org", name="Other"
            )
        )
        self.assertEqual(self.client.get(self.url).status_code, 404)
        self.assertEqual(
            self.client.post(self.url, self.body, format="json").status_code, 404
        )
        self.client.force_authenticate(self.owner)
        Project.objects.filter(pk=self.project.pk).update(deletion_status="deleting")
        self.assertEqual(
            self.client.post(self.url, self.body, format="json").status_code, 404
        )
        call.assert_not_called()

    @patch("projects.engine_api._request")
    def test_build_event_identifies_project_without_engine_response(self, call):
        call.return_value = (
            202,
            {"id": str(self.project.pk), "detail": "private-response"},
        )
        with self.assertLogs("projects.views", level="INFO") as logs:
            response = self.client.post(self.url, self.body, format="json")
        self.assertEqual(response.status_code, 202)
        (event,) = logs.records
        self.assertEqual(event.msg, "project.build_queued")
        self.assertEqual(event.project_id, self.project.pk)
        self.assertNotIn("private-response", logs.output[0])

    @patch("projects.engine_api._request")
    def test_history_preserves_service_failure(self, call):
        build = {
            "status": "failed",
            "failed_service": "queue-worker",
            "diagnostics": {
                "queue-worker": [{"stage": "build", "reason": "Failed", "exit_code": 1}]
            },
        }
        call.return_value = (
            200,
            {"id": str(self.project.pk), "builds": [build], **self.body},
        )
        response = self.client.get(self.url)
        self.assertEqual(response.status_code, 200)
        self.assertEqual(response.json()["builds"], [build])

    @patch("projects.engine_api._request")
    def test_history_and_revision_check(self, call):
        call.return_value = (
            200,
            {"id": str(self.project.pk), "builds": [], **self.body},
        )
        response = self.client.get(self.url)
        self.assertEqual(response.status_code, 200)
        self.assertIn("no-store", response["Cache-Control"])
        call.return_value = (409, {})
        self.assertEqual(
            self.client.post(self.url, self.body, format="json").status_code, 409
        )
        call.return_value = (202, {"id": str(self.project.pk)})
        self.assertEqual(
            self.client.post(
                self.url, {**self.body, "config": {"ignored": True}}, format="json"
            ).status_code,
            202,
        )
        self.assertEqual(json.loads(call.call_args.args[3]), self.body)
        self.assertEqual(self.client.post(self.url, {}, format="json").status_code, 400)
