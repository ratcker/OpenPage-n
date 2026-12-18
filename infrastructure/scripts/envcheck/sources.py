"""Литеральные обращения к окружению. Код приложений не импортируем."""

import ast
import re

from . import ROOT, CheckError

GO = re.compile(
    r'(?:os\.(?:Getenv|LookupEnv)|envDefault)\s*\(\s*["`]([A-Z_][A-Z_0-9]*)["`]'
)
VITE = re.compile(r'(?:import\.meta|process)\.env(?:\.|\[\s*["\'])(VITE_[A-Z_0-9]+)')
# Пропускаем комментарии и строковые литералы в Go и JS.
SKIP = r"""//[^\n]*|/\*[\s\S]*?\*/|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|`[^`]*`"""


def python_keys(text):
    for node in ast.walk(ast.parse(text)):
        if isinstance(node, ast.Subscript) and ast.unparse(node.value) in (
            "os.environ",
            "environ",
        ):
            arg = node.slice
        elif (
            isinstance(node, ast.Call)
            and node.args
            and ast.unparse(node.func)
            in (
                "os.getenv",
                "os.environ.get",
                "getenv",
                "environ.get",
            )
        ):
            arg = node.args[0]
        else:
            continue
        if (
            isinstance(arg, ast.Constant)
            and isinstance(arg.value, str)
            and re.fullmatch(r"[A-Z_][A-Z_0-9]*", arg.value)
        ):
            yield arg.value


def reads(root):
    for package in (root / "backend").glob("*/__init__.py"):
        for path in package.parent.rglob("*.py"):
            if path.name.startswith("test") or {"tests", "migrations"} & set(
                path.relative_to(root).parts
            ):
                continue
            text = path.read_text(encoding="utf-8")
            if "environ" in text or "getenv" in text:
                for key in python_keys(text):
                    yield "backend", path, key

    frontend = root / "frontend"
    files = [frontend / "vite.config.js", *(frontend / "src").rglob("*.js*")]
    groups = {"frontend": (VITE, files)}
    for service in ("engine-api", "ci-adapter", "deploy-scheduler", "source-watcher"):
        groups[service] = GO, (root / "engine" / service).rglob("*.go")
    for service, (pattern, paths) in groups.items():
        matcher = re.compile(f"{SKIP}|{pattern.pattern}")
        for path in paths:
            if (
                ".test." in path.name
                or path.name.endswith("_test.go")
                or path.suffix not in {".js", ".jsx", ".go"}
            ):
                continue
            for match in matcher.finditer(path.read_text(encoding="utf-8")):
                if match[1]:
                    yield service, path, match[1]


def check(modes, root=ROOT):
    errors = set()
    try:
        for service, path, key in reads(root):
            if not any(key in roles.get(service, {}) for roles in modes.values()):
                errors.add(
                    f"{path.relative_to(root)} · {key} отсутствует в env.contract.ini. "
                    f"Укажите режим и тип для [{service}], включая optional для необязательных."
                )
    except (OSError, UnicodeError, SyntaxError, RecursionError):
        raise CheckError(
            "Не удалось проверить чтение окружения в исходниках приложений."
        ) from None
    return sorted(errors)
