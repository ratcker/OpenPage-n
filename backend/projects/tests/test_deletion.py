import json
from concurrent.futures import ThreadPoolExecutor
from datetime import timedelta
from threading import Barrier
from unittest.mock import call, patch
from uuid import uuid4

from django.contrib.auth import get_user_model
from django.contrib.auth.models import Permission
from django.db import IntegrityError, close_old_connections, connections, transaction
from django.db.models.signals import post_delete
from django.test import (
    Client,
    SimpleTestCase,
    TestCase,
    TransactionTestCase,
    override_settings,
    skipUnlessDBFeature,
)
from django.urls import reverse
from django.utils import timezone

from projects.engine_api import (
    EngineAPIError,
    EngineNotFound,
    delete_project,
    get_project_deletion,
    purge_project,
)
from projects.models import DeploymentApproval, Project
from projects.services import (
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
        response.status = 204
        response.read.return_value = b""
        purge_project(project_id)
        headers = {"Authorization": "Bearer platform-token"}
        self.assertEqual(
            connection.request.call_args_list,
            [
                call("DELETE", path, body=None, headers=headers),
                *[call("GET", f"{path}/deletion", body=None, headers=headers)] * 3,
                call("DELETE", path, body=None, headers=headers),
                call("POST", f"{path}/purge", body=None, headers=headers),
            ],
        )

    @patch("projects.engine_api.HTTPConnection")
    def test_only_204_confirms_purge(self, connection_class):
        response = connection_class.return_value.getresponse.return_value.__enter__.return_value
        response.read.return_value = b'{"status":"deleted"}'
        for code in (200, 202, 401, 404, 409, 500, 503):
            with self.subTest(code=code), self.assertRaises(EngineAPIError):
                response.status = code
                purge_project(uuid4())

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
        self.purge_url = reverse("admin:projects_project_purge", args=[self.project.pk])
        self.change_url = reverse(
            "admin:projects_project_change", args=[self.project.pk]
        )
        self.list_url = reverse("admin:projects_project_changelist")
        self.client.force_login(self.admin)

    @patch("projects.services.delete_project")
    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion", return_value="deleted")
    def test_purge_button_removes_only_completed_project(self, status, purge, delete):
        Project.objects.filter(pk=self.project.pk).update(
            deletion_status="deleted", enabled=False
        )
        replacement = create_project(self.owner, "replacement")
        for project in (self.project, replacement):
            DeploymentApproval.objects.create(
                project=project,
                source_sha="a" * 40,
                config_revision=1,
                approved_by=self.admin,
            )
        client = Client(enforce_csrf_checks=True)
        client.force_login(self.admin)
        page = client.get(self.change_url)
        self.assertContains(page, f'action="{self.purge_url}"')
        self.assertContains(page, "Окончательно удалить данные проекта")
        self.assertNotContains(page, self.confirm_url)
        self.assertEqual(client.get(self.purge_url).status_code, 405)
        self.assertEqual(client.post(self.purge_url).status_code, 403)
        purge.assert_not_called()
        form = {"csrfmiddlewaretoken": client.cookies["csrftoken"].value}
        for _ in range(2):
            self.assertRedirects(client.post(self.purge_url, form), self.list_url)
        status.assert_called_once_with(self.project.pk)
        purge.assert_called_once_with(self.project.pk)
        delete.assert_not_called()
        self.assertEqual(Project.objects.get().pk, replacement.pk)
        self.assertEqual(DeploymentApproval.objects.get().project_id, replacement.pk)

    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion")
    def test_purge_rechecks_engine_and_keeps_project_on_failure(self, status, purge):
        Project.objects.filter(pk=self.project.pk).update(
            deletion_status="deleted", enabled=False
        )
        for result in (
            "active",
            "deleting",
            EngineNotFound("HTTP 404"),
            EngineAPIError("Таймаут"),
        ):
            with self.subTest(result=result):
                status.side_effect = [result]
                response = self.client.post(self.purge_url, follow=True)
                self.assertContains(response, "Engine не подтвердил удаление")
                purge.assert_not_called()
                self.project.refresh_from_db()
        status.side_effect = ["deleted", "deleted"]
        purge.side_effect = [EngineAPIError("HTTP 409"), None]
        self.assertContains(self.client.post(self.purge_url, follow=True), "HTTP 409")
        self.project.refresh_from_db()
        self.assertRedirects(self.client.post(self.purge_url), self.list_url)
        self.assertFalse(Project.objects.exists())

    @patch("projects.admin.get_project_state", side_effect=EngineNotFound("HTTP 404"))
    @patch("projects.admin.get_project_deletion")
    @patch("projects.services.get_project_deletion", return_value="deleted")
    @patch("projects.services.purge_project")
    def test_purge_button_for_stale_platform_state(self, purge, status, check, state):
        check.side_effect = [EngineNotFound("HTTP 404"), "active", "deleted"]
        self.assertNotContains(self.client.get(self.change_url), self.purge_url)
        self.assertNotContains(self.client.get(self.change_url), self.purge_url)
        self.assertContains(self.client.get(self.change_url), self.purge_url)
        Project.objects.filter(pk=self.project.pk).update(
            deletion_status="deleting", enabled=False
        )
        check.side_effect = ["deleting", "deleted"]
        self.assertNotContains(self.client.get(self.change_url), self.purge_url)
        self.assertContains(self.client.get(self.change_url), self.purge_url)
        purge.assert_not_called()
        self.assertRedirects(self.client.post(self.purge_url), self.list_url)
        status.assert_called_once_with(self.project.pk)
        purge.assert_called_once_with(self.project.pk)

    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion")
    @patch("projects.services.delete_project", return_value="deleting")
    def test_admin_requires_confirmation_and_csrf_then_keeps_project_until_engine_finishes(
        self, delete, get_deletion, purge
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
        purge.assert_not_called()
        page = self.client.get(self.change_url)
        self.assertContains(page, "Обновить состояние удаления")
        self.assertContains(page, "Удаляется")

        self.assertEqual(self.client.get(self.refresh_url).status_code, 405)
        get_deletion.return_value = "deleted"
        self.assertRedirects(
            self.client.post(self.refresh_url, {"csrfmiddlewaretoken": token}),
            self.list_url,
        )
        self.assertFalse(Project.objects.filter(pk=self.project.pk).exists())
        purge.assert_called_once_with(self.project.pk)
        get_deletion.assert_called_once_with(self.project.pk)
        self.assertRedirects(self.client.post(self.confirm_url, form), self.list_url)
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
        Project.objects.filter(pk=self.project.pk).update(deletion_status="deleted")
        self.assertNotContains(self.client.get(self.change_url), self.purge_url)
        self.assertEqual(self.client.post(self.purge_url).status_code, 403)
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

    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion")
    @patch("projects.services.delete_project", side_effect=EngineAPIError("Таймаут"))
    def test_failed_delete_requires_confirmation_and_can_be_reconciled_later(
        self, delete, get_deletion, purge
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
        purge.assert_called_once_with(stale.pk)
        self.assertFalse(Project.objects.filter(pk=stale.pk).exists())

    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion", return_value="deleted")
    def test_admin_can_refresh_active_project_after_both_responses_were_lost(
        self, get_deletion, purge
    ):
        self.assertRedirects(self.client.post(self.refresh_url), self.list_url)
        self.assertFalse(Project.objects.filter(pk=self.project.pk).exists())
        purge.assert_called_once_with(self.project.pk)
        get_deletion.assert_called_once_with(self.project.pk)


@override_settings(DJANGO_SCHEDULER_TOKEN="scheduler-token")
class ReconcileDeletionTests(TransactionTestCase):
    def setUp(self):
        self.url = reverse("reconcile-deletions")
        self.owner = get_user_model().objects.create_user(
            email="owner@example.com", name="Владелец"
        )
        self.project = create_project(
            self.owner, deletion_status="deleting", enabled=False
        )

    def reconcile(self):
        return Client().post(
            self.url, headers={"Authorization": "Bearer scheduler-token"}
        )

    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion")
    @patch("projects.services.delete_project", side_effect=EngineAPIError("Таймаут"))
    def test_scheduler_recovers_after_both_responses_are_lost(
        self, delete, deletion, purge
    ):
        project = self.project
        project.deletion_status, project.enabled = "active", True
        project.save()
        deletion.side_effect = [
            EngineAPIError("Недоступно"),
            EngineNotFound("HTTP 404"),
            "deleting",
            "deleted",
        ]
        with self.assertRaises(EngineAPIError):
            request_project_deletion(project)

        self.assertEqual(self.reconcile().status_code, 503)
        project.refresh_from_db()
        self.assertTrue(project.enabled)
        self.assertEqual(project.deletion_status, "active")
        self.assertIsNotNone(project.deletion_requested_at)
        self.assertEqual(self.reconcile().status_code, 200)
        project.refresh_from_db()
        self.assertFalse(project.enabled)
        self.assertEqual(project.deletion_status, "deleting")
        self.assertIsNone(project.deletion_requested_at)
        purge.assert_not_called()

        self.assertEqual(self.reconcile().status_code, 200)
        self.assertFalse(Project.objects.exists())
        self.assertEqual(self.reconcile().status_code, 200)
        delete.assert_called_once_with(project.pk)
        purge.assert_called_once_with(project.pk)

    @patch("projects.services.purge_project")
    @patch("projects.services.get_project_deletion", return_value="active")
    @patch("projects.services.delete_project", side_effect=RuntimeError("Перезапуск"))
    def test_scheduler_checks_interrupted_request_until_engine_confirms_active(
        self, delete, deletion, purge
    ):
        project = self.project
        project.deletion_status, project.enabled = "active", True
        project.save()
        now = timezone.now()
        with patch("projects.services.timezone.now", return_value=now):
            with self.assertRaises(RuntimeError):
                request_project_deletion(project)
            self.assertEqual(self.reconcile().status_code, 200)
        project.refresh_from_db()
        self.assertEqual(project.deletion_requested_at, now)

        with patch(
            "projects.services.timezone.now", return_value=now + timedelta(minutes=1)
        ):
            self.assertEqual(self.reconcile().status_code, 200)
            self.assertEqual(self.reconcile().status_code, 200)
        project.refresh_from_db()
        self.assertIsNone(project.deletion_requested_at)
        self.assertEqual(project.deletion_status, "active")
        self.assertTrue(project.enabled)
        self.assertEqual(deletion.call_count, 2)
        delete.assert_called_once_with(project.pk)
        purge.assert_not_called()

    @patch("projects.services.get_project_deletion")
    @patch("projects.services.purge_project")
    def test_scheduler_auth_and_unconfirmed_cleanup(self, purge, deletion):
        self.assertEqual(self.client.get(self.url).status_code, 405)
        self.assertEqual(self.client.post(self.url).status_code, 401)
        self.assertEqual(
            self.client.post(
                self.url, headers={"Authorization": "Bearer other"}
            ).status_code,
            401,
        )
        deletion.assert_not_called()
        deletion.side_effect = ["deleting", "active", EngineAPIError("HTTP 404")]
        for expected in [200, 200, 503]:
            self.assertEqual(self.reconcile().status_code, expected)
            self.project.refresh_from_db()
            self.assertEqual(self.project.deletion_status, "deleting")
        purge.assert_not_called()

    @patch("projects.services.get_project_deletion", return_value="deleted")
    @patch("projects.services.purge_project")
    def test_retry_after_engine_purge_and_local_rollback(self, purge, deletion):
        other = create_project(self.owner, "previous", deletion_status="deleted")
        for project in (self.project, other):
            DeploymentApproval.objects.create(
                project=project,
                source_sha="a" * 40,
                config_revision=1,
                approved_by=self.owner,
            )

        def fail_delete(**kwargs):
            raise IntegrityError("rollback")

        post_delete.connect(fail_delete, sender=Project)
        try:
            with self.assertRaises(IntegrityError):
                self.reconcile()
        finally:
            post_delete.disconnect(fail_delete, sender=Project)
        purge.assert_called_once_with(self.project.pk)
        self.assertEqual(DeploymentApproval.objects.count(), 2)
        self.assertEqual(Project.objects.count(), 2)
        # После сбоя очередь переходит к следующему проекту со статусом deleted.
        self.assertEqual(self.reconcile().status_code, 200)
        self.assertTrue(Project.objects.filter(pk=self.project.pk).exists())
        self.assertFalse(DeploymentApproval.objects.filter(project=other).exists())
        self.assertTrue(
            DeploymentApproval.objects.filter(project=self.project).exists()
        )
        self.assertEqual(self.reconcile().status_code, 200)
        self.assertEqual(self.reconcile().status_code, 200)
        self.assertEqual(
            purge.call_args_list,
            [call(self.project.pk), call(other.pk), call(self.project.pk)],
        )
        self.assertEqual(deletion.call_count, 3)
        self.assertFalse(Project.objects.exists())
        self.assertFalse(DeploymentApproval.objects.exists())
        self.owner.refresh_from_db()

    @patch("projects.services.get_project_deletion", return_value="deleted")
    @patch(
        "projects.services.purge_project",
        side_effect=[EngineAPIError("lost response"), None],
    )
    def test_purge_timeout_retries_without_user_and_keeps_other_projects(
        self, purge, deletion
    ):
        other = create_project(None, "orphan", deletion_status="deleted")
        Project.objects.filter(pk=self.project.pk).update(
            deletion_status="active", enabled=True
        )
        self.assertEqual(self.reconcile().status_code, 503)
        self.assertTrue(Project.objects.filter(pk=other.pk).exists())
        self.assertEqual(self.reconcile().json(), {"ok": True})
        self.assertEqual(purge.call_args_list, [call(other.pk)] * 2)
        self.assertEqual(Project.objects.get().pk, self.project.pk)


class ProjectDeletionConcurrencyTests(TransactionTestCase):
    @skipUnlessDBFeature("has_select_for_update")
    @patch("projects.services.get_project_deletion", return_value="deleted")
    def test_concurrent_refresh_after_cleanup(self, deletion):
        owner = get_user_model().objects.create_user(
            email="owner@example.com", name="Владелец"
        )
        project = create_project(owner, deletion_status="deleting", enabled=False)
        ready = Barrier(2, timeout=5)

        def refresh(pk):
            close_old_connections()
            try:
                return refresh_project_deletion(Project.objects.get(pk=pk))
            finally:
                connections.close_all()

        with patch(
            "projects.services.purge_project", side_effect=lambda pk: ready.wait()
        ):
            with ThreadPoolExecutor(max_workers=2) as pool:
                self.assertEqual(
                    list(pool.map(refresh, [project.pk] * 2)), ["deleted"] * 2
                )
        self.assertFalse(Project.objects.exists())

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
