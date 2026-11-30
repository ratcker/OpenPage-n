from django.test import RequestFactory, SimpleTestCase, override_settings

from core.middleware import RequestBodyLimitMiddleware


class RequestBodyLimitMiddlewareTests(SimpleTestCase):
    def setUp(self):
        self.factory = RequestFactory()

    @override_settings(
        REQUEST_MAX_JSON_BYTES=10,
        REQUEST_MAX_MULTIPART_BYTES=100,
        REQUEST_MAX_OTHER_BYTES=10,
    )
    def test_rejects_json_body_over_limit(self):
        request = self.factory.post(
            "/api/auth/login/",
            data=b"{}",
            content_type="application/json",
        )
        request.META["CONTENT_LENGTH"] = "11"

        def get_response(request):
            self.fail("oversized request was not rejected")

        response = RequestBodyLimitMiddleware(get_response)(request)

        self.assertEqual(response.status_code, 413)

    @override_settings(
        REQUEST_MAX_JSON_BYTES=10,
        REQUEST_MAX_MULTIPART_BYTES=100,
        REQUEST_MAX_OTHER_BYTES=10,
    )
    def test_allows_multipart_body_within_limit(self):
        request = self.factory.post(
            "/api/knowledge/books/",
            data=b"x",
            content_type="multipart/form-data; boundary=test",
        )
        request.META["CONTENT_LENGTH"] = "100"
        response = object()

        def get_response(current_request):
            return response

        self.assertIs(RequestBodyLimitMiddleware(get_response)(request), response)

    def test_rejects_invalid_content_length(self):
        request = self.factory.post(
            "/api/auth/login/",
            data=b"{}",
            content_type="application/json",
        )
        request.META["CONTENT_LENGTH"] = "invalid"

        response = RequestBodyLimitMiddleware(lambda request: None)(request)

        self.assertEqual(response.status_code, 400)
