import json
from concurrent.futures import ThreadPoolExecutor
from threading import Barrier
from unittest.mock import call, patch
from uuid import uuid4

from django.contrib.auth import get_user_model
from django.contrib.auth.models import Permission
from django.db import IntegrityError, close_old_connections, connections, transaction
from django.test import (
    Client,
    SimpleTestCase,
    TestCase,
    TransactionTestCase,
    override_settings,
    skipUnlessDBFeature,
)
from django.urls import reverse

from .engine_api import EngineAPIError, delete_project, get_project_deletion
from .models import Project
from .services import (
    refresh_project_deletion,
    request_project_deletion,
    retry_registration,
)


def create_project(owner, subdomain="demo", **fields):
    return Project.objects.create(
        owner=owner,
        name="Демо",
        subdomain=subdomain,
        repo_url="https://git.example.org/team/demo.git",
        config={"services": {"frontend": {"dockerfile": "Dockerfile"}}},
        registration_status="registered",
        **fields,
    )


@override_settings(
    ENGINE_API_URL="http://engine:4444", ENGINE_PLATFORM_TOKEN="platform-token"
)
class EngineDeletionTests(SimpleTestCase):
    @patch("projects.engine_api.HTTPConnection")
    def test_platform_token_paths_and_statuses(self, connection_class):
        project_id = uuid4()
        connection = connection_class.return_value
        response = connection.getresponse.return_value.__enter__.return_value
        path = f"/internal/v1/projects/{project_id}"
        response.status = 202
        response.read.return_value = json.dumps(
            {"id": str(project_id), "status": "deleting"}
        ).encode()
        self.assertEqual(delete_project(project_id), "deleting")
        response.status = 200
        for state in ("active", "deleting", "deleted"):
            response.read.return_value = json.dumps(
                {"id": str(project_id), "status": state}
            ).encode()
            self.assertEqual(get_project_deletion(project_id), state)
        self.assertEqual(delete_project(project_id), "deleted")
        headers = {"Authorization": "Bearer platform-token"}
        self.assertEqual(
            connection.request.call_args_list,
            [
                call("DELETE", path, body=None, headers=headers),
                *[call("GET", f"{path}/deletion", body=None, headers=headers)] * 3,
                call("DELETE", path, body=None, headers=headers),
            ],
        )

    @patch("projects.engine_api.HTTPConnection")
    def test_does_not_accept_wrong_project_or_unconfirmed_deletion(
        self, connection_class
    ):
        project_id = uuid4()
        response = connection_class.return_value.getresponse.return_value.__enter__.return_value
        for http_status, status, response_id in (
            (202, "deleted", project_id),
            (200, "deleting", project_id),
            (200, "deleted", uuid4()),
            (404, "deleted", project_id),
        ):
            with (
                self.subTest(http_status=http_status, status=status),
                self.assertRaises(EngineAPIError),
            ):
                response.status = http_status
                response.read.return_value = json.dumps(
                    {"id": str(response_id), "status": status}
                ).encode()
                delete_project(project_id)
        with self.assertRaises(EngineAPIError):
            get_project_deletion(project_id)


class ProjectDeletionTests(TestCase):
    @classmethod
    def setUpTestData(cls):
        users = get_user_model().objects
        cls.admin = users.create_superuser(
            email="admin@example.com", name="Администратор"
        )
        cls.owner = users.create_user(email="owner@example.com", name="Владелец")
        cls.project = create_project(cls.owner)

    def setUp(self):
        self.confirm_url = reverse(
            "admin:projects_project_delete_infrastructure", args=[self.project.pk]
        )
        self.refresh_url = reverse(
            "admin:projects_project_refresh_deletion", args=[self.project.pk]
        )
        self.change_url = reverse(
            "admin:projects_project_change", args=[self.project.pk]
        )
        self.list_url = reverse("admin:projects_project_changelist")
        self.client.force_login(self.admin)

    @patch("projects.services.get_project_deletion")
    @patch("projects.services.delete_project", return_value="deleting")
    def test_admin_requires_confirmation_and_csrf_then_keeps_project_until_engine_finishes(
        self, delete, get_deletion
    ):
        self.client = Client(enforce_csrf_checks=True)
        self.client.force_login(self.admin)
        page = self.client.get(self.confirm_url)
        for text in (
            "необратимо",
            "база данных PostgreSQL",
            "PVC",
            "GitOps-манифесты",
            "GHCR-пакеты",
        ):
            self.assertContains(page, text)
        token = self.client.cookies["csrftoken"].value
        self.assertEqual(
            self.client.post(self.confirm_url, {"confirm": "yes"}).status_code, 403
        )
        self.client.post(self.confirm_url, {"csrfmiddlewaretoken": token})
        delete.assert_not_called()

        form = {"confirm": "yes", "csrfmiddlewaretoken": token}
        for _ in range(2):
            response = self.client.post(self.confirm_url, form)
            self.assertRedirects(
                response, self.change_url, fetch_redirect_response=False
            )
            self.project.refresh_from_db()
            self.assertEqual(self.project.deletion_status, "deleting")
            self.assertEqual(self.project.registration_status, "registered")
            self.assertFalse(self.project.enabled)
        self.assertEqual(delete.call_args_list, [call(self.project.pk)] * 2)
        get_deletion.assert_not_called()
        page = self.client.get(self.change_url)
        self.assertContains(page, "Обновить состояние удаления")
        self.assertContains(page, "Удаляется")

        self.assertEqual(self.client.get(self.refresh_url).status_code, 405)
        get_deletion.return_value = "deleted"
        self.assertEqual(
            self.client.post(
                self.refresh_url, {"csrfmiddlewaretoken": token}
            ).status_code,
            302,
        )
        self.project.refresh_from_db()
        self.assertEqual(self.project.deletion_status, "deleted")
        get_deletion.assert_called_once_with(self.project.pk)
        self.assertEqual(self.client.post(self.confirm_url, form).status_code, 302)
        self.assertEqual(delete.call_count, 2)

    @patch("projects.services.delete_project")
    def test_standard_delete_paths_are_blocked_and_action_opens_confirmation(
        self, delete
    ):
        standard = reverse("admin:projects_project_delete", args=[self.project.pk])
        self.assertEqual(self.client.post(standard, {"post": "yes"}).status_code, 403)
        self.client.post(
            self.list_url,
            {
                "action": "delete_selected",
                "_selected_action": self.project.pk,
                "post": "yes",
            },
        )
        self.assertTrue(Project.objects.filter(pk=self.project.pk).exists())
        response = self.client.post(
            self.list_url,
            {
                "action": "delete_project_infrastructure",
                "_selected_action": self.project.pk,
            },
        )
        self.assertRedirects(response, self.confirm_url, fetch_redirect_response=False)
        delete.assert_not_called()

    @patch("projects.services.delete_project")
    def test_confirm_requires_project_delete_permission(self, delete):
        staff = get_user_model().objects.create_user(
            email="staff@example.com", name="Сотрудник", is_staff=True
        )
        staff.user_permissions.add(
            Permission.objects.get(
                content_type__app_label="projects", codename="change_project"
            )
        )
        self.client.force_login(staff)
        self.assertEqual(
            self.client.post(self.confirm_url, {"confirm": "yes"}).status_code, 403
        )
        delete.assert_not_called()

    def test_admin_user_deletion_is_blocked_until_cleanup(self):
        owner_id = self.owner.pk
        url = reverse("admin:accounts_user_delete", args=[owner_id])
        Project.objects.filter(pk=self.project.pk).update(deletion_status="deleting")
        self.assertEqual(self.client.post(url, {"post": "yes"}).status_code, 200)
        self.assertTrue(get_user_model().objects.filter(pk=owner_id).exists())
        Project.objects.filter(pk=self.project.pk).update(deletion_status="deleted")
        self.assertEqual(self.client.post(url, {"post": "yes"}).status_code, 302)
        self.assertFalse(get_user_model().objects.filter(pk=owner_id).exists())
        self.project.refresh_from_db()
        self.assertIsNone(self.project.owner_id)

    @patch("projects.services.get_project_deletion")
    @patch("projects.services.delete_project", side_effect=EngineAPIError("Таймаут"))
    def test_failed_delete_requires_confirmation_and_can_be_reconciled_later(
        self, delete, get_deletion
    ):
        for status in ("active", EngineAPIError("Недоступно")):
            get_deletion.side_effect = [status]
            with self.assertRaises(EngineAPIError):
                request_project_deletion(self.project)
            self.project.refresh_from_db()
            self.assertEqual(self.project.deletion_status, "active")
            self.assertTrue(self.project.enabled)

        get_deletion.side_effect = None
        get_deletion.return_value = "deleting"
        self.assertEqual(request_project_deletion(self.project), "deleting")
        with self.assertRaises(Project.DoesNotExist):
            retry_registration(self.project.pk)
        stale = Project.objects.get(pk=self.project.pk)
        get_deletion.return_value = "deleted"
        self.assertEqual(refresh_project_deletion(self.project), "deleted")
        get_deletion.return_value = "deleting"
        self.assertEqual(refresh_project_deletion(stale), "deleted")
        self.assertEqual(Project.objects.get(pk=stale.pk).deletion_status, "deleted")

    @patch("projects.services.get_project_deletion", return_value="deleted")
    def test_admin_can_refresh_active_project_after_both_responses_were_lost(
        self, get_deletion
    ):
        self.assertEqual(self.client.post(self.refresh_url).status_code, 302)
        self.project.refresh_from_db()
        self.assertEqual(self.project.deletion_status, "deleted")
        get_deletion.assert_called_once_with(self.project.pk)


class ProjectDeletionConcurrencyTests(TransactionTestCase):
    @skipUnlessDBFeature("has_select_for_update")
    def test_only_one_concurrent_replacement_after_cleanup(self):
        owner = get_user_model().objects.create_user(
            email="owner@example.com", name="Владелец"
        )
        create_project(owner, deletion_status="deleted")
        ready = Barrier(2, timeout=5)

        def create(subdomain):
            close_old_connections()
            try:
                ready.wait()
                with transaction.atomic():
                    create_project(owner, subdomain)
                return True
            except IntegrityError:
                return False
            finally:
                connections.close_all()

        with ThreadPoolExecutor(max_workers=2) as pool:
            self.assertCountEqual(pool.map(create, ("first", "second")), [True, False])
        self.assertEqual(Project.objects.filter(owner=owner).count(), 2)
