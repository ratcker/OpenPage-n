import logging
from time import monotonic
from uuid import uuid4

from django.utils.functional import SimpleLazyObject

from .logging import request_id

logger = logging.getLogger(__name__)


def _level(request, status):
    if status >= 500:
        return logging.ERROR
    if status >= 400:
        return logging.WARNING
    # Регулярные проверки и опрос очереди не должны вытеснять полезные события.
    if request.resolver_match and request.resolver_match.url_name in {
        "health",
        "ready",
        "reconcile-deletions",
    }:
        return logging.DEBUG
    return logging.INFO


class RequestLoggingMiddleware:
    def __init__(self, get_response):
        self.get_response = get_response

    def __call__(self, request):
        started = monotonic()
        identifier = uuid4().hex
        token = request_id.set(identifier)
        try:
            response = self.get_response(request)
            response["X-Request-ID"] = identifier
            level = _level(request, response.status_code)
            if logger.isEnabledFor(level):
                # Не загружаем сессию из БД только ради журнала.
                user = getattr(request, "user", None)
                if isinstance(user, SimpleLazyObject):
                    user = getattr(request, "_cached_user", None)
                # В самом пути может быть ключ файла. Записываем шаблон маршрута.
                logger.log(
                    level,
                    "http.request",
                    extra={
                        "method": request.method,
                        "route": getattr(request.resolver_match, "route", None),
                        "status": response.status_code,
                        "duration_ms": round((monotonic() - started) * 1000, 2),
                        "user_id": getattr(user, "pk", None),
                    },
                )
            return response
        finally:
            request_id.reset(token)
