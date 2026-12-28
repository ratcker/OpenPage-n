import json
import logging
import os
import runpy
from io import StringIO
from unittest.mock import patch

from django.test import SimpleTestCase, override_settings
from django.urls import reverse
from rest_framework.test import APITestCase

from accounts.models import User
from config import settings as project_settings
from core.logging import request_id


class ProductionLoggingTests(SimpleTestCase):
    def test_production_does_not_print_registration_emails_by_default(self):
        env = {"DJANGO_DEBUG": "False", "DJANGO_SECRET_KEY": "test-key"}
        with patch.dict(os.environ, env, clear=True):
            config = runpy.run_path(project_settings.__file__)
        self.assertEqual(
            config["EMAIL_BACKEND"], "django.core.mail.backends.smtp.EmailBackend"
        )


class RequestLoggingTests(APITestCase):
    def setUp(self):
        # Проверяем результат настоящего форматтера вместе с фильтрами Django.
        self.output = StringIO()
        handler = logging.getLogger("core").handlers[0]
        self.enterContext(patch.object(handler, "stream", self.output))
        for name in ("core", "accounts", "django.request"):
            logger = logging.getLogger(name)
            self.addCleanup(logger.setLevel, logger.level)
            logger.setLevel(logging.INFO)

    def events(self):
        return [json.loads(line) for line in self.output.getvalue().splitlines()]

    def test_login_and_request_share_id_without_credentials(self):
        password = "test-login-password"
        user = User.objects.create_user(
            email="reader@example.org", name="Читатель", password=password
        )
        response = self.client.post(
            reverse("login"), {"email": user.email, "password": password}, format="json"
        )
        self.assertEqual(response.status_code, 200)
        login, http = self.events()
        self.assertEqual(login["event"], "auth.login")
        self.assertEqual(login["user_id"], user.pk)
        self.assertEqual(login["request_id"], response["X-Request-ID"])
        self.assertEqual(http["request_id"], login["request_id"])
        self.assertEqual(http["method"], "POST")
        self.assertEqual(http["status"], 200)
        self.assertGreaterEqual(http["duration_ms"], 0)

        access = response.data["access"]
        me = self.client.get(reverse("me"), HTTP_AUTHORIZATION=f"Bearer {access}")
        self.assertEqual(me.status_code, 200)
        self.assertNotEqual(me["X-Request-ID"], response["X-Request-ID"])
        self.assertEqual(self.events()[-1]["user_id"], user.pk)
        self.assertIsNone(request_id.get())
        for value in (
            user.email,
            password,
            access,
            response.cookies["refresh_token"].value,
        ):
            self.assertNotIn(value, self.output.getvalue())

    def test_login_rejection_does_not_log_input(self):
        data = {"email": "rejected@example.org", "password": "rejected-password"}
        response = self.client.post(reverse("login"), data, format="json")
        self.assertEqual(response.status_code, 400)
        rejected, http = self.events()
        self.assertEqual(rejected["event"], "auth.login_rejected")
        self.assertEqual(http["level"], "WARNING")
        for value in data.values():
            self.assertNotIn(value, self.output.getvalue())

    @patch(
        "accounts.registration.send_mail", side_effect=OSError("private-smtp-detail")
    )
    def test_mail_failure_does_not_log_email_code_or_exception_text(self, send):
        data = {
            "email": "private-mail@example.org",
            "name": "Читатель",
            "password": "Something-long-1357!",
            "password_confirm": "Something-long-1357!",
        }
        response = self.client.post(reverse("register"), data, format="json")
        self.assertEqual(response.status_code, 503)
        error, http = self.events()
        self.assertEqual(error["event"], "auth.email_failed")
        self.assertEqual(error["cause_type"], "OSError")
        self.assertEqual(http["level"], "ERROR")
        self.assertNotIn("private-", self.output.getvalue())
        self.assertNotIn(
            send.call_args.kwargs["message"].splitlines()[0], self.output.getvalue()
        )

    @override_settings(S3_ENDPOINT_URL="")
    def test_only_route_template_is_logged_for_signed_file(self):
        url = reverse("knowledge_local_file", args=["private-file.pdf"])
        with self.assertNumQueries(0):
            self.client.get(
                url, {"token": "private-token"}, HTTP_COOKIE="sessionid=private-cookie"
            )
        (event,) = self.events()
        self.assertEqual(event["route"], "api/knowledge/files/<path:key>")
        self.assertEqual(event["status"], 403)
        self.assertNotIn("private-", self.output.getvalue())

    def test_healthy_probes_are_quiet_but_errors_are_visible(self):
        self.client.get(reverse("health"))
        self.client.get(reverse("ready"))
        self.assertEqual(self.events(), [])
        with patch(
            "core.views.connection.cursor", side_effect=RuntimeError("private-detail")
        ):
            self.client.raise_request_exception = False
            response = self.client.get(reverse("ready"))
        self.assertEqual(response.status_code, 500)
        error, http = self.events()
        self.assertEqual(error["error_type"], "RuntimeError")
        self.assertEqual(error["request_id"], http["request_id"])
        self.assertEqual(http["level"], "ERROR")
        self.assertEqual(http["status"], 500)
        self.assertNotIn("private-detail", self.output.getvalue())
