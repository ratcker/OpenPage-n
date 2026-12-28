"""Проверяет манифесты и готовит запрос на запись в GitOps. Запрос отправляет отдельный шаг CI."""

import base64
import json
import os
import re
import sys
from pathlib import Path

import yaml
from plan import ALL, ENGINE, PLATFORM

sys.path.insert(0, str(Path(__file__).resolve().parents[2] / "infrastructure/scripts"))
from envcheck import production  # noqa: E402

DEPLOY = "openpage-dot-rf/OpenPage-N-deploy"
LOCK = "openpage-release.json"
SHA = re.compile(r"[0-9a-f]{40}")
GROUPS = {"platform": PLATFORM, "engine": ENGINE}
# Kustomize ищет образы по именам из базовых манифестов, даже если изменился владелец пакетов.
BASE = "ghcr.io/ratcker/openpage-"
MIGRATIONS = {"backend": "django-migrate", "engine-api": "engine-migrate"}
# По этой строке узнаём секцию в уже выпущенных манифестах. Маркер должен оставаться стабильным.
MARKER = "\n# OpenPage release images\n"


def check_applications(root):
    for group in GROUPS:
        app = yaml.safe_load((root / "applications" / f"{group}.yml").read_text())
        spec = app["spec"]
        source = spec["source"]
        if (
            app["metadata"]["name"] != f"openpage-{group}"
            or source["repoURL"].lower().removesuffix(".git") != f"https://github.com/{DEPLOY.lower()}"
            or source["targetRevision"] != "main"
            or source["path"] != f"{group}/overlays/production"
        ):
            raise ValueError(f"Unexpected Argo CD source for {group}")
        auto = spec.get("syncPolicy", {}).get("automated")
        if auto is None or auto.get("enabled") is False:
            print(f"::warning::openpage-{group} may require manual sync in Argo CD")


def validate(snapshot, owner):
    if not SHA.fullmatch(snapshot["source"]) or set(snapshot["images"]) != set(ALL):
        raise ValueError("Invalid or incomplete release record")
    for component, ref in snapshot["images"].items():
        name, _, digest = ref.partition("@")
        if name != f"ghcr.io/{owner}/openpage-{component}" or not re.fullmatch("sha256:[0-9a-f]{64}", digest):
            raise ValueError(f"Untrusted image for {component}")


def promote(record, owner, source, baseline, components, digests, rollback=False):
    current = record.get("current")
    if current:
        validate(current, owner)
    if rollback:
        # Возвращаем весь предыдущий набор образов. Миграции БД при этом не откатываются.
        if not current or not record.get("previous"):
            raise ValueError("No previous digest release available")
        validate(record["previous"], owner)
        return {"current": record["previous"], "previous": current, "rolled_back_from": current["source"]}

    # При выборочном релизе остальные образы наследуем из той же версии,
    # с которой планировщик сравнивал исходники в начале CI.
    if baseline and (not current or baseline != current["source"]):
        raise ValueError("GitOps baseline changed during CI")
    if not baseline and set(components) != set(ALL):
        raise ValueError("Bootstrap requires all six images")
    if not components or sorted(components) != sorted(digests):
        raise ValueError("Published components do not match the plan")
    if record.get("rolled_back_from") == source:
        raise ValueError("Refusing to redeploy a rolled back source revision")

    images = current["images"].copy() if current else {}
    for component, digest in digests.items():
        images[component] = f"ghcr.io/{owner}/openpage-{component}@{digest}"
    target = {"source": source, "images": images}
    validate(target, owner)
    return {"current": target, "previous": current}


def workloads(group):
    for component in GROUPS[group]:
        name = f"openpage-{component}" if group == "platform" else component
        yield "Deployment", name, component, component
        if component in MIGRATIONS:
            # Задача миграции должна использовать тот же digest, что и сам сервис.
            yield "Job", MIGRATIONS[component], "migrate", component


def check_render(root, images, *, check_env=True):
    objects = production.load(root)
    for group in GROUPS:
        namespace = f"openpage-{group}"
        for kind, name, container, component in workloads(group):
            pod = objects[namespace, kind, name]["spec"]["template"]["spec"]
            actual = [c["image"] for c in pod["containers"] if c["name"] == container]
            if actual != [images[component]]:
                raise ValueError(f"Image drift in {namespace}/{name}")
    if check_env and (errors := production.validate(objects)):
        raise ValueError("\n".join(errors))


def overlay(text, components, images):
    # Сохраняем правила замены для сторонних образов, например PostgreSQL.
    prefix, marker, suffix = text.partition(MARKER)
    doc = yaml.safe_load(text)
    original = doc.get("images", [])
    managed = {BASE + c for c in components}
    rules = [item for item in original if item["name"] not in managed]
    for component in components:
        name, digest = images[component].split("@")
        rules.append({"name": BASE + component, "newName": name, "digest": digest})
    if rules == original:
        return text
    # Перезаписываем всё после маркера. Если туда добавили другие поля, остановимся.
    if marker and yaml.safe_load(suffix) != {"images": original}:
        raise ValueError("Unexpected fields in managed image section")
    if not marker and "images" in doc:
        return yaml.safe_dump(doc | {"images": rules}, sort_keys=False)
    return prefix.rstrip() + "\n" + MARKER + yaml.safe_dump({"images": rules}, sort_keys=False)


def render(root, release):
    # Сначала выявляем расхождения с прошлым релизом. Новый контракт окружения
    # проверяем только после подстановки образов в оба оверлея.
    if release["previous"]:
        check_render(root, release["previous"]["images"], check_env=False)
    files = {LOCK: json.dumps(release, sort_keys=True, indent=2) + "\n"}
    images = release["current"]["images"]
    for group, components in GROUPS.items():
        relative = f"{group}/overlays/production/kustomization.yml"
        path = root / relative
        original = path.read_text()
        updated = overlay(original, components, images)
        if updated != original:
            path.write_text(updated)
            files[relative] = updated
    check_render(root, images)
    return files


def request(files, head, title):
    # GitHub запишет все файлы одним коммитом. Если main в репозитории манифестов
    # изменился после проверки, expectedHeadOid защитит чужие правки от перезаписи.
    additions = [
        {"path": path, "contents": base64.b64encode(text.encode()).decode()}
        for path, text in files.items()
    ]
    commit = {
        "branch": {"repositoryNameWithOwner": DEPLOY, "branchName": "main"},
        "expectedHeadOid": head,
        "message": {"headline": title},
        "fileChanges": {"additions": additions},
    }
    query = "mutation($input: CreateCommitOnBranchInput!) { createCommitOnBranch(input: $input) { commit { oid } } }"
    return {"query": query, "variables": {"input": commit}}


def main():
    env = os.environ
    root, staged = Path("desired"), Path(env["RUNNER_TEMP"])
    head, owner = env["DEPLOY_HEAD"], env["GITHUB_REPOSITORY_OWNER"].lower()
    if not SHA.fullmatch(head) or env["GITHUB_REF"] != "refs/heads/main":
        raise ValueError("Expected a deployment revision and main source")
    check_applications(root)
    path = root / LOCK
    record = json.loads(path.read_text()) if path.exists() else {}
    run = f"{env['GITHUB_REPOSITORY']}/actions/runs/{env['GITHUB_RUN_ID']}"
    # Запись могла пройти до тайм-аута. При повторе того же запуска проверяем
    # результат без новой записи, иначе второй откат вернул бы отменённый релиз.
    if record.get("run") == run:
        validate(record["current"], owner)
        check_render(root, record["current"]["images"])
        (staged / LOCK).write_text(path.read_text())
        with open(env["GITHUB_OUTPUT"], "a") as out:
            print(f"existing={head}", file=out)
        return

    rollback = env["GITHUB_EVENT_NAME"] == "workflow_dispatch"
    if rollback and env["ROLLBACK_FROM"] != head:
        raise ValueError("Expected the current OpenPage-N-deploy main SHA")
    release = promote(record, owner, env["GITHUB_SHA"], env["BASELINE"],
                      json.loads(env["COMPONENTS"] or "[]"), json.loads(env["DIGESTS"] or "{}"), rollback)
    files = render(root, release | {"run": run})
    verb = "Rollback" if rollback else "Release"
    title = f"{verb} {env['GITHUB_REPOSITORY']}@{release['current']['source']} (run {env['GITHUB_RUN_ID']})"
    (staged / "request.json").write_text(json.dumps(request(files, head, title)))
    (staged / LOCK).write_text(files[LOCK])
    with open(env["GITHUB_STEP_SUMMARY"], "a") as summary:
        print(f"### {title}\n", file=summary)
        for ref in release["current"]["images"].values():
            print(f"- `{ref}`", file=summary)


if __name__ == "__main__":
    main()
