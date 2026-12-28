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
    def setUp(self):
        self.media_directory = TemporaryDirectory()
        self.addCleanup(self.media_directory.cleanup)
        self.media_override = override_settings(
            MEDIA_ROOT=Path(self.media_directory.name)
        )
        self.media_override.enable()
        self.addCleanup(self.media_override.disable)

        self.user = User.objects.create_user(
            email="reader@example.com",
            name="Читатель",
            password="test-password",
        )
        self.other_user = User.objects.create_user(
            email="other@example.com",
            name="Другой читатель",
            password="test-password",
        )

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
