"""Выбирает проверки, сборки и публикации по зависимостям компонентов OpenPage."""

import json
import os
import subprocess
from pathlib import Path
from urllib.parse import urlencode

PLATFORM = ("backend", "frontend")
ENGINE = ("engine-api", "source-watcher", "ci-adapter", "deploy-scheduler")
ALL = PLATFORM + ENGINE

# Пути заданы относительно engine/. Для общей библиотеки перечисляем все образы,
# в которые она попадает, в том числе через другие пакеты.
DEPENDENTS = {
    "migrations": {"engine-api"},
    "internal/buildlog": {"ci-adapter", "engine-api"},
    "internal/apiclient": set(ENGINE) - {"engine-api"},
    "charts": {"deploy-scheduler"},
    "gitops-writer": {"deploy-scheduler"},
    "manifest-generator": {"deploy-scheduler"},
}


def affected(path):
    root, _, rest = path.partition("/")
    if root in PLATFORM:
        return {root}
    if root == "engine":
        directory = rest.partition("/")[0]
        if directory in ENGINE:
            return {directory}
        for prefix, consumers in DEPENDENTS.items():
            if rest.startswith(prefix + "/"):
                return consumers
        # Изменения go.mod, go.sum и общих файлов вне таблицы могут затронуть весь Engine.
        return set(ENGINE)
    if root == "docs" or path.endswith((".md", ".rst")) or path == ".gitignore":
        return set()
    return set(ALL)


def selection(mode, files):
    # None означает, что сравнение ненадёжно. Пустой набор означает, что изменений нет.
    changed = set(ALL) if files is None else {c for path in files for c in affected(path)}
    checks = set(ALL) if mode == "release" else changed
    stacks = checks.intersection(PLATFORM)
    if checks.intersection(ENGINE):
        stacks.add("engine")
    build = set() if mode == "branch" else changed.copy()
    if build & {"backend", "engine-api", "source-watcher"}:
        # Для проверки регистрации проекта нужны оба сервиса. В публикацию
        # попадают только изменённые компоненты из исходного набора changed.
        build.update(("engine-api", "backend"))
    return {
        "mode": mode,
        "verify": sorted(stacks),
        "build": sorted(build),
        "publish": sorted(changed) if mode == "release" else [],
    }


def api(path):
    return json.loads(subprocess.check_output(["gh", "api", path]))


def plan(event, payload, repo, ref, sha, baseline):
    mode = "release" if ref == "refs/heads/main" else "branch"
    base, head = baseline, sha
    try:
        if event == "pull_request":
            mode = "pr"
            pr = payload["pull_request"]
            base, head = pr["base"]["sha"], pr["head"]["sha"]
        elif mode == "branch":
            # Сравнение с main охватывает и те изменения ветки, чей запуск CI отменили.
            base = "main"
            branch = ref.removeprefix("refs/heads/")
            query = urlencode(dict(head=f"{repo.split('/')[0]}:{branch}", state="open", base=base))
            for pr in api(f"repos/{repo}/pulls?{query}"):
                # У открытого PR может быть устаревший SHA или одноимённая ветка в форке.
                if pr["head"]["sha"] == sha and pr["head"]["repo"]["full_name"] == repo:
                    return {"mode": "duplicate"}
        if not base or base == "0" * 40:
            return selection(mode, None)
        diff = api(f"repos/{repo}/compare/{base}...{head}")
        files = diff["files"]
        if mode == "release" and diff["status"] not in ("ahead", "identical"):
            return selection(mode, None)
        # API возвращает до 300 файлов. На границе лимита список может быть неполным.
        if isinstance(files, list) and len(files) < 300:
            paths = {f["filename"] for f in files}
            # Перенос между компонентами затрагивает и старый, и новый путь.
            paths.update(f["previous_filename"] for f in files if "previous_filename" in f)
            return selection(mode, paths)
    except (subprocess.CalledProcessError, ValueError, KeyError, TypeError):
        pass
    print("Incomplete comparison. Selecting all components.")
    return selection(mode, None)


if __name__ == "__main__":
    env = os.environ
    result = plan(
        env["GITHUB_EVENT_NAME"], json.loads(Path(env["GITHUB_EVENT_PATH"]).read_text()),
        env["GITHUB_REPOSITORY"], env["GITHUB_REF"], env["GITHUB_SHA"], env.get("BASELINE", ""),
    )
    with open(env["GITHUB_OUTPUT"], "a") as out:
        for key, value in result.items():
            print(f"{key}={value if key == 'mode' else json.dumps(value)}", file=out)
    with open(env["GITHUB_STEP_SUMMARY"], "a") as summary:
        print("### CI plan\n\n```json", json.dumps(result, indent=2), "```", sep="\n", file=summary)
