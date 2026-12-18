"""Общий контракт платформы и движка для двух способов развёртывания."""

import subprocess
from pathlib import Path

INFRASTRUCTURE = Path(__file__).resolve().parents[2]
ROOT = INFRASTRUCTURE.parent


class CheckError(Exception):
    """Только статические сообщения. Вывод внешних команд может содержать секреты."""


def capture(command):
    try:
        return subprocess.run(
            command,
            cwd=ROOT,
            stdin=subprocess.DEVNULL,
            capture_output=True,
            timeout=30,
            check=False,
        )
    except FileNotFoundError:
        raise CheckError(f"Не найдена команда {command[0]}.") from None
    except (OSError, subprocess.TimeoutExpired):
        raise CheckError(f"Не удалось выполнить {command[0]} за 30 с.") from None


def present(value):
    if not isinstance(value, str):
        return False
    text = value.strip().lower()
    return (
        bool(text)
        and text not in {"change-me", "changeme"}
        and not text.startswith(("replace-with-", "${"))
    )
