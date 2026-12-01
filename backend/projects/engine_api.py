import json
import re
from contextlib import closing
from http.client import HTTPConnection, HTTPException, HTTPSConnection
from urllib.parse import urlsplit

from django.conf import settings
from django.core.exceptions import ValidationError
from django.views.decorators.debug import sensitive_variables

from .validators import DNS_NAME, SOURCE_SHA

MAX_RESPONSE_BYTES = 128 * 1024
BUILD_STATUSES = ("pending", "running", "succeeded", "failed", "superseded")
DELETION_STATUSES = ("active", "deleting", "deleted")


class EngineAPIError(RuntimeError):
    pass


class EngineRegistrationError(EngineAPIError):
    project_id = None


def project_hostname(subdomain):
    domain = settings.PROJECTS_BASE_DOMAIN.strip().removesuffix(".")
    try:
        hostname = f"{subdomain}.{domain}".encode("idna").decode("ascii").lower()
    except UnicodeError:
        hostname = ""
    if (
        len(hostname) > 253
        or not DNS_NAME.fullmatch(hostname)
        or re.fullmatch(r"[0-9]+(?:\.[0-9]+){3}", hostname)
    ):
        raise ValidationError("Укажите корректный базовый домен PROJECTS_BASE_DOMAIN.")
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


@sensitive_variables("token", "body", "data", "result")
def _request(method, path, statuses, body=None):
    base_url = settings.ENGINE_API_URL
    token = settings.ENGINE_PLATFORM_TOKEN
    try:
        url = urlsplit(base_url)
        port = url.port
    except ValueError:
        raise EngineAPIError("Некорректный адрес ENGINE_API_URL.") from None
    if (
        url.scheme not in ("http", "https")
        or not url.hostname
        or url.username is not None
        or any(char in base_url for char in "?#")
        or not re.fullmatch(r"[!-~]+", base_url)
    ):
        raise EngineAPIError("Некорректный адрес ENGINE_API_URL.")
    if not re.fullmatch(r"[!-~]+", token):
        raise EngineAPIError("Некорректный токен ENGINE_PLATFORM_TOKEN.")

    connection = HTTPSConnection if url.scheme == "https" else HTTPConnection
    headers = {"Authorization": f"Bearer {token}"}
    if body is not None:
        headers["Content-Type"] = "application/json"
    try:
        with closing(connection(url.hostname, port, timeout=10)) as http:
            http.request(
                method,
                url.path.rstrip("/") + path,
                body=body,
                headers=headers,
            )
            with http.getresponse() as response:
                http_status = response.status
                if http_status not in statuses:
                    raise EngineAPIError(f"Engine API вернул HTTP {http_status}.")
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


def send_registration(project, body):
    try:
        _, result = _request("POST", "/internal/v1/projects", (200, 201), body)
    except EngineAPIError as error:
        raise EngineRegistrationError(str(error)) from None
    revision = result.get("config_revision")
    if (
        type(revision) is not int
        or not 1 <= revision <= 2_147_483_647
        or result.get("id") != str(project.pk)
        or result.get("repo_url") != project.repo_url
    ):
        raise EngineRegistrationError(
            "Engine API вернул некорректный ответ регистрации."
        )
    return revision


def get_project_state(project_id):
    _, result = _request("GET", f"/internal/v1/projects/{project_id}/state", (200,))
    source_sha = result.get("source_sha")
    observed_revision = result.get("observed_revision")
    config_revision = result.get("config_revision")
    build_status = result.get("build_status")
    if (
        result.get("id") != str(project_id)
        or type(result.get("enabled")) is not bool
        or type(observed_revision) is not int
        or not 0 <= observed_revision < 2**63
        or type(config_revision) is not int
        or not 0 <= config_revision < 2**63
        or (
            source_sha is not None
            and (
                not isinstance(source_sha, str) or not SOURCE_SHA.fullmatch(source_sha)
            )
        )
        or (build_status is not None and build_status not in BUILD_STATUSES)
        or (
            build_status is not None
            and (source_sha is None or observed_revision == 0 or config_revision == 0)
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
