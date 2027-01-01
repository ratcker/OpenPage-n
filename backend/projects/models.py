import uuid
from hashlib import sha256
from posixpath import dirname, normpath

from django.conf import settings
from django.core.validators import RegexValidator
from django.db import models
from django.db.models.deletion import SET_NULL, ProtectedError

from .validators import (
    SOURCE_SHA,
    normalize_subdomain,
    validate_config,
    validate_encrypted_password,
    validate_repo_url,
)


class SubdomainField(models.CharField):
    def to_python(self, value):
        value = super().to_python(value)
        return normalize_subdomain(value) if value else value

    def pre_save(self, model_instance, add):
        value = self.to_python(super().pre_save(model_instance, add))
        setattr(model_instance, self.attname, value)
        return value


def protect_project_owner(collector, field, projects, using):
    unfinished = list(projects.exclude(deletion_status=Project.DeletionStatus.DELETED))
    if unfinished:
        raise ProtectedError(
            "У пользователя есть проект с незавершённой очисткой.", unfinished
        )
    SET_NULL(collector, field, projects, using)


class Project(models.Model):
    class RegistrationStatus(models.TextChoices):
        PENDING = "pending", "Ожидает регистрации"
        REGISTERED = "registered", "Зарегистрирован"
        FAILED = "failed", "Ошибка регистрации"

    class DeletionStatus(models.TextChoices):
        ACTIVE = "active", "Активен"
        DELETING = "deleting", "Удаляется"
        DELETED = "deleted", "Удалён"

    id = models.UUIDField(primary_key=True, default=uuid.uuid4, editable=False)
    owner = models.ForeignKey(
        settings.AUTH_USER_MODEL,
        on_delete=protect_project_owner,
        related_name="projects",
        null=True,
        blank=True,
    )
    name = models.CharField(max_length=255)
    repo_url = models.URLField(validators=[validate_repo_url])
    subdomain = SubdomainField(max_length=63, unique=True)
    config = models.JSONField(
        validators=[validate_config],
        help_text=(
            "В services укажите сервисы по техническим именам и пути к Dockerfile. "
            "Дополнительно доступны postgresql, env и secrets (Sealed Secrets). "
            "Hostname формируется из поддомена и базового домена."
        ),
    )
    config_revision = models.PositiveIntegerField(default=1)
    postgresql_encrypted_password = models.TextField(
        blank=True, default="", editable=False, validators=[validate_encrypted_password]
    )
    registration_status = models.CharField(
        max_length=10,
        choices=RegistrationStatus.choices,
        default=RegistrationStatus.PENDING,
    )
    deletion_status = models.CharField(
        "Состояние удаления",
        max_length=8,
        choices=DeletionStatus.choices,
        default=DeletionStatus.ACTIVE,
    )
    deletion_requested_at = models.DateTimeField(null=True, editable=False)
    enabled = models.BooleanField(default=True)
    created_at = models.DateTimeField(auto_now_add=True)
    updated_at = models.DateTimeField(auto_now=True)

    class Meta:
        verbose_name = "проект"
        verbose_name_plural = "проекты"
        constraints = [
            models.UniqueConstraint(
                fields=("owner",),
                condition=~models.Q(deletion_status="deleted"),
                name="projects_project_current_owner_unique",
                violation_error_code="project_limit",
                violation_error_message="У пользователя уже есть проект.",
            ),
            models.CheckConstraint(
                condition=models.Q(
                    deletion_status__in=("active", "deleting", "deleted")
                ),
                name="projects_project_deletion_status_valid",
            ),
            models.CheckConstraint(
                condition=models.Q(deletion_status="deleted")
                | models.Q(owner__isnull=False),
                name="projects_project_current_owner_required",
            ),
            models.CheckConstraint(
                condition=models.Q(config_revision__gte=1),
                name="projects_project_config_revision_positive",
            ),
            models.CheckConstraint(
                condition=models.Q(
                    registration_status__in=("pending", "registered", "failed"),
                ),
                name="projects_project_registration_status_valid",
            ),
            models.CheckConstraint(
                condition=~models.Q(config__has_key="hostname"),
                name="projects_project_config_without_hostname",
            ),
        ]

    def __str__(self):
        return self.name

    @property
    def services(self):
        # Повторяем нормализацию Engine для показа проекта даже при потере
        # ответа регистрации. В публичный ответ попадают только поля сервиса.
        result = {}
        for name, service in self.config["services"].items():
            dockerfile = normpath(service["dockerfile"])
            result[name] = {
                "id": sha256(f"{self.pk}/{name}".encode()).hexdigest()[:32],
                "dockerfile": dockerfile,
                "context": normpath(
                    service.get("context") or dirname(dockerfile) or "."
                ),
                "port": service.get("port"),
                "routes": service.get("routes", []),
                "database_access": service.get("database_access", False),
            }
        return result

    @property
    def postgresql_enabled(self):
        return (self.config.get("postgresql") or {}).get("enabled") is True


class DeploymentApproval(models.Model):
    project = models.ForeignKey(Project, on_delete=models.CASCADE)
    source_sha = models.CharField(
        max_length=64,
        validators=[RegexValidator(SOURCE_SHA, "Укажите полный Git SHA.")],
    )
    config_revision = models.PositiveBigIntegerField()
    approved_by = models.ForeignKey(settings.AUTH_USER_MODEL, on_delete=models.PROTECT)
    approved_at = models.DateTimeField(auto_now_add=True)

    class Meta:
        constraints = [
            models.UniqueConstraint(
                fields=("project", "source_sha", "config_revision"),
                name="projects_deployment_approval_unique",
            ),
            models.CheckConstraint(
                condition=models.Q(config_revision__gte=1),
                name="projects_deployment_approval_revision_positive",
            ),
        ]
