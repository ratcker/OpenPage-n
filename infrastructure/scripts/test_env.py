"""Регрессии проверки окружения. Для тестов не нужны кластер и репозиторий деплоя."""

import base64
import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from envcheck import ROOT, CheckError, contract, local, production

PRODUCTION = contract.load()["production"]
CANARY = "never-print-in-a-diagnostic"
SEALED = base64.b64encode(b"\x01\x00" + bytes(256 + 16)).decode()
CLI_ENV = {"PATH": os.environ["PATH"], "HOME": os.environ["HOME"]}
LOCAL_SECRETS = {
    "POSTGRES_PASSWORD": f"{CANARY}@:/?#%",
    "DJANGO_SCHEDULER_TOKEN": f"{CANARY}-django",
    **{key: f"{CANARY}-{service}" for service, key in local.CLIENTS.items()},
}


def cli(*args):
    return subprocess.run(
        [ROOT / "infrastructure/scripts/check-env", *args],
        cwd=ROOT.parent,
        text=True,
        capture_output=True,
        env=CLI_ENV | LOCAL_SECRETS,
        check=False,
    )


class LocalTests(unittest.TestCase):
    def setUp(self):
        # Не подхватываем .env разработчика.
        result = subprocess.run(
            [
                "docker",
                "compose",
                "--env-file",
                "/dev/null",
                "config",
                "--format",
                "json",
            ],
            cwd=ROOT,
            capture_output=True,
            check=True,
            env=CLI_ENV | LOCAL_SECRETS,
        )
        self.services = json.loads(result.stdout)["services"]

    def test_local_secrets_only_reach_consumers(self):
        self.assertEqual(local.validate(self.services), [])
        consumers = {
            "POSTGRES_PASSWORD": {"postgres", "migrate", "engine-api"},
            "DJANGO_SCHEDULER_TOKEN": {"backend", "deploy-scheduler"},
            **{key: {client, "engine-api"} for client, key in local.CLIENTS.items()},
        }
        for key, value in LOCAL_SECRETS.items():
            actual = {
                name
                for name, service in self.services.items()
                if value in service.get("environment", {}).values()
            }
            self.assertEqual(actual, consumers[key], key)
        self.assertNotIn(CANARY, str(self.services["migrate"]["command"]))
        self.assertNotIn(
            CANARY, self.services["engine-api"]["environment"]["ENGINE_DATABASE_URL"]
        )
        result = cli("local", "--env-file", "/dev/null")
        self.assertEqual(result.returncode, 0, result.stderr)

    def test_migration_password_mismatch(self):
        self.services["migrate"]["environment"]["PGPASSWORD"] = "different"
        errors = str(local.validate(self.services))
        self.assertIn("migrate · PGPASSWORD", errors)
        self.assertNotIn(CANARY, errors)

    def test_port_collision_and_invalid_dotenv(self):
        with tempfile.TemporaryDirectory() as folder:
            path = Path(folder) / "ports.env"
            path.write_text("OPENPAGE_PROJECTS_PORT=5173\n")
            result = cli("local", "--env-file", path)
            self.assertEqual(result.returncode, 1)
            self.assertIn("OPENPAGE_FRONTEND_PORT", result.stderr)
            self.assertIn("OPENPAGE_PROJECTS_PORT", result.stderr)
            path.write_text(f'OPENPAGE_PROJECTS_PORT="{CANARY}\n')
            result = cli("local", "--env-file", path)
            self.assertNotEqual(result.returncode, 0)
            self.assertNotIn(CANARY, result.stdout + result.stderr)

    def test_all_errors_without_values(self):
        api = self.services["engine-api"]["environment"]
        api["ENGINE_CI_TOKEN"] = api["ENGINE_SCHEDULER_TOKEN"] = CANARY
        self.services["postgres"]["environment"]["POSTGRES_PASSWORD"] = CANARY
        self.services["backend"]["environment"]["ENGINE_PLATFORM_TOKEN"] = " "
        self.services["source-watcher"]["environment"]["ENGINE_WATCHER_TOKEN"] = (
            "change-me"
        )
        self.services["ci-adapter"]["volumes"] = []
        errors = "\n".join(local.validate(self.services))
        for key in (
            "POSTGRES_PASSWORD",
            "ENGINE_PLATFORM_TOKEN",
            "ENGINE_WATCHER_TOKEN",
            "ENGINE_CI_TOKEN",
            "ENGINE_SCHEDULER_TOKEN",
            "-kubeconfig",
            "должны различаться",
        ):
            self.assertIn(key, errors)
        self.assertNotIn(CANARY, errors)

    def test_running_reports_unreadable_files(self):
        with patch.object(local, "capture") as run:
            run.return_value.returncode = 1
            run.return_value.stderr = CANARY
            errors = local.validate(self.services, ["docker", "compose"])
        self.assertEqual(len(errors), 4)
        self.assertNotIn(CANARY, str(errors))
        for call in run.call_args_list:
            self.assertEqual(call.args[0][:4], ["docker", "compose", "exec", "-T"])

    def test_stale_container(self):
        rules = {"backend": {"TEAM_SECRET": contract.Rule("secret", "TEAM_SECRET")}}
        for line, count in ((b"backend DJANGO_DEBUG", 1), (b"backend TEAM_SECRET", 0)):
            with patch.object(
                local,
                "capture",
                side_effect=[
                    subprocess.CompletedProcess("ps", 0, stdout=b"abc"),
                    subprocess.CompletedProcess("inspect", 0, stdout=line),
                ],
            ):
                errors = local.running_keys(["docker", "compose"], rules)
                self.assertEqual(len(errors), count)
                if count:
                    self.assertIn("TEAM_SECRET", errors[0])

    def test_local_key_requires_debug(self):
        self.services["backend"]["environment"]["DJANGO_DEBUG"] = "False"
        self.assertIn("DJANGO_DEV_SECRET_KEY_FILE", str(local.validate(self.services)))


class ProductionTests(unittest.TestCase):
    def setUp(self):
        self.resources = {
            ("SealedSecret", "tokens"): {
                "spec": {"encryptedData": {"ENGINE_CI_TOKEN": SEALED}}
            },
            ("ConfigMap", "config"): {
                "data": {"ENGINE_API_URL": "http://engine-api:4444"}
            },
        }
        self.ci = {
            "envFrom": [{"configMapRef": {"name": "config"}}],
            "env": [
                {
                    "name": "ENGINE_CI_TOKEN",
                    "valueFrom": {
                        "secretKeyRef": {"name": "tokens", "key": "ENGINE_CI_TOKEN"}
                    },
                }
            ],
        }

    def check_ci(self):
        return list(
            production.check_container(
                self.resources,
                "ci-adapter",
                {},
                self.ci,
                {
                    key: PRODUCTION["ci-adapter"][key]
                    for key in ("ENGINE_CI_TOKEN", "ENGINE_API_URL")
                },
            )
        )

    def test_secret_and_configmap_references(self):
        self.assertEqual(self.check_ci(), [])
        self.resources["ConfigMap", "config"]["data"]["ENGINE_API_URL"] = " "
        self.resources["SealedSecret", "tokens"]["spec"]["encryptedData"].clear()
        errors = self.check_ci()
        self.assertEqual(len(errors), 2)
        self.assertIn("ENGINE_CI_TOKEN", str(errors))
        self.assertIn("ENGINE_API_URL", str(errors))

    def test_plain_base64_is_not_a_sealed_secret(self):
        token = base64.b64encode(CANARY.encode()).decode()
        self.resources["SealedSecret", "tokens"]["spec"]["encryptedData"][
            "ENGINE_CI_TOKEN"
        ] = token
        errors = self.check_ci()
        self.assertIn("ENGINE_CI_TOKEN", errors[0])
        self.assertNotIn(token, str(errors))

    def test_plaintext_override_and_local_mode_rejected(self):
        self.ci["envFrom"].append({"secretRef": {"name": "tokens"}})
        self.ci["env"] = [
            {"name": "ENGINE_CI_TOKEN", "value": CANARY},
            {"name": "CI_LOCAL_REGISTRY", "value": CANARY},
        ]
        errors = self.check_ci()
        self.assertEqual(len(errors), 2)
        self.assertNotIn(CANARY, str(errors))

    def test_production_django_rejects_local_settings(self):
        container = {
            "env": [
                {"name": "DJANGO_DEBUG", "value": "True"},
                {"name": "DJANGO_DATABASE_ENGINE", "value": "sqlite3"},
                {
                    "name": "DJANGO_EMAIL_BACKEND",
                    "value": "django.core.mail.backends.console.EmailBackend",
                },
            ]
        }
        errors = list(
            production.check_container(
                {},
                "django-migrate",
                {},
                container,
                {
                    item["name"]: PRODUCTION["backend"][item["name"]]
                    for item in container["env"]
                },
            )
        )
        self.assertEqual(len(errors), 3)

    def test_secret_from_other_namespace_is_not_available(self):
        objects = {
            ("openpage-engine", "Deployment", "ci-adapter"): {
                "spec": {
                    "template": {
                        "spec": {"containers": [{"name": "ci-adapter", **self.ci}]}
                    }
                }
            },
            ("openpage-platform", "SealedSecret", "tokens"): self.resources[
                "SealedSecret", "tokens"
            ],
            ("openpage-engine", "ConfigMap", "config"): self.resources[
                "ConfigMap", "config"
            ],
        }
        errors = [
            e
            for e in production.validate(objects)
            if e.startswith("openpage-engine/ci-adapter")
        ]
        self.assertTrue(any("ENGINE_CI_TOKEN" in error for error in errors))

    def test_projected_files(self):
        self.resources["SealedSecret", "ssh"] = {
            "spec": {"encryptedData": {"gitops-ssh-key": SEALED}}
        }
        pod = {
            "volumes": [
                {
                    "name": "keys",
                    "projected": {
                        "sources": [
                            {
                                "secret": {
                                    "name": "ssh",
                                    "items": [{"key": "gitops-ssh-key", "path": "key"}],
                                }
                            }
                        ]
                    },
                }
            ]
        }
        files = production.mounted_files(
            self.resources,
            pod,
            {"volumeMounts": [{"name": "keys", "mountPath": "/etc/keys"}]},
            [],
        )
        env = {"GITOPS_SSH_KEY": ("/etc/keys/key", False, "GITOPS_SSH_KEY")}
        errors = list(
            production.check_files(PRODUCTION["deploy-scheduler"], env, files)
        )
        self.assertNotIn("GITOPS_SSH_KEY", str(errors))
        self.assertIn("known_hosts", str(errors))
        self.assertIn("SCHEDULER_GHCR_TOKEN_FILE", str(errors))
        self.assertIn("SCHEDULER_CLEANUP_KUBECONFIG", str(errors))

    def test_certificate_path(self):
        env = {
            "SEALED_SECRETS_CERT_PATH": ("/cert.pem", False, "SEALED_SECRETS_CERT_PATH")
        }
        files = {"/cert.pem": ("certificate", False, "sealed-secrets.pem")}
        cert = {
            "SEALED_SECRETS_CERT_PATH": PRODUCTION["backend"][
                "SEALED_SECRETS_CERT_PATH"
            ]
        }
        self.assertEqual(list(production.check_files(cert, env, files)), [])
        errors = list(production.check_files(cert, env, {}))
        self.assertIn("SEALED_SECRETS_CERT_PATH", errors[0])

    def test_missing_deploy_repository(self):
        result = cli("production", "--deploy-dir", ROOT / "missing-deploy-fixture")
        self.assertEqual(result.returncode, 2)
        self.assertIn("--deploy-dir", result.stderr)

    def test_render_error_redacted(self):
        with (
            patch.object(production, "capture") as run,
            patch.object(Path, "is_dir", return_value=True),
        ):
            run.return_value.returncode = 1
            run.return_value.stderr = CANARY
            with self.assertRaises(CheckError) as error:
                production.check(ROOT)
        self.assertNotIn(CANARY, str(error.exception))
        self.assertIn("platform/overlays/production", str(error.exception))
