import secrets

from django.core.exceptions import ValidationError
from django.db import transaction
from django.utils import timezone
from django.views.decorators.debug import sensitive_variables

from .engine_api import (
    EngineAPIError,
    EngineRegistrationError,
    delete_project,
    get_project_deletion,
    project_hostname,
    registration_body,
    send_registration,
)
from .models import Project
from .sealing import SecretEncryptionError, seal_secret
from .validators import validate_config


@sensitive_variables("config")
def register_project(*, owner, name, repo_url, subdomain, config, enabled=True):
    project = Project(
        owner=owner, name=name, repo_url=repo_url, subdomain=subdomain, enabled=enabled
    )
    project.full_clean(exclude={"config"})
    validate_config(config, encrypted=False)
    hostname = project_hostname(project.subdomain)
    project.config = dict(config)
    if config.get("secrets"):
        project.config["secrets"] = {
            key: seal_secret(project.pk, "runtime-secrets", value)
            for key, value in config["secrets"].items()
        }
    ensure_postgresql_password(project)
    project.full_clean()
    body = registration_body(project, hostname)

    # Запись должна быть зафиксирована к моменту отправки запроса.
    with transaction.atomic(durable=True):
        project.save(force_insert=True)
    return register_saved_project(project, body)


def retry_registration(project_id):
    try:
        with transaction.atomic(durable=True):
            project = Project.objects.select_for_update().get(
                pk=project_id, deletion_status=Project.DeletionStatus.ACTIVE
            )
            project.full_clean()
            body = registration_body(project, project_hostname(project.subdomain))
            if ensure_postgresql_password(project):
                project.save(
                    update_fields=["postgresql_encrypted_password", "updated_at"]
                )
    except (ValidationError, SecretEncryptionError):
        mark_registration_failed(project_id)
        raise
    return register_saved_project(project, body)


def ensure_postgresql_password(project):
    if project.postgresql_enabled and not project.postgresql_encrypted_password:
        project.postgresql_encrypted_password = seal_secret(
            project.pk, "db-credentials", secrets.token_urlsafe(32)
        )
        return True
    return False


def register_saved_project(project, body):
    try:
        revision = send_registration(project, body)
    except EngineRegistrationError as error:
        mark_registration_failed(project.pk)
        error.project_id = project.pk
        raise
    project.registration_status = Project.RegistrationStatus.REGISTERED
    project.config_revision = revision
    project.save(update_fields=["registration_status", "config_revision", "updated_at"])
    return project


def mark_registration_failed(project_id):
    # Запоздавшая ошибка параллельной попытки не отменяет подтверждённую регистрацию.
    Project.objects.filter(pk=project_id).exclude(
        registration_status=Project.RegistrationStatus.REGISTERED
    ).update(
        registration_status=Project.RegistrationStatus.FAILED, updated_at=timezone.now()
    )


def request_project_deletion(project):
    if project.deletion_status == Project.DeletionStatus.DELETED:
        return project.deletion_status
    try:
        status = delete_project(project.pk)
    except EngineAPIError:
        status = refresh_project_deletion(project)
        if status == Project.DeletionStatus.ACTIVE:
            raise
        return status
    return _save_project_deletion(project, status)


def refresh_project_deletion(project):
    if project.deletion_status == Project.DeletionStatus.DELETED:
        return project.deletion_status
    return _save_project_deletion(project, get_project_deletion(project.pk))


def _save_project_deletion(project, status):
    previous = {
        Project.DeletionStatus.DELETING: (Project.DeletionStatus.ACTIVE,),
        Project.DeletionStatus.DELETED: (
            Project.DeletionStatus.ACTIVE,
            Project.DeletionStatus.DELETING,
        ),
    }.get(status)
    if previous:
        # Запоздавший ответ Engine не должен отменять уже подтверждённое удаление.
        Project.objects.filter(pk=project.pk, deletion_status__in=previous).update(
            deletion_status=status, enabled=False, updated_at=timezone.now()
        )
    project.refresh_from_db(fields=("deletion_status", "enabled"))
    return project.deletion_status
