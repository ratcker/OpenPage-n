"""Проверка итоговых манифестов OpenPage-N-deploy. Доступ к API Kubernetes не нужен."""

import base64
import shutil
from pathlib import PurePosixPath

from . import CheckError, capture, contract, present


def load(deploy_dir):
    renderer = (
        ["kustomize", "build"]
        if shutil.which("kustomize")
        else ["kubectl", "kustomize"]
    )
    objects = {}
    errors = []
    for layer in (
        "platform/overlays/production",
        "engine/overlays/production",
        "infrastructure/ci",
        "infrastructure/cert-manager",
    ):
        path = deploy_dir / layer
        if not path.is_dir():
            errors.append(f"Не найден каталог {layer}. Проверьте --deploy-dir")
            continue
        result = capture([*renderer, str(path.resolve())])
        if result.returncode:
            errors.append(
                f"Не удалось собрать {layer}. Проверьте kustomization.yml и указанные в нём файлы"
            )
            continue
        try:
            import yaml
        except ImportError:
            raise CheckError("Нужен PyYAML из backend/requirements.txt.") from None
        try:
            for obj in yaml.safe_load_all(result.stdout):
                if obj is None:
                    continue
                meta = obj["metadata"]
                objects[meta.get("namespace", ""), obj["kind"], meta["name"]] = obj
        except (yaml.YAMLError, KeyError, TypeError, ValueError):
            errors.append(f"Некорректный манифест в {layer}")
    if errors:
        raise CheckError("\n".join(errors))
    return objects


def data(resources, secret, name):
    if secret:
        item = resources.get(("SealedSecret", name), {})
        return item.get("spec", {}).get("encryptedData") or {}
    return resources.get(("ConfigMap", name), {}).get("data") or {}


def encrypted(value):
    # Тот же формат конверта, что и в engine/internal/validate.
    if not present(value):
        return False
    try:
        raw = base64.b64decode(value, validate=True)
    except ValueError:
        return False
    key_size = int.from_bytes(raw[:2], "big")
    return key_size >= 128 and len(raw) >= 2 + key_size + 16


def valid(value, secret):
    return encrypted(value) if secret else present(value)


def environment(resources, container, errors):
    # Проверяем также ссылки, которые ещё не упоминаются в контракте приложения.
    env = {}
    invalid = set()
    for item in container.get("envFrom", []):
        secret = "secretRef" in item
        ref = item["secretRef" if secret else "configMapRef"]
        name = ref["name"]
        kind = "SealedSecret" if secret else "ConfigMap"
        if (kind, name) not in resources and not ref.get("optional"):
            errors.append(f"envFrom · не найден {kind} {name}")
        for key, value in data(resources, secret, name).items():
            env[item.get("prefix", "") + key] = (value, secret, key)
    # Явные env имеют приоритет. Отсутствующая optional-ссылка ничего не меняет.
    for item in container.get("env", []):
        name = item["name"]
        ref = item.get("valueFrom", {})
        secret = "secretKeyRef" in ref
        source = ref.get("secretKeyRef" if secret else "configMapKeyRef")
        if source:
            key = source["key"]
            values = data(resources, secret, source["name"])
            if key not in values and source.get("optional"):
                continue
            value = values.get(key)
            if not valid(value, secret):
                kind = "SealedSecret" if secret else "ConfigMap"
                invalid.add(name)
                errors.append(f"{name} · проверьте {kind} {source['name']}, ключ {key}")
        else:
            key, value = name, item.get("value")
        env[name] = (value, secret, key)
    return env, invalid


def mounted_files(resources, pod, container, errors):
    files = {}
    volumes = {v["name"]: v for v in pod.get("volumes", [])}
    for mount in container.get("volumeMounts", []):
        volume = volumes.get(mount["name"], {})
        for source in volume.get("projected", {}).get("sources", [volume]):
            secret = "secret" in source
            ref = source.get("secret" if secret else "configMap")
            if not ref:
                continue
            name = ref.get("name") or ref["secretName"]
            kind = "SealedSecret" if secret else "ConfigMap"
            if (kind, name) not in resources and not ref.get("optional"):
                errors.append(f"том {mount['name']} · не найден {kind} {name}")
                continue
            values = data(resources, secret, name)
            items = ref.get("items", [{"key": k, "path": k} for k in values])
            for item in items:
                key = item["key"]
                if key not in values and ref.get("optional"):
                    continue
                value = values.get(key)
                if not valid(value, secret):
                    errors.append(
                        f"том {mount['name']} · проверьте {kind} {name}, ключ {key}"
                    )
                path = PurePosixPath(mount["mountPath"])
                if "subPath" in mount:
                    if item["path"] != mount["subPath"]:
                        continue
                else:
                    path /= item["path"]
                files[str(path)] = (value, secret, key)
    return files


def check_files(rules, env, files):
    for setting, rule in rules.items():
        if not rule.file:
            continue
        path = setting if setting.startswith("/") else env.get(setting, (None,))[0]
        value, sealed, source = files.get(path, (None, False, None))
        if (
            source != rule.source
            or sealed != (rule.kind == "secret-file")
            or not valid(value, sealed)
        ):
            yield f"{setting} · проверьте подключение и содержимое ключа {rule.source}"


def check_container(resources, name, pod, container, rules):
    errors = []
    env, invalid = environment(resources, container, errors)
    files = mounted_files(resources, pod, container, errors)
    yield from errors
    for key, rule in rules.items():
        if key in invalid or key.startswith("/") or rule.kind == "optional":
            continue
        if rule.optional and key not in env:
            continue
        value, sealed, source = env.get(key, (None, False, None))
        if rule.kind in ("secret", "optional-secret") and (
            not sealed or source != rule.source
        ):
            yield f"{key} · проверьте ссылку на SealedSecret и ключ encryptedData.{rule.source}"
        elif not valid(value, sealed):
            if sealed:
                yield f"{key} · проверьте encryptedData.{source} в SealedSecret"
            else:
                yield f"{key} · переменная отсутствует, пуста или содержит заглушку"
    if name in ("openpage-backend", "django-migrate"):
        for key, expected in (
            ("DJANGO_DEBUG", "False"),
            ("DJANGO_DATABASE_ENGINE", "postgresql"),
            ("DJANGO_EMAIL_BACKEND", "django.core.mail.backends.smtp.EmailBackend"),
        ):
            if key in env and present(env[key][0]) and env[key][0] != expected:
                yield f"{key} · для production ожидается {expected}"
    for key in (
        "CI_LOCAL_REGISTRY",
        "SCHEDULER_LOCAL_KUBECONFIG",
        "DJANGO_DEV_SECRET_KEY_FILE",
    ):
        if key in env and env[key][0]:
            yield f"{key} · локальная настройка включена в production"
    # Миграция читает те же настройки Django, но не использует сертификат проектов.
    if name == "django-migrate":
        rules = {k: r for k, r in rules.items() if k != "SEALED_SECRETS_CERT_PATH"}
    yield from check_files(rules, env, files)


def validate(objects, rules=None):
    if rules is None:
        rules = contract.load()["production"]
    errors = []
    for namespace, checks in contract.WORKLOADS.items():
        resources = {
            (k, n): obj for (ns, k, n), obj in objects.items() if ns == namespace
        }
        expected = {(k, n, c): service for k, n, c, service in checks}
        for (kind, name), obj in resources.items():
            if kind not in {
                "Deployment",
                "Job",
                "CronJob",
                "StatefulSet",
                "DaemonSet",
                "Task",
                "Pod",
            }:
                continue
            spec = obj["spec"]
            spec = spec.get("jobTemplate", {}).get("spec", spec)
            pod = spec.get("template", {}).get("spec", spec)
            containers = pod.get("steps" if kind == "Task" else "containers", [])
            for container in containers + pod.get("initContainers", []):
                target = container["name"]
                service = expected.pop((kind, name, target), None)
                label = f"{namespace}/{name} · {target}"
                errors.extend(
                    f"{label} · {error}"
                    for error in check_container(
                        resources, name, pod, container, rules.get(service, {})
                    )
                )
        for kind, name, target in expected:
            errors.append(
                f"{namespace}/{name} · {target} · не найден {kind} или контейнер"
            )

    # Ссылки DNS-провайдера находятся в ClusterIssuer, вне PodSpec.
    refs = {("regru-api-creds", "login"), ("regru-api-creds", "password")}
    for (_, kind, _), obj in objects.items():
        if kind == "ClusterIssuer":
            for solver in obj["spec"].get("acme", {}).get("solvers", []):
                config = solver.get("dns01", {}).get("webhook", {}).get("config", {})
                for field, ref in config.items():
                    if field.endswith("Ref") and isinstance(ref, dict):
                        refs.add((ref["name"], ref["key"]))
    for name, key in sorted(refs):
        secret = objects.get(("cert-manager", "SealedSecret", name), {})
        if not encrypted((secret.get("spec", {}).get("encryptedData") or {}).get(key)):
            errors.append(f"cert-manager/{name} · отсутствует зашифрованный ключ {key}")
    return errors


def check(deploy_dir, rules=None):
    try:
        return validate(load(deploy_dir), rules)
    except (KeyError, TypeError, AttributeError, ValueError):
        raise CheckError(
            "Проверьте структуру env, envFrom, volumes и источников ключей в манифестах."
        ) from None
