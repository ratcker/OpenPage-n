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
        return refresh_project_deletion(project)
    # Запрос может дойти до Engine, даже если Django не получит ни одного ответа.
    Project.objects.filter(
        pk=project.pk, deletion_status=Project.DeletionStatus.ACTIVE
    ).update(deletion_requested_at=timezone.now())
    try:
        status = delete_project(project.pk)
    except EngineAPIError:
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


def sync_project(project):
    if project.deletion_status == Project.DeletionStatus.ACTIVE:
        try:
            state = get_project_state(project.pk)
        except EngineNotFound:
            # После ручного purge /state исчезает. Нужна квитанция /deletion.
            pass
        except EngineAPIError:
            return
        else:
            project.build_status = state.get("build_status")
            if state.get("enabled") is not False or not project.enabled:
                return
    try:
        refresh_project_deletion(project)
    except EngineAPIError:
        # Недоступность Engine не должна скрывать текущий проект.
        pass


def _save_project_deletion(project, status):
    states = Project.DeletionStatus
    row = Project.objects.filter(pk=project.pk)
    if status in (states.DELETING, states.DELETED):
        # До подтверждения purge проект занимает слот, даже если Engine уже
        # завершил очистку. Сбой между двумя БД оставляет задание для повтора.
        row.filter(deletion_status=states.ACTIVE).update(
            deletion_status=states.DELETING,
            deletion_requested_at=None,
            enabled=False,
            updated_at=timezone.now(),
        )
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
        row.filter(deletion_status__in=(states.DELETING, states.DELETED)).delete()
        project.deletion_status, project.enabled = states.DELETED, False
    return project.deletion_status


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
        # Ранний active может опередить DELETE. Не снимаем и более новый запрос.
        if status == states.ACTIVE:
            pending.filter(
                pk=project.pk,
                deletion_status=states.ACTIVE,
                deletion_requested_at__lte=now - timedelta(seconds=REQUEST_TIMEOUT),
            ).update(deletion_requested_at=None)
