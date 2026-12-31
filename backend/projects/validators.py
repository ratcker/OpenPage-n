import re
from base64 import b64decode, b64encode
from ipaddress import ip_address
from posixpath import normpath
from urllib.parse import urlsplit

from django.core.exceptions import ValidationError
from jsonschema import Draft202012Validator

INVALID_PATH_CHARS = re.compile(r"[\\:\x00-\x1f\x7f]")
DNS_LABEL = r"[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?"
DNS_NAME = re.compile(rf"{DNS_LABEL}(?:\.{DNS_LABEL})+")
SOURCE_SHA = re.compile(r"\A(?:[0-9a-f]{40}|[0-9a-f]{64})\Z")
POSTGRESQL_VARIABLES = {
    "DB_HOST",
    "DB_PORT",
    "DB_NAME",
    "DB_USER",
    "DB_PASSWORD",
    "DATABASE_URL",
}
SERVICE = {
    "type": "object",
    "additionalProperties": False,
    "required": ["dockerfile"],
    "properties": {
        "dockerfile": {"type": "string", "minLength": 1},
        "context": {"type": ["string", "null"]},
        "port": {"type": ["integer", "null"], "minimum": 1, "maximum": 65535},
    },
}
VARIABLE_NAME = {"type": "string", "pattern": r"\A[A-Za-z_][A-Za-z0-9_]*\Z"}

# В ProjectConfig нет имени хоста. Его собираем из поддомена и базового домена.
CONFIG_VALIDATOR = Draft202012Validator(
    {
        "type": "object",
        "additionalProperties": False,
        "required": ["services"],
        "properties": {
            "services": {
                "type": "object",
                "minProperties": 1,
                "additionalProperties": False,
                "properties": {"frontend": SERVICE, "backend": SERVICE},
            },
            "postgresql": {
                "type": ["object", "null"],
                "additionalProperties": False,
                "properties": {"enabled": {"type": ["boolean", "null"]}},
            },
            "env": {
                "type": ["object", "null"],
                "propertyNames": VARIABLE_NAME,
                "additionalProperties": {"type": "string", "pattern": r"\A[^\x00]*\Z"},
            },
            "secrets": {
                "type": ["object", "null"],
                "propertyNames": VARIABLE_NAME,
                "additionalProperties": {"type": "string", "contentEncoding": "base64"},
            },
        },
    }
)


def normalize_subdomain(value):
    try:
        label = value.encode("idna").lower()
        label.decode("idna")
    except UnicodeError:
        label = b""
    normalized = label.decode("ascii")
    if not re.fullmatch(DNS_LABEL, normalized):
        raise ValidationError("Укажите одну DNS-метку длиной до 63 символов в IDNA.")
    return normalized


def is_repository_path(value):
    return (
        bool(value.strip())
        and not value.startswith("/")
        and ".." not in value.split("/")
        and INVALID_PATH_CHARS.search(value) is None
    )


def is_sealed_secret(value):
    try:
        envelope = b64decode(value, validate=True)
    except ValueError:
        return False
    # Первые два байта конверта содержат длину зашифрованного ключа.
    key_size = int.from_bytes(envelope[:2], "big")
    return (
        key_size >= 128
        and len(envelope) >= 2 + key_size + 16
        and b64encode(envelope).decode("ascii") == value
    )


def validate_repo_url(value):
    try:
        url = urlsplit(value)
        host = url.hostname or ""
    except ValueError:
        raise ValidationError("Укажите публичный HTTPS-адрес репозитория.") from None
    if (
        not host
        or url.scheme != "https"
        or url.username is not None
        or url.netloc.partition(":")[2] not in ("", "443")
        or "?" in value
        or "#" in value
        or url.path in ("", "/")
        or re.search(r"%(?![a-fA-F0-9]{2})", url.path)
        or not host.isascii()
        or len(host) > 253
        or not DNS_NAME.fullmatch(host)
        or host.endswith(".localhost")
    ):
        raise ValidationError("Укажите публичный HTTPS-адрес репозитория.")
    try:
        ip_address(host)
    except ValueError:
        return
    raise ValidationError("Укажите DNS-имя хоста репозитория.")


def validate_encrypted_password(value):
    if not is_sealed_secret(value):
        raise ValidationError("Пароль PostgreSQL должен быть в формате Sealed Secrets.")


def validate_config(value, *, encrypted=True):
    error = next(CONFIG_VALIDATOR.iter_errors(value), None)
    if error:
        path = ".".join(map(str, error.absolute_path)) or "config"
        raise ValidationError(
            "Некорректная структура конфигурации в поле %(path)s.",
            code="invalid_config",
            params={"path": path},
        )
    for service in value["services"].values():
        dockerfile = service["dockerfile"]
        context = service.get("context")
        if not is_repository_path(dockerfile) or normpath(dockerfile) == ".":
            raise ValidationError("Укажите относительный путь к Dockerfile.")
        if context and not is_repository_path(context):
            raise ValidationError("Укажите относительный путь к контексту сборки.")
        if isinstance(service.get("port"), float):
            raise ValidationError("Порт должен быть целым числом.")

    env = value.get("env") or {}
    secrets = value.get("secrets") or {}
    if env.keys() & secrets.keys():
        raise ValidationError(
            "Имена переменных в env и secrets не должны совпадать.",
            code="duplicate_variable",
        )
    if "DB_PASSWORD" in env:
        raise ValidationError("Переменная DB_PASSWORD доступна только через secrets.")
    if (value.get("postgresql") or {}).get("enabled"):
        reserved = POSTGRESQL_VARIABLES & (env.keys() | secrets.keys())
        if reserved:
            raise ValidationError(
                "PostgreSQL резервирует имена переменных %(names)s.",
                params={"names": ", ".join(sorted(reserved))},
            )
    if encrypted and not all(is_sealed_secret(secret) for secret in secrets.values()):
        raise ValidationError(
            "Значения в secrets должны быть в формате Sealed Secrets."
        )
