import logging

from django.contrib import admin, messages
from django.core import signing
from django.core.exceptions import PermissionDenied, ValidationError
from django.db.models import JSONField
from django.http import Http404
from django.shortcuts import redirect
from django.template.response import TemplateResponse
from django.urls import path, reverse
from django.utils.decorators import method_decorator
from django.views.decorators.http import require_http_methods, require_POST

from .engine_api import (
    EngineAPIError,
    EngineNotFound,
    EngineRegistrationError,
    get_project_deletion,
    get_project_state,
)
from .models import DeploymentApproval, Project
from .sealing import SecretEncryptionError
from .services import (
    finalize_project_deletion,
    refresh_project_deletion,
    request_project_deletion,
    retry_registration,
)
from .validators import ProjectJSONDecoder, is_sealed_secret

logger = logging.getLogger(__name__)

BUILD_LABELS = {
    None: "Нет сборки для текущей ревизии",
    "pending": "В очереди",
    "running": "Выполняется",
    "succeeded": "Успешна",
    "failed": "Завершилась ошибкой",
    "superseded": "Устарела",
}
APPROVAL_SALT = "projects.deployment-approval"


def approval_state(project_id, state):
    return [
        str(project_id),
        state["source_sha"],
        state["config_revision"],
        state["observed_revision"],
    ]


def can_approve(project, state):
    return (
        project.deletion_status == Project.DeletionStatus.ACTIVE
        and project.enabled
        and state["enabled"]
        and state["build_status"] == "succeeded"
        and (
            not project.postgresql_enabled
            or is_sealed_secret(project.postgresql_encrypted_password)
        )
    )


@admin.register(Project)
class ProjectAdmin(admin.ModelAdmin):
    formfield_overrides = {JSONField: {"decoder": ProjectJSONDecoder}}
    change_form_template = "admin/projects/project/change_form.html"
    list_display = (
        "name",
        "subdomain",
        "owner",
        "registration_status",
        "deletion_status",
        "enabled",
    )
    list_filter = ("registration_status", "deletion_status", "enabled")
    search_fields = ("name", "subdomain", "owner__email")
    readonly_fields = (
        "id",
        "registration_status",
        "deletion_status",
        "config_revision",
        "created_at",
        "updated_at",
    )
    raw_id_fields = ("owner",)
    ordering = ("-created_at",)
    actions = ("retry_engine_registration", "delete_project_infrastructure")

    def get_urls(self):
        return [
            path(
                "<uuid:project_id>/approve-deployment/",
                self.admin_site.admin_view(self.approve_deployment),
                name="projects_project_approve_deployment",
            ),
            path(
                "<uuid:project_id>/delete-infrastructure/",
                self.admin_site.admin_view(self.confirm_infrastructure_deletion),
                name="projects_project_delete_infrastructure",
            ),
            path(
                "<uuid:project_id>/refresh-deletion/",
                self.admin_site.admin_view(self.refresh_deletion),
                name="projects_project_refresh_deletion",
            ),
            path(
                "<uuid:project_id>/purge/",
                self.admin_site.admin_view(self.purge_project),
                name="projects_project_purge",
            ),
            *super().get_urls(),
        ]

    def _deployment_context(self, project, can_change):
        try:
            state = get_project_state(project.pk)
        except EngineNotFound:
            return {
                "show_deployment": True,
                "deployment_state": None,
                "state_missing": True,
            }
        except EngineAPIError:
            logger.warning(
                "project.state_unavailable", extra={"project_id": project.pk}
            )
            return {"show_deployment": True, "deployment_state": None}

        approved = DeploymentApproval.objects.filter(
            project=project,
            source_sha=state["source_sha"],
            config_revision=state["config_revision"],
        ).exists()
        context = {
            "show_deployment": True,
            "deployment_state": state,
            "build_label": BUILD_LABELS[state["build_status"]],
            "deployment_approved": approved,
        }
        if can_change and not approved and can_approve(project, state):
            context["approval_token"] = signing.dumps(
                approval_state(project.pk, state), salt=APPROVAL_SALT
            )
        return context

    def _purge_available(self, project, context):
        if project.deletion_status == Project.DeletionStatus.DELETED:
            return True
        if project.deletion_status == Project.DeletionStatus.ACTIVE:
            state = context.get("deployment_state")
            if not context.get("state_missing") and (not state or state["enabled"]):
                return False
        try:
            return get_project_deletion(project.pk) == Project.DeletionStatus.DELETED
        except EngineAPIError:
            logger.warning(
                "project.deletion_state_unavailable", extra={"project_id": project.pk}
            )
            return False

    def render_change_form(
        self, request, context, add=False, change=False, form_url="", obj=None
    ):
        if obj is not None:
            can_change = self.has_change_permission(request, obj)
            can_delete = self.has_infrastructure_delete_permission(request, obj)
            if obj.deletion_status == Project.DeletionStatus.ACTIVE:
                context.update(self._deployment_context(obj, can_change))
            if can_delete and self._purge_available(obj, context):
                context["can_purge"] = True
                context["show_deployment"] = False
            else:
                context["can_request_deletion"] = can_delete
                context["can_refresh_deletion"] = can_change
        return super().render_change_form(request, context, add, change, form_url, obj)

    @method_decorator(require_POST)
    def approve_deployment(self, request, project_id):
        project = self.get_object(request, str(project_id))
        if project is None:
            raise Http404
        if not self.has_change_permission(request, project):
            raise PermissionDenied

        change_page = f"{self.admin_site.name}:projects_project_change"
        try:
            shown = signing.loads(request.POST.get("revision", ""), salt=APPROVAL_SALT)
            state = get_project_state(project.pk)
        except signing.BadSignature:
            self.message_user(
                request, "Повторно откройте страницу проекта.", messages.ERROR
            )
        except EngineAPIError:
            logger.warning(
                "project.approval_unavailable", extra={"project_id": project.pk}
            )
            self.message_user(
                request, "Состояние проекта в Engine недоступно.", messages.ERROR
            )
        else:
            # Проверяем также номер наблюдения HEAD на случай возврата к прежнему SHA.
            if shown != approval_state(project.pk, state) or not can_approve(
                project, state
            ):
                self.message_user(
                    request,
                    "Показанная ревизия больше недоступна для одобрения.",
                    messages.ERROR,
                )
            else:
                _, created = DeploymentApproval.objects.get_or_create(
                    project=project,
                    source_sha=state["source_sha"],
                    config_revision=state["config_revision"],
                    defaults={"approved_by": request.user},
                )
                if created:
                    logger.info(
                        "project.deployment_approved",
                        extra={"project_id": project.pk, "user_id": request.user.pk},
                    )
                self.message_user(request, "Развёртывание разрешено.", messages.SUCCESS)
        return redirect(change_page, project.pk)

    def get_readonly_fields(self, request, obj=None):
        if obj is None:
            return self.readonly_fields
        fields = (*self.readonly_fields, "repo_url", "subdomain", "config", "enabled")
        if obj.deletion_status != Project.DeletionStatus.ACTIVE:
            return (*fields, "owner", "name")
        return fields

    def has_delete_permission(self, request, obj=None):
        return False

    def has_infrastructure_delete_permission(self, request, obj=None):
        return self.has_view_or_change_permission(
            request, obj
        ) and request.user.has_perm("projects.delete_project")

    @admin.action(
        description="Удалить проект со всей инфраструктурой",
        permissions=["infrastructure_delete"],
    )
    def delete_project_infrastructure(self, request, queryset):
        project_ids = list(queryset.values_list("pk", flat=True)[:2])
        if len(project_ids) != 1:
            self.message_user(
                request, "Выберите один проект для удаления.", messages.ERROR
            )
            return None
        return redirect(
            f"{self.admin_site.name}:projects_project_delete_infrastructure",
            project_ids[0],
        )

    @method_decorator(require_http_methods(("GET", "POST")))
    def confirm_infrastructure_deletion(self, request, project_id):
        project = self.get_object(request, str(project_id))
        if not self.has_infrastructure_delete_permission(request, project):
            raise PermissionDenied
        change_page = f"{self.admin_site.name}:projects_project_change"
        if request.method == "POST":
            if request.POST.get("confirm") != "yes":
                return redirect(request.path)
            return self._deletion_response(request, project, request_project_deletion)
        if project is None:
            raise Http404
        if project.deletion_status == Project.DeletionStatus.DELETED:
            return redirect(change_page, project.pk)
        return TemplateResponse(
            request,
            "admin/projects/project/delete_infrastructure.html",
            {
                **self.admin_site.each_context(request),
                "title": "Удалить проект со всей инфраструктурой",
                "original": project,
                "change_url": reverse(change_page, args=[project.pk]),
            },
        )

    @method_decorator(require_POST)
    def refresh_deletion(self, request, project_id):
        project = self.get_object(request, str(project_id))
        if not self.has_change_permission(request, project):
            raise PermissionDenied
        return self._deletion_response(request, project, refresh_project_deletion)

    @method_decorator(require_POST)
    def purge_project(self, request, project_id):
        project = self.get_object(request, str(project_id))
        if not self.has_infrastructure_delete_permission(request, project):
            raise PermissionDenied
        return self._deletion_response(request, project, finalize_project_deletion)

    def _deletion_response(self, request, project, operation):
        changelist = f"{self.admin_site.name}:projects_project_changelist"
        if project is None:
            # Страница могла остаться открытой после фонового удаления.
            return redirect(changelist)
        try:
            status = operation(project)
        except EngineAPIError as error:
            logger.warning(
                "project.deletion_action_failed", extra={"project_id": project.pk}
            )
            self.message_user(
                request,
                f"Engine не подтвердил удаление. Обновите состояние или повторите запрос. {error}",
                messages.ERROR,
            )
        else:
            if status == Project.DeletionStatus.DELETED:
                self.message_user(request, "Проект удалён.", messages.SUCCESS)
                return redirect(changelist)
            self.message_user(
                request,
                f"Состояние удаления — {project.get_deletion_status_display()}.",
            )
        return redirect(f"{self.admin_site.name}:projects_project_change", project.pk)

    def save_model(self, request, obj, form, change):
        if change:
            obj.save(update_fields=[*form.changed_data, "updated_at"])
        else:
            super().save_model(request, obj, form, change)

    @admin.action(description="Повторить регистрацию в Engine", permissions=["change"])
    def retry_engine_registration(self, request, queryset):
        registered = 0
        for project_id in queryset.values_list("pk", flat=True):
            try:
                retry_registration(project_id)
            except (EngineRegistrationError, SecretEncryptionError) as error:
                self.message_user(request, f"{project_id} — {error}", messages.ERROR)
            except ValidationError:
                self.message_user(
                    request,
                    f"{project_id} — проверьте настройки проекта.",
                    messages.ERROR,
                )
            except Project.DoesNotExist:
                self.message_user(
                    request,
                    f"{project_id} — проект удаляется, удалён или не найден.",
                    messages.ERROR,
                )
            else:
                registered += 1
        if registered:
            self.message_user(
                request, f"Зарегистрировано в Engine — {registered}.", messages.SUCCESS
            )
