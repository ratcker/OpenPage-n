from django.contrib import admin, messages
from django.core import signing
from django.core.exceptions import PermissionDenied, ValidationError
from django.http import Http404
from django.shortcuts import redirect
from django.urls import path
from django.utils.decorators import method_decorator
from django.views.decorators.http import require_POST

from .engine_api import EngineAPIError, EngineRegistrationError, get_project_state
from .models import DeploymentApproval, Project
from .sealing import SecretEncryptionError
from .services import retry_registration
from .validators import is_sealed_secret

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
        project.enabled
        and state["enabled"]
        and state["build_status"] == "succeeded"
        and (
            not project.postgresql_enabled
            or is_sealed_secret(project.postgresql_encrypted_password)
        )
    )


@admin.register(Project)
class ProjectAdmin(admin.ModelAdmin):
    change_form_template = "admin/projects/project/change_form.html"
    list_display = ("name", "subdomain", "owner", "registration_status", "enabled")
    list_filter = ("registration_status", "enabled")
    search_fields = ("name", "subdomain", "owner__email")
    readonly_fields = (
        "id",
        "registration_status",
        "config_revision",
        "created_at",
        "updated_at",
    )
    raw_id_fields = ("owner",)
    ordering = ("-created_at",)
    actions = ("retry_engine_registration",)

    def get_urls(self):
        return [
            path(
                "<uuid:project_id>/approve-deployment/",
                self.admin_site.admin_view(self.approve_deployment),
                name="projects_project_approve_deployment",
            ),
            *super().get_urls(),
        ]

    def render_change_form(
        self, request, context, add=False, change=False, form_url="", obj=None
    ):
        if obj is not None:
            try:
                state = get_project_state(obj.pk)
            except EngineAPIError:
                state = None
            context["deployment_state"] = state
            if state is not None:
                context["build_label"] = BUILD_LABELS[state["build_status"]]
                criteria = {
                    "project": obj,
                    "source_sha": state["source_sha"],
                    "config_revision": state["config_revision"],
                }
                context["deployment_approved"] = DeploymentApproval.objects.filter(
                    **criteria
                ).exists()
                if (
                    self.has_change_permission(request, obj)
                    and can_approve(obj, state)
                    and not context["deployment_approved"]
                ):
                    context["approval_token"] = signing.dumps(
                        approval_state(obj.pk, state), salt=APPROVAL_SALT
                    )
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
                DeploymentApproval.objects.get_or_create(
                    project=project,
                    source_sha=state["source_sha"],
                    config_revision=state["config_revision"],
                    defaults={"approved_by": request.user},
                )
                self.message_user(request, "Развёртывание разрешено.", messages.SUCCESS)
        return redirect(change_page, project.pk)

    def get_readonly_fields(self, request, obj=None):
        if obj is None:
            return self.readonly_fields
        return (*self.readonly_fields, "repo_url", "subdomain", "config", "enabled")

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
                    request, f"{project_id} — проект удалён.", messages.ERROR
                )
            else:
                registered += 1
        if registered:
            self.message_user(
                request, f"Зарегистрировано в Engine — {registered}.", messages.SUCCESS
            )
