import json
import uuid
from unittest.mock import patch

from django.contrib.auth import get_user_model
from django.contrib.auth.models import Permission
from django.db import IntegrityError, transaction
from django.test import Client, TestCase, override_settings
from django.urls import reverse

from projects.engine_api import EngineAPIError
from projects.models import DeploymentApproval, Project

from .fixtures import POSTGRESQL_CIPHERTEXT

SHA = "a" * 40
NEW_SHA = "b" * 40


@override_settings(
    DJANGO_SCHEDULER_TOKEN="scheduler-token", ENGINE_PLATFORM_TOKEN="platform-token"
)
class DeploymentTests(TestCase):
    @classmethod
    def setUpTestData(cls):
        cls.approver = get_user_model().objects.create_superuser(
            email="admin@example.com", name="Администратор"
        )
        cls.project = Project.objects.create(
            owner=cls.approver,
            name="Демо",
            repo_url="https://git.example.org/team/demo.git",
            subdomain="demo",
            config={"services": {"frontend": {"dockerfile": "Dockerfile"}}},
        )

    def setUp(self):
        self.url = reverse("authorize-deployment")
        self.change_url = reverse(
            "admin:projects_project_change", args=[self.project.pk]
        )
        self.approval_url = reverse(
            "admin:projects_project_approve_deployment", args=[self.project.pk]
        )
        self.state = {
            "id": str(self.project.pk),
            "enabled": True,
            "source_sha": SHA,
            "observed_revision": 1,
            "config_revision": 1,
            "build_status": "succeeded",
        }

    def authorize(self, token="scheduler-token", **data):
        return self.client.post(
            self.url,
            {
                "project_id": str(self.project.pk),
                "source_sha": SHA,
                "config_revision": 1,
                **data,
            },
            content_type="application/json",
            headers={"Authorization": f"Bearer {token}"},
        )

    def approve(self):
        return DeploymentApproval.objects.create(
            project=self.project,
            source_sha=SHA,
            config_revision=1,
            approved_by=self.approver,
        )

    def test_scheduler_requires_its_own_token_and_valid_input(self):
        self.client.force_login(self.approver)
        self.assertEqual(self.authorize(token="platform-token").status_code, 401)
        self.assertEqual(self.authorize(token="").headers["WWW-Authenticate"], "Bearer")
        self.assertEqual(self.client.get(self.url).status_code, 405)
        with override_settings(DJANGO_SCHEDULER_TOKEN=""):
            self.assertEqual(self.authorize().status_code, 401)
        for invalid in (
            {"project_id": "invalid-uuid"},
            {"source_sha": "bad"},
            {"source_sha": 123},
            {"config_revision": True},
            {"config_revision": 0},
            {"config_revision": 2**63},
            {"observed_revision": 1},
        ):
            with self.subTest(invalid=invalid):
                self.assertEqual(self.authorize(**invalid).status_code, 400)

    def test_scheduler_checks_the_exact_approval_and_project_activity(self):
        self.assertEqual(
            self.authorize(project_id=str(uuid.uuid4())).json(), {"allowed": False}
        )
        self.assertEqual(self.authorize().json(), {"allowed": False})
        self.approve()
        self.assertEqual(self.authorize().json(), {"allowed": True})
        self.assertEqual(self.authorize(source_sha=NEW_SHA).json(), {"allowed": False})
        self.assertEqual(self.authorize(config_revision=2).json(), {"allowed": False})
        self.project.deletion_status = Project.DeletionStatus.DELETING
        self.project.save(update_fields=["deletion_status"])
        self.assertEqual(self.authorize().json(), {"allowed": False})
        self.project.deletion_status = Project.DeletionStatus.ACTIVE
        self.project.enabled = False
        self.project.save(update_fields=["deletion_status", "enabled"])
        self.assertEqual(self.authorize().json(), {"allowed": False})

    def test_authorization_cannot_mix_two_approvals(self):
        self.approve()
        DeploymentApproval.objects.create(
            project=self.project,
            source_sha=NEW_SHA,
            config_revision=2,
            approved_by=self.approver,
        )
        self.assertEqual(self.authorize(source_sha=NEW_SHA).json(), {"allowed": False})

    def test_scheduler_returns_only_sealed_postgresql_credentials(self):
        self.project.config = {
            "services": {
                "api": {"dockerfile": "Dockerfile", "port": 8000},
                "worker": {"dockerfile": "jobs/Dockerfile", "database_access": True},
            },
            "postgresql": {"enabled": True},
        }
        self.project.save(update_fields=["config"])
        self.approve()
        self.assertEqual(self.authorize().json(), {"allowed": False})
        self.project.postgresql_encrypted_password = POSTGRESQL_CIPHERTEXT
        self.project.save(update_fields=["postgresql_encrypted_password"])

        self.client = Client(enforce_csrf_checks=True)
        response = self.authorize()
        self.assertEqual(response.status_code, 200)
        self.assertIn("no-store", response.headers["Cache-Control"])
        self.assertEqual(
            response.json(),
            {
                "allowed": True,
                "postgresql": {
                    "host": "postgresql",
                    "port": 5432,
                    "database": "app",
                    "user": "app",
                    "encrypted_password": POSTGRESQL_CIPHERTEXT,
                },
            },
        )
        self.assertEqual(self.authorize().json(), response.json())

    def test_database_keeps_one_approval_for_each_revision(self):
        self.approve()
        with self.assertRaises(IntegrityError), transaction.atomic():
            self.approve()
        DeploymentApproval.objects.create(
            project=self.project,
            source_sha=SHA,
            config_revision=2,
            approved_by=self.approver,
        )
        self.assertEqual(DeploymentApproval.objects.count(), 2)

    @patch("projects.admin.get_project_state")
    def test_admin_logs_engine_failure_even_when_page_is_available(self, get_state):
        self.client.force_login(self.approver)
        get_state.side_effect = EngineAPIError("Таймаут")
        with self.assertLogs("projects.admin", level="WARNING") as logs:
            response = self.client.get(self.change_url)
        self.assertEqual(response.status_code, 200)
        self.assertEqual(logs.records[0].msg, "project.state_unavailable")
        self.assertEqual(logs.records[0].project_id, self.project.pk)

    @patch("projects.admin.get_project_state")
    def test_admin_shows_and_approves_the_successful_revision(self, get_state):
        self.client.force_login(self.approver)
        get_state.return_value = self.state
        page = self.client.get(self.change_url)
        self.assertContains(page, SHA)
        self.assertContains(page, "Успешна")
        self.assertContains(page, "Разрешить развёртывание")
        revision = page.context["approval_token"]

        for _ in range(2):
            response = self.client.post(self.approval_url, {"revision": revision})
            self.assertRedirects(
                response, self.change_url, fetch_redirect_response=False
            )
        approval = DeploymentApproval.objects.get()
        self.assertEqual(approval.approved_by, self.approver)
        self.assertEqual((approval.source_sha, approval.config_revision), (SHA, 1))
        self.assertIsNotNone(approval.approved_at)
        self.assertNotContains(
            self.client.get(self.change_url), "Разрешить развёртывание"
        )

    @patch("projects.admin.get_project_state")
    def test_admin_rejects_stale_or_unfinished_revision(self, get_state):
        self.client.force_login(self.approver)
        get_state.return_value = self.state
        revision = self.client.get(self.change_url).context["approval_token"]
        for changed in (
            {"source_sha": NEW_SHA, "observed_revision": 2},
            {"observed_revision": 3},
            {"config_revision": 2},
            {"build_status": "failed"},
            {"enabled": False},
        ):
            with self.subTest(changed=changed):
                get_state.return_value = {**self.state, **changed}
                self.client.post(self.approval_url, {"revision": revision})
                self.assertFalse(DeploymentApproval.objects.exists())
        get_state.side_effect = EngineAPIError("Недоступен")
        self.client.post(self.approval_url, {"revision": revision})
        self.assertFalse(DeploymentApproval.objects.exists())
        self.assertContains(
            self.client.get(self.change_url), "Состояние проекта в Engine недоступно"
        )

    @patch("projects.admin.get_project_state")
    def test_admin_requires_permission_csrf_and_signed_revision(self, get_state):
        get_state.return_value = self.state
        staff = get_user_model().objects.create_user(
            email="staff@example.com", name="Сотрудник", is_staff=True
        )
        staff.user_permissions.add(
            Permission.objects.get(
                content_type__app_label="projects", codename="view_project"
            )
        )
        self.client.force_login(staff)
        self.assertNotContains(
            self.client.get(self.change_url), "Разрешить развёртывание"
        )
        self.assertEqual(self.client.post(self.approval_url).status_code, 403)
        self.client = Client(enforce_csrf_checks=True)
        self.client.force_login(self.approver)
        self.assertEqual(self.client.post(self.approval_url).status_code, 403)
        self.assertEqual(self.client.get(self.approval_url).status_code, 405)
        self.client.get(self.change_url)
        csrf = self.client.cookies["csrftoken"].value
        self.client.post(
            self.approval_url,
            {"csrfmiddlewaretoken": csrf, "revision": json.dumps(self.state)},
        )
        self.assertFalse(DeploymentApproval.objects.exists())
