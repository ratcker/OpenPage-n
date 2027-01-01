import json
import logging
from contextvars import ContextVar
from datetime import UTC, datetime
from traceback import walk_tb

request_id = ContextVar("request_id", default=None)

# Разрешаем только служебные поля. В записи Django может лежать весь запрос.
FIELDS = (
    "method",
    "route",
    "status",
    "duration_ms",
    "user_id",
    "project_id",
    "service_names",
    "book_id",
    "article_id",
    "image_id",
    "upload_session_id",
    "job_id",
    "attempts",
    "claimed",
    "completed",
    "failed",
    "deleted",
)


class RequestLogFilter(logging.Filter):
    def filter(self, record):
        # Итог запроса уже пишет middleware. От Django нужны только исключения.
        if record.name in {"django.request", "django.server"}:
            return bool(record.exc_info)
        return True


class JsonFormatter(logging.Formatter):
    def format(self, record):
        # Сообщения Django могут содержать адрес запроса, включая параметры.
        event = "django.error" if record.name.startswith("django.") else record.msg
        data = {
            "time": datetime.fromtimestamp(record.created, UTC).isoformat(
                timespec="milliseconds"
            ),
            "level": record.levelname,
            "logger": record.name,
            "event": event,
        }
        if current_id := request_id.get():
            data["request_id"] = current_id
        for key in FIELDS:
            if key in record.__dict__:
                data[key] = record.__dict__[key]

        if record.exc_info and record.exc_info[0]:
            # Тексты ошибок SMTP, хранилища и БД могут содержать личные данные.
            kind, error, trace = record.exc_info
            data["error_type"] = kind.__name__
            if error.__cause__ is not None:
                data["cause_type"] = type(error.__cause__).__name__
            data["frames"] = [
                f"{frame.f_globals.get('__name__')}.{frame.f_code.co_name}:{line}"
                for frame, line in walk_tb(trace)
            ]
        return json.dumps(data, ensure_ascii=False, default=str)
