from django.urls import reverse
from rest_framework import status

from knowledge.models import Book, KnowledgeProfile

from .base import KnowledgeAPITestCase


class AnonymousKnowledgeAPITests(KnowledgeAPITestCase):
    def test_catalog_contains_public_books_but_not_private_books(self):
        public_book = self.create_model_book()
        private_book = self.create_model_book(visibility=Book.Visibility.PRIVATE)

        response = self.client.get(reverse("knowledge_books"))

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        result_ids = {item["id"] for item in response.data["results"]}
        self.assertIn(str(public_book.id), result_ids)
        self.assertNotIn(str(private_book.id), result_ids)
        serialized_book = response.data["results"][0]
        self.assertFalse(serialized_book["can_edit"])
        self.assertFalse(serialized_book["is_in_library"])
        self.assertNotIn("uploaded_by", serialized_book)
        self.assertNotIn("user", serialized_book)

    def test_public_book_detail_is_available(self):
        book = self.create_model_book()

        response = self.client.get(
            reverse("knowledge_book_detail", kwargs={"book_uuid": book.id})
        )

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(response.data["id"], str(book.id))
        self.assertFalse(response.data["is_in_library"])

    def test_private_book_detail_is_forbidden(self):
        book = self.create_model_book(visibility=Book.Visibility.PRIVATE)

        response = self.client.get(
            reverse("knowledge_book_detail", kwargs={"book_uuid": book.id})
        )

        self.assertEqual(response.status_code, status.HTTP_403_FORBIDDEN)


class KnowledgeAPIAuthenticationTests(KnowledgeAPITestCase):
    def test_upload_library_and_profile_still_require_authentication(self):
        book = self.create_model_book()
        endpoints = (
            ("post", reverse("knowledge_books")),
            ("get", reverse("knowledge_library")),
            (
                "post",
                reverse(
                    "knowledge_library_add",
                    kwargs={"book_uuid": book.id},
                ),
            ),
            ("get", reverse("knowledge_profile")),
        )

        for method, url in endpoints:
            with self.subTest(method=method, url=url):
                response = getattr(self.client, method)(url)

                self.assertEqual(
                    response.status_code,
                    status.HTTP_401_UNAUTHORIZED,
                )


class KnowledgeProfileAPITests(KnowledgeAPITestCase):
    def setUp(self):
        super().setUp()
        self.authenticate()
        self.url = reverse("knowledge_profile")

    def test_returns_only_current_users_profile(self):
        profile = KnowledgeProfile.objects.create(
            user=self.user,
            display_name="Автор материалов",
            bio="Описание автора",
            avatar="avatars/profile/original.webp",
        )
        other_profile = KnowledgeProfile.objects.create(
            user=self.other_user,
            display_name="Чужой автор",
        )

        response = self.client.get(self.url)

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(response.data["id"], str(profile.public_id))
        self.assertEqual(response.data["display_name"], "Автор материалов")
        self.assertNotEqual(response.data["id"], str(other_profile.public_id))
        self.assertNotIn("avatar", response.data)
        self.assertNotIn("user", response.data)

    def test_missing_profile_returns_not_found(self):
        response = self.client.get(self.url)

        self.assertEqual(response.status_code, status.HTTP_404_NOT_FOUND)
