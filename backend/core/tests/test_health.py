from unittest.mock import patch

from django.db import OperationalError
from django.urls import reverse
from rest_framework import status
from rest_framework.test import APITestCase


class HealthTests(APITestCase):
    def test_health_stays_public_with_invalid_bearer_token(self):
        self.client.credentials(HTTP_AUTHORIZATION="Bearer broken-token")

        response = self.client.get(reverse("health"))

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(response.data, {"status": "ok"})


class ReadinessTests(APITestCase):
    def test_returns_ok_when_database_is_available(self):
        response = self.client.get(reverse("ready"))

        self.assertEqual(response.status_code, status.HTTP_200_OK)
        self.assertEqual(response.data, {"status": "ok"})

    @patch("core.views.connection.cursor", side_effect=OperationalError)
    def test_returns_service_unavailable_when_database_is_unavailable(self, cursor):
        response = self.client.get(reverse("ready"))

        self.assertEqual(response.status_code, status.HTTP_503_SERVICE_UNAVAILABLE)
        self.assertEqual(response.data, {"status": "unavailable"})
