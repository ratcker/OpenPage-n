import uuid
from pathlib import Path
from tempfile import TemporaryDirectory

from django.test import override_settings
from rest_framework.test import APITestCase
from rest_framework_simplejwt.tokens import RefreshToken

from accounts.models import User
from knowledge.models import Book
from knowledge.storage import book_storage_key


class KnowledgeAPITestCase(APITestCase):
    @classmethod
    def setUpTestData(cls):
        cls.user = User.objects.create_user(
            email="author@example.com", name="Автор", password="test-password"
        )
        cls.other_user = User.objects.create_user(
            email="other@example.com", name="Другой автор", password="test-password"
        )

    def setUp(self):
        # Django откатывает изменения в БД, а файлы каждого теста изолируем отдельно.
        self.media_root = Path(self.enterContext(TemporaryDirectory()))
        self.enterContext(override_settings(MEDIA_ROOT=self.media_root))

    def authenticate(self, user=None):
        user = user or self.user
        access = RefreshToken.for_user(user).access_token
        self.client.credentials(HTTP_AUTHORIZATION=f"Bearer {access}")

    def create_model_book(
        self,
        *,
        uploaded_by=None,
        visibility=Book.Visibility.PUBLIC,
        format=Book.Format.EPUB,
        title=None,
    ):
        book_id = uuid.uuid4()
        return Book.objects.create(
            id=book_id,
            title=title or f"Книга {book_id}",
            author="Автор",
            description="Описание",
            format=format,
            uploaded_by=uploaded_by or self.other_user,
            visibility=visibility,
            status=Book.Status.READY,
            storage_key=book_storage_key(book_id, format),
        )
