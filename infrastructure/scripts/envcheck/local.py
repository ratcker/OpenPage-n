"""Проверяем результат подстановок Compose, включая значения из окружения процесса."""

import json
import os
import re
from itertools import pairwise
from pathlib import Path, PurePosixPath
from urllib.parse import unquote, urlsplit

from . import CheckError, capture, contract, present

CLIENTS = {
    "backend": "ENGINE_PLATFORM_TOKEN",
    "source-watcher": "ENGINE_WATCHER_TOKEN",
    "ci-adapter": "ENGINE_CI_TOKEN",
    "deploy-scheduler": "ENGINE_SCHEDULER_TOKEN",
}


PORTS = {
    "frontend": "OPENPAGE_FRONTEND_PORT",
    "backend": "OPENPAGE_BACKEND_PORT",
    "k3s": "OPENPAGE_PROJECTS_PORT",
}


def argument(service, flag):
    args = service.get("command") or []
    return next((value for key, value in pairwise(args) if key == flag), None)


def check_database(env, services, errors):
    for service in ("engine-api", "migrate"):
        if env[service].get("PGPASSWORD") != env["postgres"].get("POSTGRES_PASSWORD"):
            errors.append(
                f"{service} · PGPASSWORD не совпадает с postgres · POSTGRES_PASSWORD"
            )
    dsn = env["engine-api"].get("ENGINE_DATABASE_URL")
    if not present(dsn):
        return
    try:
        db = urlsplit(dsn)
        if (
            db.scheme not in ("postgres", "postgresql")
            or db.hostname != "postgres"
            or db.port not in (None, 5432)
            or db.password is not None
            or db.query != "sslmode=disable"
            or db.fragment
        ):
            raise ValueError
        fields = {
            "POSTGRES_USER": db.username,
            "POSTGRES_DB": db.path[1:],
        }
        for key, part in fields.items():
            if unquote(part or "") != env["postgres"].get(key):
                errors.append(
                    f"engine-api · ENGINE_DATABASE_URL не совпадает с postgres · {key}"
                )
    except ValueError:
        errors.append(
            "engine-api · неверный ENGINE_DATABASE_URL для локальной PostgreSQL"
        )
    if argument(services["migrate"], "-database") != dsn:
        errors.append(
            "migrate · ожидается тот же ENGINE_DATABASE_URL, что у engine-api"
        )


def check_ports(services, env, errors):
    used = {}
    for service, key in PORTS.items():
        ports = services[service].get("ports", [])
        port = str(ports[0].get("published", "")) if ports else ""
        if not port.isdecimal() or not 1 <= int(port) <= 65535:
            errors.append(f"{service} · {key} должен быть целым числом от 1 до 65535")
        elif port in used:
            errors.append(f"{key} и {used[port]} используют один порт")
        else:
            used[port] = key
        if service == "k3s" and port != env["frontend"].get("VITE_PROJECTS_HTTP_PORT"):
            errors.append(f"frontend · VITE_PROJECTS_HTTP_PORT не совпадает с {key}")


def check_tokens(env, errors):
    seen = {}
    for service, key in [
        *CLIENTS.items(),
        ("deploy-scheduler", "DJANGO_SCHEDULER_TOKEN"),
    ]:
        server = "backend" if key == "DJANGO_SCHEDULER_TOKEN" else "engine-api"
        token = env[server].get(key)
        if not present(token):
            continue
        if not all(" " < char < "\x7f" for char in token):
            errors.append(
                f"{server} · {key} должен содержать печатные ASCII-символы без пробелов"
            )
        if token in seen:
            errors.append(f"{key} и {seen[token]} должны различаться")
        seen[token] = key
        if present(env[service].get(key)) and token != env[service][key]:
            errors.append(f"{key} не совпадает у {server} и {service}")


# Файлы, создаваемые при запуске. Для них до запуска проверяем связь с производителем.
GENERATED = {
    ("backend", "DJANGO_DEV_SECRET_KEY_FILE"): ("/var/lib/openpage/django.key", None),
    ("backend", "SEALED_SECRETS_CERT_PATH"): (
        "/run/sealed-secrets/cert.pem",
        "/public",
    ),
    ("deploy-scheduler", "SCHEDULER_LOCAL_KUBECONFIG"): (
        "/run/secrets/kubeconfig",
        "/scheduler",
    ),
    ("ci-adapter", "-kubeconfig"): ("/run/secrets/kubeconfig", "/ci"),
}


def host_file(path):
    try:
        # Не открываем специальные файлы и не считываем содержимое секретов.
        return path.is_file() and path.stat().st_size > 0 and os.access(path, os.R_OK)
    except (OSError, ValueError):
        return False


def check_files(services, env, rules, secrets, errors, compose):
    connected_mounts = {
        (service, mount["target"]): mount["source"]
        for service, config in services.items()
        for mount in config.get("volumes", [])
        if mount["type"] in ("bind", "volume") and mount.get("source")
    }
    for service, config in services.items():
        paths = {}
        for mount in config.get("secrets", []):
            source = mount["source"]
            definition = secrets.get(source, {})
            dest = str(PurePosixPath("/run/secrets") / mount.get("target", source))
            paths[f"secrets.{source}"] = dest
            if "file" in definition and not host_file(Path(definition["file"])):
                errors.append(
                    f"{service} · secrets.{source} · файл отсутствует, недоступен или пуст"
                )
        secret_paths = set(paths.values())
        for key, rule in rules.get(service, {}).items():
            if rule.file:
                path = key if key.startswith("/") else env[service].get(key)
                if present(path):
                    paths[key] = path
        if service == "ci-adapter":
            paths["-kubeconfig"] = argument(config, "-kubeconfig")

        checked = set()
        for key, path in paths.items():
            label = f"{service} · {key}"
            if (service, key) in GENERATED:
                expected, producer = GENERATED[service, key]
                if (producer and path != expected) or (
                    not producer
                    and PurePosixPath(path).parent != PurePosixPath(expected).parent
                ):
                    errors.append(f"{label} · проверьте путь")
                    continue
                source = connected_mounts.get((service, path.rpartition("/")[0]))
                if not source or (
                    producer
                    and source != connected_mounts.get(("cluster-init", producer))
                ):
                    errors.append(f"{label} не подключён к тому, где создаётся файл")
                    continue
            elif path not in secret_paths:
                target = PurePosixPath(path)
                mounts = [
                    m
                    for m in config.get("volumes", [])
                    if target.is_relative_to(m["target"])
                ]
                if not mounts or ".." in target.parts:
                    errors.append(f"{label} · нет подключения файла в Compose")
                    continue
                mount = max(mounts, key=lambda m: len(m["target"]))
                if mount["type"] == "bind" and not host_file(
                    Path(mount["source"]) / target.relative_to(mount["target"])
                ):
                    errors.append(
                        f"{label} · подключённый файл отсутствует, недоступен или пуст"
                    )
                    continue
            if (
                compose
                and path not in checked
                and not readable_file(compose, service, path)
            ):
                errors.append(
                    f"{label} недоступен или пуст. Проверьте запуск контейнера и создание файла"
                )
            checked.add(path)


def readable_file(compose, service, path):
    test = 'test -f "$1" && test -r "$1" && test -s "$1"'
    result = capture([*compose, "exec", "-T", service, "sh", "-c", test, "check", path])
    return result.returncode == 0


def validate(services, compose=None, *, rules=None, secrets=None):
    if rules is None:
        rules = contract.load()["local"]
    missing = rules.keys() - services.keys()
    errors = [f"В Compose нет сервиса {name}" for name in sorted(missing)]
    env = {name: config.get("environment") or {} for name, config in services.items()}
    for name, values in env.items():
        for key, rule in rules.get(name, {}).items():
            if (
                not rule.optional
                and not key.startswith("/")
                and not present(values.get(key))
            ):
                errors.append(
                    f"{name} · {key} отсутствует, пуст или содержит заглушку. Проверьте environment и .env"
                )
    if missing:
        return errors
    backend = env["backend"]
    if (
        present(backend.get("DJANGO_DEBUG"))
        and backend["DJANGO_DEBUG"] != "True"
        and not present(backend.get("DJANGO_SECRET_KEY"))
    ):
        errors.append(
            "backend · ключ из DJANGO_DEV_SECRET_KEY_FILE используется только при DJANGO_DEBUG=True"
        )
    check_tokens(env, errors)
    check_database(env, services, errors)
    check_ports(services, env, errors)
    check_files(services, env, rules, secrets or {}, errors, compose)
    return errors


def running_keys(compose, rules):
    # Docker возвращает только имена. Не передаём значения в аргументах процессов.
    result = capture([*compose, "ps", "-q", "--status", "running"])
    if result.returncode:
        raise CheckError("Не удалось получить список работающих контейнеров Compose.")
    ids = result.stdout.decode().split()
    required = {
        service: {
            key
            for key, rule in entries.items()
            if not rule.optional and not key.startswith("/")
        }
        for service, entries in rules.items()
        if service not in ("migrate", "cluster-init", "state-init")
    }
    seen = set()
    errors = []
    if ids:
        fmt = (
            '{{index .Config.Labels "com.docker.compose.service"}}'
            '{{range .Config.Env}} {{index (split . "=") 0}}{{end}}'
        )
        result = capture(["docker", "inspect", "--format", fmt, *ids])
        if result.returncode:
            raise CheckError("Не удалось проверить имена переменных в контейнерах.")
        for line in result.stdout.decode().splitlines():
            service, *keys = line.split()
            seen.add(service)
            for key in sorted(required.get(service, set()).difference(keys)):
                errors.append(
                    f"{service} · {key} отсутствует в работающем контейнере. Проверьте, пересоздан ли он после изменения Compose"
                )
    for service in sorted(required.keys() - seen):
        if required[service]:
            errors.append(f"{service} · нет работающего контейнера")
    return errors


def check(env_file, running, rules=None):
    if rules is None:
        rules = contract.load()["local"]
    compose = ["docker", "compose"]
    if env_file:
        if not env_file.exists() or env_file.is_dir():
            raise CheckError("Файл --env-file не найден.")
        compose += ["--env-file", str(env_file.resolve())]
    result = capture([*compose, "config", "--format", "json"])
    if result.returncode:
        # Compose может сообщить об одной переменной сразу у нескольких сервисов.
        # Текст после имени может содержать значения.
        missing = re.findall(
            rb"required variable ([A-Za-z_][A-Za-z_0-9]*) is missing a value",
            result.stderr,
        )
        if missing:
            return [
                f"Compose · задайте {key.decode()} в окружении или корневом .env"
                for key in sorted(set(missing))
            ]
        raise CheckError(
            "Не удалось разобрать Docker Compose. Проверьте плагин Compose, YAML, .env и порты "
            + ", ".join(PORTS.values())
        )
    try:
        model = json.loads(result.stdout)
        errors = validate(
            model["services"],
            compose if running else None,
            rules=rules,
            secrets=model.get("secrets"),
        )
    except (ValueError, KeyError, TypeError, AttributeError):
        raise CheckError(
            "Не удалось прочитать структуру сервисов из JSON Compose."
        ) from None
    if running:
        errors.extend(running_keys(compose, rules))
    return errors
