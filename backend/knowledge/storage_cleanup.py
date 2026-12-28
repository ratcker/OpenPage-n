import logging
from contextlib import ExitStack
from dataclasses import asdict, dataclass

from django.conf import settings
from django.db import OperationalError, connection, transaction
from django.db.models import F
from django.utils import timezone

from .models import (
    Article,
    ArticleImage,
    ArticleImageUploadSession,
    Book,
    KnowledgeProfile,
    StorageCleanupJob,
)
from .storage import get_knowledge_storage, is_missing_object

logger = logging.getLogger(__name__)
CRITICAL_CLEANUP_ATTEMPTS = 5

ARTICLE_DELETED = "article_deleted"
ARTICLE_IMAGE_DELETED = "article_image_deleted"
ARTICLE_UPLOAD_SESSION_DELETED = "article_upload_session_deleted"
BOOK_DELETED = "book_deleted"
BOOK_COVER_REPLACED = "book_cover_replaced"
PROFILE_DELETED = "profile_deleted"
PROFILE_AVATAR_REPLACED = "profile_avatar_replaced"
PROFILE_AVATAR_DELETED = "profile_avatar_deleted"
USER_DELETED = "user_deleted"


@dataclass(frozen=True)
class CleanupBatchResult:
    claimed: int
    completed: int
    failed: int


def enqueue_storage_cleanup(storage_key, reason):
    if not storage_key:
        raise ValueError("Storage cleanup requires a storage key.")
    if not reason:
        raise ValueError("Storage cleanup requires a reason.")
    return StorageCleanupJob.objects.create(storage_key=storage_key, reason=reason)


def _storage_keys_for_delete(model, object_ids):
    if model is Article:
        keys = ArticleImage.objects.filter(
            upload_session__article_id__in=object_ids
        ).values_list("storage_key", flat=True)
        return keys, ARTICLE_DELETED
    if model is ArticleImageUploadSession:
        keys = ArticleImage.objects.filter(
            upload_session_id__in=object_ids
        ).values_list("storage_key", flat=True)
        return keys, ARTICLE_UPLOAD_SESSION_DELETED
    if model is ArticleImage:
        keys = ArticleImage.objects.filter(id__in=object_ids).values_list(
            "storage_key", flat=True
        )
        return keys, ARTICLE_IMAGE_DELETED
    if model is Book:
        books = Book.objects.filter(id__in=object_ids).values_list(
            "storage_key", "cover_key"
        )
        keys = (key for book_keys in books for key in book_keys)
        return keys, BOOK_DELETED
    if model is KnowledgeProfile:
        keys = KnowledgeProfile.objects.filter(id__in=object_ids).values_list(
            "avatar", flat=True
        )
        return keys, PROFILE_DELETED
    if model._meta.label_lower == settings.AUTH_USER_MODEL.lower():
        profile_keys = KnowledgeProfile.objects.filter(
            user_id__in=object_ids
        ).values_list("avatar", flat=True)
        article_image_keys = ArticleImage.objects.filter(
            upload_session__user_id__in=object_ids
        ).values_list("storage_key", flat=True)
        return (*profile_keys, *article_image_keys), USER_DELETED
    raise TypeError(f"Unsupported storage-backed model: {model._meta.label}.")


def delete_storage_backed_queryset(queryset):
    model = queryset.model
    with transaction.atomic():
        object_ids = list(queryset.select_for_update().values_list("pk", flat=True))
        if not object_ids:
            return 0, {}

        # После каскадного удаления ключи связанных файлов уже не получить.
        keys, reason = _storage_keys_for_delete(model, object_ids)
        StorageCleanupJob.objects.bulk_create(
            [
                StorageCleanupJob(storage_key=key, reason=reason)
                for key in dict.fromkeys(keys)
                if key
            ]
        )

        return model.objects.filter(pk__in=object_ids).delete()


def _advisory_lock_id(job_id):
    return job_id.int & ((1 << 63) - 1)


def _try_advisory_lock(job_id):
    if connection.vendor != "postgresql":
        return True
    lock_id = _advisory_lock_id(job_id)
    with connection.cursor() as cursor:
        cursor.execute("SELECT pg_try_advisory_lock(%s)", [lock_id])
        return cursor.fetchone()[0]


def _session_lost(session):
    return connection.vendor == "postgresql" and (
        connection.connection is not session or session.closed
    )


def _release_advisory_lock(job_id, session):
    if connection.vendor != "postgresql" or _session_lost(session):
        return
    lock_id = _advisory_lock_id(job_id)
    with connection.cursor() as cursor:
        cursor.execute("SELECT pg_advisory_unlock(%s)", [lock_id])


@transaction.atomic
def _claim_pending_jobs(batch_size, locks):
    # Не даём постоянно падающему заданию занять начало каждого пакета.
    jobs = StorageCleanupJob.objects.filter(completed_at__isnull=True).order_by(
        "attempts", "created_at", "id"
    )
    if connection.features.has_select_for_update:
        jobs = jobs.select_for_update(
            skip_locked=connection.features.has_select_for_update_skip_locked
        )

    # При выходе из транзакции строки освободятся. Блокировки сеанса остаются
    # до конца обработки и снимаются даже при сбое записи результата в БД.
    claimed = []
    # Считаем только захваченные задания. Другой обработчик уже мог освободить
    # строку, но ещё удерживать блокировку сеанса на время удаления файла.
    for job in jobs.iterator(chunk_size=batch_size):
        if _try_advisory_lock(job.id):
            locks.callback(_release_advisory_lock, job.id, connection.connection)
            claimed.append(job)
            if len(claimed) == batch_size:
                break
    return claimed


def _check_session(session):
    # Новое соединение не владеет блокировками предыдущего.
    if _session_lost(session):
        raise OperationalError("Потеряно соединение, удерживавшее задания очистки.")


def _record_failure(job, error):
    attempts = job.attempts + 1
    logger.log(
        logging.CRITICAL if attempts >= CRITICAL_CLEANUP_ATTEMPTS else logging.ERROR,
        "storage.cleanup_failed",
        extra={"job_id": job.pk, "attempts": attempts},
        exc_info=True,
    )
    StorageCleanupJob.objects.filter(pk=job.pk, completed_at__isnull=True).update(
        attempts=F("attempts") + 1,
        last_error=f"{type(error).__name__}: {error}"[:4000],
    )


def process_storage_cleanup_batch(*, batch_size=100, storage=None):
    if batch_size <= 0:
        raise ValueError("Batch size must be positive.")
    if storage is None:
        storage = get_knowledge_storage()

    failed = 0
    with ExitStack() as locks:
        jobs = _claim_pending_jobs(batch_size, locks)
        session = connection.connection
        for job in jobs:
            _check_session(session)
            try:
                storage.delete(job.storage_key)
            except Exception as error:
                _check_session(session)
                # После сбоя между удалением и записью результата файла уже может не быть.
                if not is_missing_object(error):
                    _record_failure(job, error)
                    failed += 1
                    continue
            _check_session(session)
            StorageCleanupJob.objects.filter(
                pk=job.pk, completed_at__isnull=True
            ).update(completed_at=timezone.now(), last_error="")

    result = CleanupBatchResult(
        claimed=len(jobs), completed=len(jobs) - failed, failed=failed
    )
    if jobs:
        logger.info("storage.cleanup_finished", extra=asdict(result))
    return result
