from decimal import Decimal

from django.db import connection
from django.test.utils import CaptureQueriesContext
from django.urls import reverse
from rest_framework import status

from knowledge.models import Book, StorageCleanupJob, UserLibraryBook

from .base import KnowledgeAPITestCase


class BookLibraryMembershipTests(KnowledgeAPITestCase):
    def setUp(self):
        super().setUp()
        self.authenticate()

    def test_catalog_reports_membership_for_each_book(self):
        saved = self.create_model_book(title="Сохранённая")
        unsaved = self.create_model_book(title="Несохранённая")
        UserLibraryBook.objects.create(user=self.user, book=saved)

        response = self.client.get(reverse("knowledge_books"))

        books = {item["id"]: item for item in response.data["results"]}
        self.assertTrue(books[str(saved.id)]["is_in_library"])
        self.assertFalse(books[str(unsaved.id)]["is_in_library"])

    def test_catalog_membership_does_not_add_queries_per_book(self):
        self.create_model_book()
        with CaptureQueriesContext(connection) as one_book_queries:
            self.client.get(reverse("knowledge_books"))

        for _ in range(5):
            self.create_model_book()
        with CaptureQueriesContext(connection) as several_books_queries:
            self.client.get(reverse("knowledge_books"))

        self.assertEqual(len(several_books_queries), len(one_book_queries))


class LibraryAPITests(KnowledgeAPITestCase):
    def setUp(self):
        super().setUp()
        self.authenticate()
        self.list_url = reverse("knowledge_library")

    def test_user_sees_only_allowed_books_from_own_library(self):
        public_book = self.create_model_book()
        own_private_book = self.create_model_book(
            uploaded_by=self.user,
            visibility=Book.Visibility.PRIVATE,
        )
        foreign_private_book = self.create_model_book(
            visibility=Book.Visibility.PRIVATE,
        )
        public_entry = UserLibraryBook.objects.create(
            user=self.user,
            book=public_book,
            reading_location={"chapter": "chapter-3"},
            reading_percentage=Decimal("12.50"),
        )
        UserLibraryBook.objects.create(user=self.user, book=own_private_book)
        UserLibraryBook.objects.create(user=self.user, book=foreign_private_book)
        UserLibraryBook.objects.create(user=self.other_user, book=public_book)

        response = self.client.get(self.list_url)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(response.data["count"], 2)
        result_book_ids = {item["book"]["id"] for item in response.data["results"]}
        self.assertEqual(
            result_book_ids,
            {str(public_book.id), str(own_private_book.id)},
        )
        serialized_entry = next(
            item for item in response.data["results"] if item["id"] == public_entry.id
        )
        self.assertEqual(serialized_entry["reading_location"], {"chapter": "chapter-3"})
        self.assertEqual(serialized_entry["reading_percentage"], "12.50")
        self.assertFalse(serialized_entry["book"]["can_edit"])
        self.assertNotIn("uploaded_by", serialized_entry["book"])
        self.assertNotIn("storage_key", serialized_entry["book"])
        own_private_entry = next(
            item
            for item in response.data["results"]
            if item["book"]["id"] == str(own_private_book.id)
        )
        self.assertTrue(own_private_entry["book"]["can_edit"])

    def test_library_is_paginated_in_newest_added_order(self):
        for number in range(21):
            book = self.create_model_book(title=f"Книга {number:02d}")
            UserLibraryBook.objects.create(user=self.user, book=book)
        expected_ids = [
            entry_id
            for entry_id in UserLibraryBook.objects.filter(user=self.user)
            .order_by("-added_at", "-id")
            .values_list("id", flat=True)
        ]

        first_page = self.client.get(self.list_url)
        second_page = self.client.get(self.list_url, {"page": 2})

        self.assertEqual(first_page.data["count"], 21)
        self.assertEqual(
            [item["id"] for item in first_page.data["results"]],
            expected_ids[:20],
        )
        self.assertEqual(
            [item["id"] for item in second_page.data["results"]],
            expected_ids[20:],
        )

    def test_adding_public_book_is_idempotent(self):
        book = self.create_model_book()
        url = reverse("knowledge_library_add", kwargs={"book_uuid": book.id})

        first_response = self.client.post(url)
        second_response = self.client.post(url)

        self.assertEqual(first_response.status_code, status.HTTP_201_CREATED)
        self.assertEqual(second_response.status_code, status.HTTP_200_OK)
        self.assertEqual(first_response.data["id"], second_response.data["id"])
        self.assertEqual(
            UserLibraryBook.objects.filter(user=self.user, book=book).count(),
            1,
        )

    def test_foreign_private_book_cannot_be_added(self):
        book = self.create_model_book(visibility=Book.Visibility.PRIVATE)
        url = reverse("knowledge_library_add", kwargs={"book_uuid": book.id})

        response = self.client.post(url)

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)
        self.assertFalse(
            UserLibraryBook.objects.filter(user=self.user, book=book).exists()
        )

    def test_removing_book_deletes_only_current_users_entry_and_progress(self):
        book = self.create_model_book()
        storage_key = book.storage_key
        own_entry = UserLibraryBook.objects.create(
            user=self.user,
            book=book,
            reading_location={"type": "epub", "location": "epubcfi(/6/12)"},
            reading_percentage=Decimal("64.25"),
        )
        other_entry = UserLibraryBook.objects.create(
            user=self.other_user,
            book=book,
            reading_location={"type": "epub", "location": "epubcfi(/8/4)"},
            reading_percentage=Decimal("31.50"),
        )
        untouched_book = self.create_model_book()
        untouched_entry = UserLibraryBook.objects.create(
            user=self.user,
            book=untouched_book,
            reading_location={"type": "epub", "location": "epubcfi(/4/2)"},
            reading_percentage=Decimal("12.00"),
        )
        url = reverse("knowledge_library_add", kwargs={"book_uuid": book.id})

        response = self.client.delete(url)

        self.assertEqual(response.status_code, status.HTTP_204_NO_CONTENT)
        self.assertEqual(response.content, b"")
        self.assertFalse(UserLibraryBook.objects.filter(id=own_entry.id).exists())
        self.assertTrue(Book.objects.filter(id=book.id).exists())
        book.refresh_from_db()
        self.assertEqual(book.storage_key, storage_key)
        other_entry.refresh_from_db()
        self.assertEqual(
            other_entry.reading_location,
            {"type": "epub", "location": "epubcfi(/8/4)"},
        )
        self.assertEqual(other_entry.reading_percentage, Decimal("31.50"))
        self.assertTrue(UserLibraryBook.objects.filter(id=untouched_entry.id).exists())
        self.assertFalse(StorageCleanupJob.objects.exists())

        repeated_response = self.client.delete(url)
        self.assertEqual(repeated_response.status_code, status.HTTP_404_NOT_FOUND)

    def test_removing_missing_or_another_users_entry_returns_not_found(self):
        missing_book = self.create_model_book()
        other_book = self.create_model_book()
        other_entry = UserLibraryBook.objects.create(
            user=self.other_user,
            book=other_book,
            reading_location={"type": "epub", "location": "epubcfi(/6/2)"},
            reading_percentage=Decimal("45.00"),
        )

        for book in (missing_book, other_book):
            with self.subTest(book=book.id):
                response = self.client.delete(
                    reverse("knowledge_library_add", kwargs={"book_uuid": book.id})
                )
                self.assertEqual(response.status_code, status.HTTP_404_NOT_FOUND)

        other_entry.refresh_from_db()
        self.assertEqual(other_entry.reading_percentage, Decimal("45.00"))

    def test_anonymous_user_cannot_remove_library_entry(self):
        book = self.create_model_book()
        entry = UserLibraryBook.objects.create(user=self.user, book=book)
        self.client.credentials()

        response = self.client.delete(
            reverse("knowledge_library_add", kwargs={"book_uuid": book.id})
        )

        self.assertEqual(response.status_code, status.HTTP_401_UNAUTHORIZED)
        self.assertTrue(UserLibraryBook.objects.filter(id=entry.id).exists())


class LibraryProgressAPITests(KnowledgeAPITestCase):
    def progress_url(self, book):
        return reverse("knowledge_library_progress", kwargs={"book_uuid": book.id})

    def read_progress_url(self, book):
        return reverse("knowledge_book_progress", kwargs={"book_uuid": book.id})

    def progress_data(self, **changes):
        data = {
            "reading_location": {"type": "epub", "location": "epubcfi(/6/4)"},
            "reading_percentage": 42.15,
        }
        data.update(changes)
        return data

    def test_anonymous_progress_update_is_rejected(self):
        book = self.create_model_book()

        response = self.client.patch(
            self.progress_url(book),
            self.progress_data(),
            format="json",
        )

        self.assertEqual(response.status_code, status.HTTP_401_UNAUTHORIZED)
        self.assertFalse(UserLibraryBook.objects.exists())

    def test_anonymous_progress_read_is_rejected(self):
        book = self.create_model_book()

        response = self.client.get(self.read_progress_url(book))

        self.assertEqual(response.status_code, status.HTTP_401_UNAUTHORIZED)
        self.assertFalse(UserLibraryBook.objects.exists())

    def test_progress_read_without_library_entry_returns_nulls(self):
        book = self.create_model_book()
        self.authenticate()

        response = self.client.get(self.read_progress_url(book))

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(
            response.data,
            {
                "reading_location": None,
                "reading_percentage": None,
                "updated_at": None,
            },
        )
        self.assertFalse(UserLibraryBook.objects.exists())

    def test_progress_read_finds_the_twenty_first_library_book(self):
        self.authenticate()
        for number in range(21):
            book = self.create_model_book(title=f"Книга {number:02d}")
            UserLibraryBook.objects.create(user=self.user, book=book)
        target = UserLibraryBook.objects.order_by("-added_at", "-id")[20]
        target.reading_location = {"type": "epub", "location": "epubcfi(/6/42)"}
        target.reading_percentage = Decimal("68.25")
        target.save(
            update_fields=("reading_location", "reading_percentage", "updated_at")
        )

        second_page = self.client.get(reverse("knowledge_library"), {"page": 2})
        response = self.client.get(self.read_progress_url(target.book))

        self.assertEqual(second_page.status_code, status.HTTP_200_OK)
        self.assertEqual(
            [item["book"]["id"] for item in second_page.data["results"]],
            [str(target.book_id)],
        )
        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(
            response.data["reading_location"],
            {"type": "epub", "location": "epubcfi(/6/42)"},
        )
        self.assertEqual(response.data["reading_percentage"], "68.25")
        self.assertIsNotNone(response.data["updated_at"])
        self.assertEqual(UserLibraryBook.objects.filter(user=self.user).count(), 21)

    def test_public_progress_creates_relation_and_saves_values(self):
        book = self.create_model_book()
        self.authenticate()

        response = self.client.patch(
            self.progress_url(book),
            self.progress_data(),
            format="json",
        )

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        entry = UserLibraryBook.objects.get(user=self.user, book=book)
        self.assertEqual(
            entry.reading_location,
            {"type": "epub", "location": "epubcfi(/6/4)"},
        )
        self.assertEqual(entry.reading_percentage, Decimal("42.15"))
        self.assertEqual(response.data["id"], entry.id)
        self.assertEqual(response.data["reading_percentage"], "42.15")

    def test_zero_and_one_hundred_percent_are_valid(self):
        book = self.create_model_book()
        self.authenticate()

        for percentage in (0, 100):
            with self.subTest(percentage=percentage):
                response = self.client.patch(
                    self.progress_url(book),
                    self.progress_data(reading_percentage=percentage),
                    format="json",
                )
                self.assertEqual(response.status_code, status.HTTP_200_OK)

        entry = UserLibraryBook.objects.get(user=self.user, book=book)
        self.assertEqual(entry.reading_percentage, Decimal("100.00"))

    def test_percentage_outside_range_is_rejected(self):
        book = self.create_model_book()
        self.authenticate()

        for percentage in (-0.01, 100.01):
            with self.subTest(percentage=percentage):
                response = self.client.patch(
                    self.progress_url(book),
                    self.progress_data(reading_percentage=percentage),
                    format="json",
                )
                self.assertEqual(response.status_code, status.HTTP_400_BAD_REQUEST)

        self.assertFalse(UserLibraryBook.objects.exists())

    def test_reading_location_must_be_an_object(self):
        book = self.create_model_book()
        self.authenticate()

        response = self.client.patch(
            self.progress_url(book),
            self.progress_data(reading_location=["chapter-1"]),
            format="json",
        )

        self.assertEqual(response.status_code, status.HTTP_400_BAD_REQUEST)
        self.assertFalse(UserLibraryBook.objects.exists())

    def test_pdf_page_must_be_positive_integer(self):
        book = self.create_model_book(format=Book.Format.PDF)
        self.authenticate()

        for page in (0, -1, 1.5, True):
            with self.subTest(page=page):
                response = self.client.patch(
                    self.progress_url(book),
                    self.progress_data(reading_location={"type": "pdf", "page": page}),
                    format="json",
                )
                self.assertEqual(response.status_code, status.HTTP_400_BAD_REQUEST)

        self.assertFalse(UserLibraryBook.objects.exists())

    def test_location_type_must_match_book_format(self):
        book = self.create_model_book(format=Book.Format.PDF)
        self.authenticate()

        for location_type in ("epub", "text"):
            with self.subTest(location_type=location_type):
                response = self.client.patch(
                    self.progress_url(book),
                    self.progress_data(
                        reading_location={"type": location_type, "page": 1}
                    ),
                    format="json",
                )
                self.assertEqual(response.status_code, status.HTTP_400_BAD_REQUEST)

        self.assertFalse(UserLibraryBook.objects.exists())

    def test_foreign_private_progress_is_forbidden_without_relation(self):
        book = self.create_model_book(visibility=Book.Visibility.PRIVATE)
        self.authenticate()

        response = self.client.patch(
            self.progress_url(book),
            self.progress_data(),
            format="json",
        )

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)
        self.assertFalse(
            UserLibraryBook.objects.filter(user=self.user, book=book).exists()
        )

    def test_existing_relation_does_not_bypass_private_access(self):
        book = self.create_model_book(visibility=Book.Visibility.PRIVATE)
        UserLibraryBook.objects.create(user=self.user, book=book)
        self.authenticate()

        response = self.client.patch(
            self.progress_url(book),
            self.progress_data(),
            format="json",
        )

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)

    def test_owner_can_save_private_book_progress(self):
        book = self.create_model_book(
            uploaded_by=self.user,
            visibility=Book.Visibility.PRIVATE,
        )
        self.authenticate()

        response = self.client.patch(
            self.progress_url(book),
            self.progress_data(),
            format="json",
        )

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertTrue(
            UserLibraryBook.objects.filter(user=self.user, book=book).exists()
        )

    def test_repeated_patch_uses_last_write(self):
        book = self.create_model_book()
        self.authenticate()

        self.client.patch(
            self.progress_url(book),
            self.progress_data(),
            format="json",
        )
        response = self.client.patch(
            self.progress_url(book),
            self.progress_data(
                reading_location={"type": "epub", "location": "epubcfi(/8/2)"},
                reading_percentage=84.5,
            ),
            format="json",
        )

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        entry = UserLibraryBook.objects.get(user=self.user, book=book)
        self.assertEqual(
            entry.reading_location,
            {"type": "epub", "location": "epubcfi(/8/2)"},
        )
        self.assertEqual(entry.reading_percentage, Decimal("84.50"))
