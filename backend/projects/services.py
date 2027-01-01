import logging
import secrets
from datetime import timedelta

from django.core.exceptions import ValidationError
from django.db import transaction
from django.db.models import Q
from django.utils import timezone
from django.views.decorators.debug import sensitive_variables

from .engine_api import (
    REQUEST_TIMEOUT,
    EngineAPIError,
    EngineNotFound,
    EngineRegistrationError,
    delete_project,
    get_project_deletion,
    get_project_state,
    project_hostname,
    purge_project,
    registration_body,
    send_registration,
)
from .models import Project
from .sealing import SecretEncryptionError, seal_secret
from .validators import is_sealed_secret, validate_config

logger = logging.getLogger(__name__)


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
        logger.exception("project.retry_failed", extra={"project_id": project_id})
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
    log_fields = {
        "project_id": project.pk,
        "service_names": sorted(project.config["services"]),
    }
    try:
        revision = send_registration(project, body)
    except EngineRegistrationError as error:
        mark_registration_failed(project.pk)
        logger.exception("project.registration_failed", extra=log_fields)
        error.project_id = project.pk
        raise
    project.registration_status = Project.RegistrationStatus.REGISTERED
    project.config_revision = revision
    project.save(update_fields=["registration_status", "config_revision", "updated_at"])
    logger.info("project.registered", extra=log_fields)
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
        return refresh_project_deletion(project)
    # Запрос может дойти до Engine, даже если Django не получит ни одного ответа.
    Project.objects.filter(
        pk=project.pk, deletion_status=Project.DeletionStatus.ACTIVE
    ).update(deletion_requested_at=timezone.now())
    try:
        status = delete_project(project.pk)
    except EngineAPIError:
        logger.warning("project.deletion_unconfirmed", extra={"project_id": project.pk})
        status = refresh_project_deletion(project)
        if status == Project.DeletionStatus.ACTIVE:
            raise
        return status
    return _save_project_deletion(project, status)


def refresh_project_deletion(project):
    return _save_project_deletion(project, get_project_deletion(project.pk))


def finalize_project_deletion(project):
    status = get_project_deletion(project.pk)
    if status != Project.DeletionStatus.DELETED:
        raise EngineAPIError("Очистка инфраструктуры ещё не завершена.")
    return _save_project_deletion(project, status)


def current_project(owner):
    # Если активного проекта нет, проверяем, завершилась ли очистка старого.
    deleted = Project.DeletionStatus.DELETED
    project = (
        Project.objects.filter(owner=owner)
        .alias(is_deleted=Q(deletion_status=deleted))
        .order_by("is_deleted", "pk")
        .first()
    )
    if project is None:
        return None
    sync_project(project)
    return None if project.deletion_status == deleted else project


def sync_project(project):
    if project.deletion_status == Project.DeletionStatus.ACTIVE:
        try:
            state = get_project_state(project.pk)
        except EngineNotFound:
            # После ручной очистки статус доступен только через /deletion.
            pass
        except EngineAPIError:
            logger.warning(
                "project.state_unavailable", extra={"project_id": project.pk}
            )
            return
        else:
            project.build_status = state.get("build_status")
            if state.get("enabled") is not False or not project.enabled:
                return
    try:
        refresh_project_deletion(project)
    except EngineAPIError:
        # Недоступность Engine не должна скрывать текущий проект.
        logger.warning("project.sync_failed", extra={"project_id": project.pk})


def _save_project_deletion(project, status):
    states = Project.DeletionStatus
    row = Project.objects.filter(pk=project.pk)
    if status in (states.DELETING, states.DELETED):
        # До подтверждения очистки сохраняем запись о проекте. Если связь с Engine
        # прервётся, по этой записи можно будет повторить запрос.
        changed = row.filter(deletion_status=states.ACTIVE).update(
            deletion_status=states.DELETING,
            deletion_requested_at=None,
            enabled=False,
            updated_at=timezone.now(),
        )
        if changed:
            logger.info("project.deleting", extra={"project_id": project.pk})
        project.build_status = None
    try:
        project.refresh_from_db(fields=("deletion_status", "enabled"))
    except Project.DoesNotExist:
        # В том числе если параллельная синхронизация завершилась первой.
        project.deletion_status, project.enabled = states.DELETED, False
        return states.DELETED
    if status == states.DELETED:
        purge_project(project.pk)
        # Django удаляет и DeploymentApproval в той же транзакции.
        deleted, _ = row.filter(
            deletion_status__in=(states.DELETING, states.DELETED)
        ).delete()
        if deleted:
            logger.info("project.deleted", extra={"project_id": project.pk})
        project.deletion_status, project.enabled = states.DELETED, False
    return project.deletion_status


def deployment_decision(project_id, source_sha, config_revision):
    # Оба условия должны совпасть в одной записи одобрения.
    project = Project.objects.filter(
        pk=project_id,
        enabled=True,
        deletion_status=Project.DeletionStatus.ACTIVE,
        deploymentapproval__source_sha=source_sha,
        deploymentapproval__config_revision=config_revision,
    ).first()
    if project is None:
        return {"allowed": False}
    if not project.postgresql_enabled:
        return {"allowed": True}
    if not is_sealed_secret(project.postgresql_encrypted_password):
        logger.warning(
            "project.database_credentials_invalid", extra={"project_id": project_id}
        )
        return {"allowed": False}
    return {
        "allowed": True,
        "postgresql": {
            "host": "postgresql",
            "port": 5432,
            "database": "app",
            "user": "app",
            "encrypted_password": project.postgresql_encrypted_password,
        },
    }


def reconcile_project_deletion():
    # Один проект за проход. Незавершённая очистка или недоступный Engine
    # не должны задерживать остальные проекты в очереди.
    states = Project.DeletionStatus
    pending = Project.objects.filter(
        Q(deletion_status__in=(states.DELETING, states.DELETED))
        | Q(deletion_requested_at__isnull=False)
    )
    project = (
        pending.only("pk", "deletion_status", "enabled")
        .order_by("updated_at", "pk")
        .first()
    )
    if project is not None:
        now = timezone.now()
        pending.filter(pk=project.pk).update(updated_at=now)
        status = refresh_project_deletion(project)
        # Ждём истечения тайм-аута. Ответ active мог опередить обработку DELETE.
        if status == states.ACTIVE:
            pending.filter(
                pk=project.pk,
                deletion_status=states.ACTIVE,
                deletion_requested_at__lte=now - timedelta(seconds=REQUEST_TIMEOUT),
            ).update(deletion_requested_at=None)
