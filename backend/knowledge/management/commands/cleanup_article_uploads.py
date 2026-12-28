import logging
from datetime import timedelta

from botocore.exceptions import BotoCoreError, ClientError
from django.conf import settings
from django.core.management.base import BaseCommand, CommandError
from django.utils import timezone

from knowledge.article_services import delete_abandoned_upload_session
from knowledge.models import ArticleImageUploadSession
from knowledge.storage import get_knowledge_storage

logger = logging.getLogger(__name__)


class Command(BaseCommand):
    help = "Удаляет истёкшие upload sessions статей и их изображения."

    def handle(self, *args, **options):
        cutoff = timezone.now() - timedelta(
            seconds=settings.KNOWLEDGE_ARTICLE_UPLOAD_TTL_SECONDS
        )
        sessions = ArticleImageUploadSession.objects.filter(
            article__isnull=True,
            created_at__lt=cutoff,
        )
        deleted = 0
        failed = 0

        try:
            storage = get_knowledge_storage()
            for session in sessions.iterator():
                try:
                    deleted += delete_abandoned_upload_session(
                        session=session,
                        cutoff=cutoff,
                        storage=storage,
                    )
                except (OSError, BotoCoreError, ClientError):
                    # Одна недоступная картинка не должна блокировать остальные сессии.
                    failed += 1
                    logger.exception(
                        "article.session_cleanup_failed",
                        extra={"upload_session_id": session.pk},
                    )
        except Exception as error:
            logger.exception("article.cleanup_failed", extra={"deleted": deleted})
            raise CommandError("Не удалось очистить upload sessions статей.") from error

        if deleted or failed:
            logger.info(
                "article.cleanup_finished", extra={"deleted": deleted, "failed": failed}
            )
        if failed:
            raise CommandError(f"Не удалось очистить сессий загрузки: {failed}")
        self.stdout.write(self.style.SUCCESS(f"Удалено upload sessions: {deleted}"))
