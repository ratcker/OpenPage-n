import json
import re
from contextlib import closing
from http.client import HTTPConnection, HTTPException, HTTPSConnection
from urllib.parse import urlsplit

from django.conf import settings
from django.core.exceptions import ValidationError
from django.views.decorators.debug import sensitive_variables

from .validators import DNS_LABEL, SOURCE_SHA, normalize_subdomain

REQUEST_TIMEOUT = 10
MAX_RESPONSE_BYTES = 128 * 1024
BUILD_STATUSES = ("pending", "running", "succeeded", "failed", "superseded")
DELETION_STATUSES = ("active", "deleting", "deleted")


class EngineAPIError(RuntimeError):
    pass


class EngineNotFound(EngineAPIError):
    pass


class EngineRegistrationError(EngineAPIError):
    project_id = None


def project_base_domain():
    domain = settings.PROJECTS_BASE_DOMAIN.strip().removesuffix(".")
    try:
        encoded = domain.encode("idna").lower()
        encoded.decode("idna")  # Проверяем и уже закодированные метки xn--.
    except UnicodeError:
        return None
    domain = encoded.decode("ascii")
    if (
        len(domain) > 251  # Нужны ещё точка и хотя бы один символ поддомена.
        or not all(re.fullmatch(DNS_LABEL, label) for label in domain.split("."))
        or re.fullmatch(r"[0-9]+(?:\.[0-9]+){3}", domain)
    ):
        return None
    return domain


def project_hostname(subdomain):
    domain = project_base_domain()
    if not domain:
        raise ValidationError("Укажите корректный базовый домен PROJECTS_BASE_DOMAIN.")
    hostname = f"{normalize_subdomain(subdomain)}.{domain}"
    if len(hostname) > 253 or re.fullmatch(r"[0-9]+(?:\.[0-9]+){3}", hostname):
        raise ValidationError(
            {"subdomain": "Укажите более короткий или другой поддомен."}
        )
    return hostname


def registration_body(project, hostname):
    body = json.dumps(
        {
            "id": str(project.pk),
            "repo_url": project.repo_url,
            "enabled": project.enabled,
            "config": {**project.config, "hostname": hostname},
        },
        separators=(",", ":"),
        sort_keys=True,
    ).encode("ascii")
    if len(body) > 16 * 1024:
        raise ValidationError("Запрос регистрации превышает лимит Engine API в 16 КиБ.")
    return body


def _engine_endpoint():
    base_url = settings.ENGINE_API_URL
    try:
        url = urlsplit(base_url)
        port = url.port
    except ValueError:
        raise EngineAPIError("Некорректный адрес ENGINE_API_URL.") from None
    if (
        url.scheme not in ("http", "https")
        or not url.hostname
        or port == 0
        or url.username is not None
        or any(char in base_url for char in "?#")
        or not re.fullmatch(r"[!-~]+", base_url)
    ):
        raise EngineAPIError("Некорректный адрес ENGINE_API_URL.")
    if not re.fullmatch(r"[!-~]+", settings.ENGINE_PLATFORM_TOKEN):
        raise EngineAPIError("Некорректный токен ENGINE_PLATFORM_TOKEN.")
    return url


def registration_domain():
    """Доступность по локальным настройкам, без сетевого запроса в Engine."""
    try:
        _engine_endpoint()
    except EngineAPIError:
        return None
    return project_base_domain()


@sensitive_variables("headers", "body", "data", "result")
def _request(method, path, statuses, body=None):
    url = _engine_endpoint()

    connection = HTTPSConnection if url.scheme == "https" else HTTPConnection
    headers = {"Authorization": f"Bearer {settings.ENGINE_PLATFORM_TOKEN}"}
    if body is not None:
        headers["Content-Type"] = "application/json"
    try:
        with closing(
            connection(url.hostname, url.port, timeout=REQUEST_TIMEOUT)
        ) as http:
            http.request(
                method,
                url.path.rstrip("/") + path,
                body=body,
                headers=headers,
            )
            with http.getresponse() as response:
                http_status = response.status
                if http_status == 404:
                    raise EngineNotFound("Engine API вернул HTTP 404.")
                if http_status not in statuses:
                    raise EngineAPIError(f"Engine API вернул HTTP {http_status}.")
                if http_status == 204:
                    return http_status, None
                # Дополнительный байт позволяет заметить превышение лимита.
                data = response.read(MAX_RESPONSE_BYTES + 1)
    except TimeoutError:
        raise EngineAPIError("Истекло время ожидания Engine API.") from None
    except (OSError, HTTPException):
        raise EngineAPIError("Не удалось выполнить запрос к Engine API.") from None

    try:
        result = json.loads(data) if len(data) <= MAX_RESPONSE_BYTES else None
    except (ValueError, RecursionError):
        result = None
    if not isinstance(result, dict):
        raise EngineAPIError("Engine API вернул некорректный ответ.")
    return http_status, result


@sensitive_variables("body", "result", "config")
def send_registration(project, body):
    try:
        _, result = _request("POST", "/internal/v1/projects", (200, 201), body)
    except EngineAPIError as error:
        raise EngineRegistrationError(str(error)) from None
    revision = result.get("config_revision")
    config = result.get("config")
    if (
        type(revision) is not int
        or not 1 <= revision <= 2_147_483_647
        or result.get("id") != str(project.pk)
        or result.get("repo_url") != project.repo_url
        or not isinstance(config, dict)
        or config.get("services") != project.services
    ):
        raise EngineRegistrationError(
            "Engine API вернул некорректный ответ регистрации."
        )
    return revision


def _valid_revision(value):
    return type(value) is int and 0 <= value < 2**63


def get_project_state(project_id):
    _, result = _request("GET", f"/internal/v1/projects/{project_id}/state", (200,))
    source_sha = result.get("source_sha")
    observed_revision = result.get("observed_revision")
    config_revision = result.get("config_revision")
    build_status = result.get("build_status")
    if (
        result.get("id") != str(project_id)
        or type(result.get("enabled")) is not bool
        or not _valid_revision(observed_revision)
        or not _valid_revision(config_revision)
        or (
            source_sha is not None
            and (
                not isinstance(source_sha, str) or not SOURCE_SHA.fullmatch(source_sha)
            )
        )
        or (
            build_status is not None
            and (
                build_status not in BUILD_STATUSES
                or source_sha is None
                or observed_revision == 0
                or config_revision == 0
            )
        )
    ):
        raise EngineAPIError("Engine API вернул некорректное состояние проекта.")
    return result


def _project_deletion_status(project_id, result, statuses):
    status = result.get("status")
    if result.get("id") != str(project_id) or status not in statuses:
        raise EngineAPIError("Engine API вернул некорректное состояние удаления.")
    return status


def delete_project(project_id):
    http_status, result = _request(
        "DELETE", f"/internal/v1/projects/{project_id}", (200, 202)
    )
    return _project_deletion_status(
        project_id, result, ("deleting",) if http_status == 202 else ("deleted",)
    )


def get_project_deletion(project_id):
    _, result = _request("GET", f"/internal/v1/projects/{project_id}/deletion", (200,))
    return _project_deletion_status(project_id, result, DELETION_STATUSES)


def purge_project(project_id):
    _request("POST", f"/internal/v1/projects/{project_id}/purge", (204,))


def build_history(project_id):
    _, result = _request("GET", f"/internal/v1/projects/{project_id}/builds", (200,))
    if (
        result.get("id") != str(project_id)
        or not isinstance(result.get("builds"), list)
        or not _valid_revision(result.get("observed_revision"))
        or not _valid_revision(result.get("config_revision"))
    ):
        raise EngineAPIError("Некорректная история сборок.")
    return result


def queue_build(project_id, revisions):
    code, result = _request(
        "POST",
        f"/internal/v1/projects/{project_id}/builds",
        (202, 409),
        json.dumps(revisions).encode("ascii"),
    )
    if code == 409:
        return None
    if not isinstance(result.get("id"), str):
        raise EngineAPIError("Некорректный ответ при запуске сборки.")
    return {"id": result["id"]}
