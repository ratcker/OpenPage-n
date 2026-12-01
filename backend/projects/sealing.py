import subprocess
from pathlib import Path

from django.conf import settings
from django.views.decorators.debug import sensitive_variables

from .validators import is_sealed_secret


class SecretEncryptionError(RuntimeError):
    pass


@sensitive_variables("value")
def seal_secret(project_id, secret_name, value):
    cert_path = settings.SEALED_SECRETS_CERT_PATH
    try:
        if not cert_path or not Path(cert_path).is_file():
            raise SecretEncryptionError("Укажите файл SEALED_SECRETS_CERT_PATH.")
        result = subprocess.run(
            [
                "kubeseal",
                "--raw",
                "--scope",
                "strict",
                "--cert",
                cert_path,
                "--namespace",
                f"openpage-{project_id}",
                "--name",
                secret_name,
                "--from-file=/dev/stdin",
            ],
            input=value.encode("utf-8"),
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=10,
            check=True,
        )
        ciphertext = result.stdout.decode("ascii").strip()
    except subprocess.TimeoutExpired:
        raise SecretEncryptionError("Истекло время ожидания kubeseal.") from None
    except (OSError, ValueError, subprocess.CalledProcessError):
        raise SecretEncryptionError(
            "Не удалось зашифровать секрет через kubeseal."
        ) from None
    if not is_sealed_secret(ciphertext):
        raise SecretEncryptionError("Kubeseal вернул некорректный шифротекст.")
    return ciphertext
