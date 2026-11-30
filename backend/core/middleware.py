import logging
import time

from django.conf import settings
from django.http import JsonResponse

logger = logging.getLogger("backend.requests")


class RequestBodyLimitMiddleware:
    """Reject oversized request bodies before Django parses or buffers them."""

    def __init__(self, get_response):
        self.get_response = get_response

    def __call__(self, request):
        content_length = request.META.get("CONTENT_LENGTH")
        if content_length:
            try:
                content_length = int(content_length)
            except (TypeError, ValueError):
                return JsonResponse(
                    {"detail": "Invalid Content-Length header."}, status=400
                )

            content_type = request.META.get("CONTENT_TYPE", "").partition(";")[0]
            if content_type == "application/json" or content_type.endswith("+json"):
                maximum = settings.REQUEST_MAX_JSON_BYTES
            elif content_type == "multipart/form-data":
                maximum = settings.REQUEST_MAX_MULTIPART_BYTES
            else:
                maximum = settings.REQUEST_MAX_OTHER_BYTES

            if content_length < 0 or content_length > maximum:
                return JsonResponse(
                    {"detail": "Request body is too large."}, status=413
                )

        return self.get_response(request)


class RequestLoggingMiddleware:
    """Log the outcome and duration of each HTTP request."""

    def __init__(self, get_response):
        self.get_response = get_response

    def __call__(self, request):
        started_at = time.monotonic()
        try:
            response = self.get_response(request)
        except Exception:
            logger.exception(
                "HTTP request raised an unhandled exception (method=%s path=%s user_id=%s duration_ms=%.1f).",
                request.method,
                request.path,
                self._user_id(request),
                (time.monotonic() - started_at) * 1000,
            )
            raise

        duration_ms = (time.monotonic() - started_at) * 1000
        log = logger.info
        if response.status_code >= 500:
            log = logger.error
        elif response.status_code >= 400:
            log = logger.warning

        log(
            "HTTP request completed (method=%s path=%s status=%s user_id=%s duration_ms=%.1f).",
            request.method,
            request.path,
            response.status_code,
            self._user_id(request),
            duration_ms,
        )
        return response

    @staticmethod
    def _user_id(request):
        user = getattr(request, "user", None)
        if user is not None and getattr(user, "is_authenticated", False):
            return user.pk
        return "anonymous"
