"""Требования приложений. Значения приходят только из Compose и Kustomize."""

import configparser
import re
from typing import NamedTuple

from . import INFRASTRUCTURE, CheckError

PATH = INFRASTRUCTURE / "env.contract.ini"
KINDS = {"required", "optional", "secret", "optional-secret", "file", "secret-file"}

# Один профиль приложения может использоваться несколькими контейнерами.
LOCAL = {
    "backend",
    "frontend",
    "postgres",
    "engine-api",
    "source-watcher",
    "ci-adapter",
    "deploy-scheduler",
    "k3s",
    "cluster-init",
    "state-init",
    "migrate",
    "registry",
}
# namespace → (kind, name, container, профиль)
WORKLOADS = {
    "openpage-platform": [
        ("Deployment", "openpage-backend", "backend", "backend"),
        ("Job", "django-migrate", "migrate", "backend"),
        ("StatefulSet", "postgres", "postgres", "postgres"),
        ("StatefulSet", "minio", "minio", "minio"),
        ("Job", "minio-init-bucket", "mc", "minio-init"),
        ("CronJob", "openpage-backup", "backup", "backup"),
    ],
    "openpage-engine": [
        ("Deployment", "engine-api", "engine-api", "engine-api"),
        ("Deployment", "source-watcher", "source-watcher", "source-watcher"),
        ("Deployment", "ci-adapter", "ci-adapter", "ci-adapter"),
        ("Deployment", "deploy-scheduler", "deploy-scheduler", "deploy-scheduler"),
        ("StatefulSet", "postgres", "postgres", "postgres"),
        ("Job", "engine-migrate", "migrate", "engine-migrate"),
    ],
    "openpage-ci": [("Task", "openpage-publish", "skopeo", "publish")],
}
PRODUCTION = {role for group in WORKLOADS.values() for *_, role in group}


class Rule(NamedTuple):
    kind: str
    source: str

    @property
    def optional(self):
        return self.kind in ("optional", "optional-secret")

    @property
    def file(self):
        return self.kind in ("file", "secret-file")


def load(path=PATH):
    parser = configparser.ConfigParser(interpolation=None, delimiters=("=",))
    parser.optionxform = str
    try:
        with path.open(encoding="utf-8") as file:
            parser.read_file(file)
    except (OSError, UnicodeError, configparser.Error):
        raise CheckError(
            "Не удалось прочитать env.contract.ini. Проверьте синтаксис и дубликаты."
        ) from None

    modes = {"local": {s: {} for s in LOCAL}, "production": {s: {} for s in PRODUCTION}}
    if parser.defaults() or not parser.sections():
        raise CheckError(
            "env.contract.ini должен содержать секции сервисов без DEFAULT."
        )
    for section in parser.sections():
        service, dot, scope = section.partition(".")
        targets = [
            m
            for m, roles in modes.items()
            if service in roles and (not dot or scope == m)
        ]
        if not targets or (not dot and len(targets) != 2):
            raise CheckError(
                f"env.contract.ini · неизвестный сервис или режим [{section}]."
            )
        for key, raw in parser[section].items():
            parts = raw.split()
            kind = parts[0] if parts else ""
            rule = Rule(kind, parts[1] if len(parts) == 2 else key)
            if (
                kind not in KINDS
                or (service == "frontend" and kind not in {"required", "optional"})
                or len(parts) > 2
                or (len(parts) == 2 and kind in ("required", "optional"))
                or not re.fullmatch(r"[a-zA-Z0-9._-]+", rule.source)
                or not (
                    re.fullmatch(r"[A-Z_][A-Z_0-9]*", key)
                    or (key.startswith("/") and rule.file)
                )
            ):
                raise CheckError(
                    f"env.contract.ini · проверьте правило [{section}] {key}."
                )
            for mode in targets:
                rules = modes[mode][service]
                if key in rules:
                    raise CheckError(
                        f"env.contract.ini · повторное правило [{section}] {key}."
                    )
                rules[key] = rule
    for service in PRODUCTION | {"frontend"}:
        if not any(group.get(service) for group in modes.values()):
            raise CheckError(f"env.contract.ini · нет правил для {service}.")
    return modes
