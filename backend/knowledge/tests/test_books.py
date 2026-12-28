import uuid
from decimal import Decimal
from unittest.mock import patch

from django.core.files.uploadedfile import SimpleUploadedFile
from django.urls import reverse
from rest_framework import status

from knowledge.models import Book, KnowledgeProfile, StorageCleanupJob, UserLibraryBook
from knowledge.storage import LocalKnowledgeStorage
from knowledge.storage_cleanup import BOOK_DELETED, process_storage_cleanup_batch

from .base import KnowledgeAPITestCase
from .helpers import make_epub, make_pdf


class StubContentStorage:
    def __init__(self, url="https://storage.example.test/book", error=None):
        self.url = url
        self.error = error
        self.calls = []

    def get_presigned_url(self, key, expires_in):
        self.calls.append((key, expires_in))
        if self.error:
            raise self.error
        return self.url


class BookUploadAPITests(KnowledgeAPITestCase):
    def setUp(self):
        super().setUp()
        KnowledgeProfile.objects.create(
            user=self.user,
            display_name="Автор материалов",
        )
        self.authenticate()
        self.url = reverse("knowledge_books")

    def upload_data(self, *, format=Book.Format.EPUB, visibility=None):
        extension = "pdf" if format == Book.Format.PDF else "epub"
        content = make_pdf() if format == Book.Format.PDF else make_epub()
        data = {
            "file": SimpleUploadedFile(
                f"user-file.{extension}",
                content,
                content_type="application/octet-stream",
            ),
            "title": "Загруженная книга",
            "author": "Автор книги",
            "description": "Описание книги",
            "format": format,
            "visibility": visibility or Book.Visibility.PRIVATE,
        }
        if data["visibility"] == Book.Visibility.PUBLIC:
            data.update(
                publication_basis=Book.PublicationBasis.AUTHOR,
                rights_confirmation=True,
            )
        return data

    def test_author_can_upload_epub(self):
        with self.assertLogs("knowledge.views", level="INFO") as logs:
            response = self.client.post(
                self.url,
                self.upload_data(),
                format="multipart",
            )

        self.assertEqual(response.status_code, status.HTTP_201_CREATED)
        book = Book.objects.get()
        self.assertEqual(logs.records[0].msg, "book.uploaded")
        self.assertEqual(logs.records[0].book_id, book.pk)
        self.assertNotIn(book.title, logs.output[0])
        self.assertEqual(book.status, Book.Status.READY)
        self.assertEqual(response.data["id"], str(book.id))
        self.assertNotIn("storage_key", response.data)
        self.assertNotIn("uploaded_by", response.data)
        self.assertTrue(
            UserLibraryBook.objects.filter(user=self.user, book=book).exists()
        )

        storage = LocalKnowledgeStorage()
        self.assertTrue(storage.exists(book.storage_key))
        with storage.open(book.storage_key) as stored_file:
            self.assertEqual(stored_file.read(), make_epub())

    def test_author_can_upload_pdf(self):
        response = self.client.post(
            self.url,
            self.upload_data(
                format=Book.Format.PDF,
                visibility=Book.Visibility.PUBLIC,
            ),
            format="multipart",
        )

        self.assertEqual(response.status_code, status.HTTP_201_CREATED)
        book = Book.objects.get()
        self.assertEqual(book.format, Book.Format.PDF)
        self.assertEqual(book.visibility, Book.Visibility.PUBLIC)
        self.assertEqual(book.storage_key, f"books/{book.id}/original.pdf")
        with LocalKnowledgeStorage().open(book.storage_key) as stored_file:
            self.assertEqual(stored_file.read(), make_pdf())

    def test_user_without_knowledge_profile_gets_forbidden(self):
        self.authenticate(self.other_user)

        response = self.client.post(
            self.url,
            self.upload_data(),
            format="multipart",
        )

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)
        self.assertFalse(Book.objects.exists())
        self.assertFalse(UserLibraryBook.objects.exists())

    def test_unauthenticated_upload_is_rejected(self):
        self.client.credentials()

        response = self.client.post(
            self.url,
            self.upload_data(),
            format="multipart",
        )

        self.assertEqual(response.status_code, status.HTTP_401_UNAUTHORIZED)
        self.assertFalse(Book.objects.exists())

    def test_invalid_format_and_visibility_are_rejected(self):
        invalid_values = (
            {"format": "txt"},
            {"visibility": "shared"},
        )

        for changes in invalid_values:
            with self.subTest(changes=changes):
                data = self.upload_data()
                data.update(changes)
                response = self.client.post(self.url, data, format="multipart")

                self.assertEqual(response.status_code, status.HTTP_400_BAD_REQUEST)

        self.assertFalse(Book.objects.exists())
        self.assertFalse(UserLibraryBook.objects.exists())


class BookCatalogAPITests(KnowledgeAPITestCase):
    def setUp(self):
        super().setUp()
        self.authenticate()
        self.url = reverse("knowledge_books")

    def test_catalog_contains_only_public_books_including_own(self):
        public_book = self.create_model_book()
        own_public_book = self.create_model_book(uploaded_by=self.user)
        private_book = self.create_model_book(
            visibility=Book.Visibility.PRIVATE,
        )

        response = self.client.get(self.url)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        result_ids = {item["id"] for item in response.data["results"]}
        self.assertEqual(
            result_ids,
            {str(public_book.id), str(own_public_book.id)},
        )
        serialized_books = {item["id"]: item for item in response.data["results"]}
        self.assertFalse(serialized_books[str(public_book.id)]["can_edit"])
        self.assertTrue(serialized_books[str(own_public_book.id)]["can_edit"])
        for item in serialized_books.values():
            self.assertNotIn("uploaded_by", item)
            self.assertNotIn("user", item)
            self.assertNotIn("email", item)
        self.assertNotIn(str(private_book.id), result_ids)

    def test_catalog_reuses_storage_for_all_covers_on_a_page(self):
        for index in range(3):
            book = self.create_model_book()
            book.cover_key = f"covers/{index}.jpg"
            book.save(update_fields=["cover_key"])

        storage = StubContentStorage()
        with patch(
            "knowledge.serializers.get_knowledge_storage", return_value=storage
        ) as factory:
            response = self.client.get(self.url)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        factory.assert_called_once_with()
        self.assertEqual(len(storage.calls), 3)

    def test_catalog_is_paginated_and_has_stable_newest_first_order(self):
        for number in range(21):
            self.create_model_book(title=f"Книга {number:02d}")
        expected_ids = [
            str(book_id)
            for book_id in Book.objects.filter(visibility=Book.Visibility.PUBLIC)
            .order_by("-created_at", "-id")
            .values_list("id", flat=True)
        ]

        first_page = self.client.get(self.url)
        second_page = self.client.get(self.url, {"page": 2})

        self.assertEqual(first_page.data["count"], 21)
        self.assertIsNotNone(first_page.data["next"])
        self.assertIsNone(first_page.data["previous"])
        self.assertEqual(
            [item["id"] for item in first_page.data["results"]],
            expected_ids[:20],
        )
        self.assertEqual(
            [item["id"] for item in second_page.data["results"]],
            expected_ids[20:],
        )


class BookDetailAPITests(KnowledgeAPITestCase):
    def setUp(self):
        super().setUp()
        self.authenticate()

    def get_book(self, book):
        return self.client.get(
            reverse("knowledge_book_detail", kwargs={"book_uuid": book.id})
        )

    def test_public_book_is_available_to_another_user(self):
        book = self.create_model_book(uploaded_by=self.other_user)

        response = self.get_book(book)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(response.data["id"], str(book.id))
        self.assertFalse(response.data["can_edit"])
        self.assertFalse(response.data["is_in_library"])
        self.assertNotIn("storage_key", response.data)
        self.assertNotIn("uploaded_by", response.data)
        self.assertNotIn("user", response.data)
        self.assertNotIn("email", response.data)

    def test_owner_can_read_private_book(self):
        book = self.create_model_book(
            uploaded_by=self.user,
            visibility=Book.Visibility.PRIVATE,
        )

        response = self.get_book(book)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertTrue(response.data["can_edit"])

    def test_book_in_library_is_reported(self):
        book = self.create_model_book(uploaded_by=self.other_user)
        UserLibraryBook.objects.create(user=self.user, book=book)

        response = self.get_book(book)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertTrue(response.data["is_in_library"])

    def test_foreign_private_book_returns_forbidden(self):
        book = self.create_model_book(
            uploaded_by=self.other_user,
            visibility=Book.Visibility.PRIVATE,
        )

        response = self.get_book(book)

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)

    def test_unknown_book_returns_not_found(self):
        response = self.client.get(
            reverse(
                "knowledge_book_detail",
                kwargs={"book_uuid": uuid.uuid4()},
            )
        )

        self.assertEqual(response.status_code, status.HTTP_404_NOT_FOUND)


class BookDeleteAPITests(KnowledgeAPITestCase):
    def delete_book(self, book):
        return self.client.delete(
            reverse("knowledge_book_detail", kwargs={"book_uuid": book.id})
        )

    def test_owner_deletes_public_book_and_all_library_entries(self):
        book = self.create_model_book(uploaded_by=self.user)
        book.cover_key = f"books/{book.id}/cover.jpg"
        book.save(update_fields=("cover_key",))
        own_entry = UserLibraryBook.objects.create(
            user=self.user,
            book=book,
            reading_location={"type": "epub", "location": "chapter-3"},
            reading_percentage=Decimal("42.50"),
        )
        other_entry = UserLibraryBook.objects.create(user=self.other_user, book=book)
        untouched = self.create_model_book(uploaded_by=self.other_user)
        untouched_entry = UserLibraryBook.objects.create(user=self.user, book=untouched)
        self.authenticate()

        with patch("knowledge.storage.S3KnowledgeStorage.delete") as storage_delete:
            response = self.delete_book(book)

        self.assertEqual(response.status_code, status.HTTP_204_NO_CONTENT)
        self.assertEqual(response.content, b"")
        self.assertFalse(Book.objects.filter(id=book.id).exists())
        self.assertFalse(
            UserLibraryBook.objects.filter(
                id__in=(own_entry.id, other_entry.id)
            ).exists()
        )
        self.assertTrue(Book.objects.filter(id=untouched.id).exists())
        self.assertTrue(UserLibraryBook.objects.filter(id=untouched_entry.id).exists())
        self.assertCountEqual(
            StorageCleanupJob.objects.values_list("storage_key", flat=True),
            [book.storage_key, book.cover_key],
        )
        self.assertEqual(
            set(StorageCleanupJob.objects.values_list("reason", flat=True)),
            {BOOK_DELETED},
        )
        storage_delete.assert_not_called()

    def test_owner_deletes_private_book_without_empty_cover_job(self):
        book = self.create_model_book(
            uploaded_by=self.user,
            visibility=Book.Visibility.PRIVATE,
        )
        self.authenticate()

        response = self.delete_book(book)

        self.assertEqual(response.status_code, status.HTTP_204_NO_CONTENT)
        self.assertEqual(StorageCleanupJob.objects.count(), 1)
        self.assertEqual(StorageCleanupJob.objects.get().storage_key, book.storage_key)

    def test_anonymous_delete_requires_authentication(self):
        book = self.create_model_book(uploaded_by=self.user)

        response = self.delete_book(book)

        self.assertEqual(response.status_code, status.HTTP_401_UNAUTHORIZED)
        self.assertTrue(Book.objects.filter(id=book.id).exists())

    def test_other_user_cannot_delete_book(self):
        book = self.create_model_book(uploaded_by=self.other_user)
        self.authenticate()

        response = self.delete_book(book)

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)
        self.assertTrue(Book.objects.filter(id=book.id).exists())
        self.assertFalse(StorageCleanupJob.objects.exists())

    def test_unknown_book_returns_not_found(self):
        self.authenticate()

        response = self.client.delete(
            reverse("knowledge_book_detail", kwargs={"book_uuid": uuid.uuid4()})
        )

        self.assertEqual(response.status_code, status.HTTP_404_NOT_FOUND)


class BookContentAPITests(KnowledgeAPITestCase):
    def content_url(self, book):
        return reverse("knowledge_book_content", kwargs={"book_uuid": book.id})

    def get_content(self, book, storage=None):
        storage = storage or StubContentStorage()
        with patch("knowledge.views.get_knowledge_storage", return_value=storage):
            response = self.client.get(self.content_url(book))
        return response, storage

    def test_local_content_url_serves_pdf_and_epub(self):
        storage = LocalKnowledgeStorage()
        for book_format, content in (("pdf", make_pdf()), ("epub", make_epub())):
            with self.subTest(format=book_format):
                book = self.create_model_book(format=book_format)
                storage.save(book.storage_key, content)

                response = self.client.get(self.content_url(book))
                self.assertEqual(response.status_code, status.HTTP_200_OK)
                file = self.client.get(response.data["url"])
                self.assertEqual(file.status_code, status.HTTP_200_OK)
                self.assertEqual(b"".join(file.streaming_content), content)

    def test_private_local_file_requires_signed_url_and_is_cleaned_up(self):
        book = self.create_model_book(
            uploaded_by=self.user, visibility=Book.Visibility.PRIVATE
        )
        LocalKnowledgeStorage().save(book.storage_key, make_epub())
        response = self.client.get(self.content_url(book))
        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)

        self.authenticate()
        response = self.client.get(self.content_url(book))
        self.assertEqual(response.status_code, status.HTTP_200_OK)
        url = response.data["url"]
        self.client.credentials()
        self.assertEqual(self.client.get(url.split("?")[0]).status_code, 403)
        file = self.client.get(url)
        self.assertEqual(file.status_code, status.HTTP_200_OK)
        self.assertEqual(b"".join(file.streaming_content), make_epub())

        self.authenticate()
        response = self.client.delete(
            reverse("knowledge_book_detail", kwargs={"book_uuid": book.id})
        )
        self.assertEqual(response.status_code, status.HTTP_204_NO_CONTENT)
        result = process_storage_cleanup_batch()
        self.assertEqual(result.completed, 1)
        self.assertEqual(self.client.get(url).status_code, status.HTTP_404_NOT_FOUND)

    def test_anonymous_can_get_public_book_content(self):
        book = self.create_model_book()

        response, storage = self.get_content(book)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(response.data["url"], storage.url)
        self.assertEqual(response.data["expires_in"], 300)
        self.assertNotIn("storage_key", response.data)
        self.assertEqual(storage.calls, [(book.storage_key, 300)])
        self.assertFalse(UserLibraryBook.objects.exists())

    def test_authenticated_public_access_adds_book_once(self):
        book = self.create_model_book()
        self.authenticate()

        first_response, _ = self.get_content(book)
        second_response, _ = self.get_content(book)

        self.assertEqual(first_response.status_code, status.HTTP_200_OK)
        self.assertEqual(second_response.status_code, status.HTTP_200_OK)
        self.assertEqual(
            UserLibraryBook.objects.filter(user=self.user, book=book).count(),
            1,
        )

    def test_anonymous_cannot_get_private_book_content(self):
        book = self.create_model_book(visibility=Book.Visibility.PRIVATE)

        response, storage = self.get_content(book)

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)
        self.assertEqual(storage.calls, [])
        self.assertFalse(UserLibraryBook.objects.exists())

    def test_uploader_can_get_private_book_content(self):
        book = self.create_model_book(
            uploaded_by=self.user,
            visibility=Book.Visibility.PRIVATE,
        )
        self.authenticate()

        response, _ = self.get_content(book)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertTrue(
            UserLibraryBook.objects.filter(user=self.user, book=book).exists()
        )

    def test_foreign_user_cannot_get_private_book_content(self):
        book = self.create_model_book(visibility=Book.Visibility.PRIVATE)
        self.authenticate()

        response, storage = self.get_content(book)

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)
        self.assertEqual(storage.calls, [])
        self.assertFalse(
            UserLibraryBook.objects.filter(user=self.user, book=book).exists()
        )

    def test_presign_failure_returns_safe_error_without_library_entry(self):
        book = self.create_model_book()
        self.authenticate()
        storage = StubContentStorage(error=RuntimeError("internal storage details"))

        response, _ = self.get_content(book, storage)

        self.assertEqual(
            response.status_code,
            status.HTTP_500_INTERNAL_SERVER_ERROR,
        )
        self.assertEqual(response.data["detail"], "Не удалось подготовить файл книги.")
        self.assertNotContains(response, "internal storage details", status_code=500)
        self.assertFalse(
            UserLibraryBook.objects.filter(user=self.user, book=book).exists()
        )
