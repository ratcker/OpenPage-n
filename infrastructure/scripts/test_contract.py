"""Проверка изменений требований без правок кода валидатора."""

import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

from envcheck import ROOT, CheckError, contract, production
from test_env import CANARY, CLI_ENV, LOCAL_SECRETS, SEALED


class ContractTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.path = self.root / "env.contract.ini"
        shutil.copy(contract.PATH, self.path)

    def add(self, section, rule):
        header = f"[{section}]\n"
        text = self.path.read_text()
        self.assertIn(header, text)
        self.path.write_text(text.replace(header, header + rule + "\n"))
        return contract.load(self.path)

    def test_strict_contract(self):
        for extra in (
            "[backend.prod]\nNEW_KEY = secret",
            "[backend.production]\nNEW_KEY = secret",
            "[source-watcher.production]\nENGINE_API_URL = optional",
            f"[source-watcher.production]\nNEW_KEY = {CANARY}",
        ):
            self.path.write_text(contract.PATH.read_text() + "\n" + extra)
            with self.assertRaises(CheckError) as error:
                contract.load(self.path)
            self.assertNotIn(CANARY, str(error.exception))

    def test_modes(self):
        rules = self.add("backend.production", "NEW_KEY = secret")
        self.assertNotIn("NEW_KEY", rules["local"]["backend"])
        self.assertIn("NEW_KEY", rules["production"]["backend"])
        self.assertNotIn("NEW_KEY", rules["production"]["engine-api"])

    def test_new_secret_from_envfrom(self):
        rules = self.add("backend", "TEAM_SIGNING_KEY = secret")
        # Проверяем только новое правило, не имитируя всё окружение Django.
        subset = {
            "TEAM_SIGNING_KEY": rules["production"]["backend"]["TEAM_SIGNING_KEY"]
        }
        keys = {}
        resources = {("SealedSecret", "keys"): {"spec": {"encryptedData": keys}}}
        container = {"envFrom": [{"secretRef": {"name": "keys"}}]}

        def check():
            return list(
                production.check_container(
                    resources, "openpage-backend", {}, container, subset
                )
            )

        self.assertIn("TEAM_SIGNING_KEY", str(check()))
        keys["TEAM_SIGNING_KEY"] = SEALED
        self.assertEqual(check(), [])
        container["env"] = [{"name": "TEAM_SIGNING_KEY", "value": CANARY}]
        errors = check()
        self.assertIn("SealedSecret", str(errors))
        self.assertNotIn(CANARY, str(errors))

    def test_new_file_secret(self):
        rules = self.add("backend.production", "TEST_FILE = secret-file signing-key")
        container = {
            "env": [{"name": "TEST_FILE", "value": "/run/key"}],
            "volumeMounts": [
                {"name": "keys", "mountPath": "/run/key", "subPath": "signing-key"}
            ],
        }
        resources = {
            ("SealedSecret", "keys"): {
                "spec": {"encryptedData": {"signing-key": SEALED}}
            }
        }
        volume = {"name": "keys", "secret": {"secretName": "keys"}}
        subset = {"TEST_FILE": rules["production"]["backend"]["TEST_FILE"]}

        def check():
            return list(
                production.check_container(
                    resources,
                    "openpage-backend",
                    {"volumes": [volume]},
                    container,
                    subset,
                )
            )

        self.assertEqual(check(), [])
        container["volumeMounts"].clear()
        self.assertIn("TEST_FILE", str(check()))


class ReferenceTests(unittest.TestCase):
    def check(self, container, pod=None, resources=None, rules=None):
        return list(
            production.check_container(
                resources or {}, "other", pod or {}, container, rules or {}
            )
        )

    def test_new_explicit_reference_without_contract(self):
        for kind in ("secretKeyRef", "configMapKeyRef"):
            ref = {"name": "keys", "key": "new-key"}
            env = {"env": [{"name": "NEW_KEY", "valueFrom": {kind: ref}}]}
            self.assertIn("new-key", str(self.check(env)))
            ref["optional"] = True
            self.assertEqual(self.check(env), [])
            errors = self.check(
                env, rules={"NEW_KEY": contract.Rule("required", "NEW_KEY")}
            )
            self.assertIn("NEW_KEY", str(errors))

    def test_missing_source_and_prefix(self):
        ref = {"name": "keys"}
        env = {"envFrom": [{"prefix": "TEAM_", "secretRef": ref}]}
        self.assertIn("keys", str(self.check(env)))
        ref["optional"] = True
        self.assertEqual(self.check(env), [])
        rules = {"TEAM_PASSWORD": contract.Rule("optional-secret", "PASSWORD")}
        resources = {
            ("SealedSecret", "keys"): {"spec": {"encryptedData": {"PASSWORD": SEALED}}}
        }
        self.assertEqual(self.check(env, resources=resources, rules=rules), [])
        env["env"] = [{"name": "TEAM_PASSWORD", "value": CANARY}]
        errors = self.check(env, rules=rules)
        self.assertIn("TEAM_PASSWORD", str(errors))
        self.assertNotIn(CANARY, str(errors))

    def test_projected_item_without_contract(self):
        ref = {"name": "keys", "items": [{"key": "unlisted", "path": "key"}]}
        pod = {
            "volumes": [{"name": "keys", "projected": {"sources": [{"secret": ref}]}}]
        }
        container = {"volumeMounts": [{"name": "keys", "mountPath": "/run/keys"}]}
        resources = {("SealedSecret", "keys"): {"spec": {"encryptedData": {}}}}
        self.assertIn("unlisted", str(self.check(container, pod, resources)))
        ref["optional"] = True
        self.assertEqual(self.check(container, pod, resources), [])

    def test_new_task_step_without_contract(self):
        step = {"name": "extra", "envFrom": [{"configMapRef": {"name": "missing-map"}}]}
        objects = {("openpage-ci", "Task", "extra-job"): {"spec": {"steps": [step]}}}
        self.assertTrue(
            any("missing-map" in error for error in production.validate(objects))
        )


class CliTests(unittest.TestCase):
    """Настоящие CLI и docker compose config. Копируем только код и публичные примеры."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name) / "platform"
        package = Path("infrastructure/scripts/envcheck")
        shutil.copytree(ROOT / package, self.root / package)
        for path in (
            "docker-compose.yml",
            "infrastructure/env.contract.ini",
            "infrastructure/scripts/check-env",
            "frontend/vite.config.js",
            "backend/config/__init__.py",
            "backend/config/settings.py",
            "engine/engine-api/main.go",
        ):
            dest = self.root / path
            dest.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(ROOT / path, dest)
        self.ini = self.root / "infrastructure/env.contract.ini"
        self.compose = self.root / "docker-compose.yml"

    def run_cli(self, mode, expected, *, env=LOCAL_SECRETS):
        result = subprocess.run(
            [self.root / "infrastructure/scripts/check-env", mode],
            cwd=self.root.parent,
            check=False,
            text=True,
            capture_output=True,
            env=CLI_ENV | env,
        )
        self.assertNotIn(CANARY, result.stdout + result.stderr)
        self.assertEqual(result.returncode, expected, result.stderr)
        return result.stderr

    def test_only_root_dotenv_supplies_engine_secrets(self):
        template = (ROOT / ".env.example").read_text()
        filled = template
        for key, value in LOCAL_SECRETS.items():
            self.assertEqual(template.count(f"\n{key}=\n"), 1, key)
            filled = filled.replace(f"\n{key}=\n", f"\n{key}='{value}'\n")
        (self.root / "engine/.env").write_text(filled)
        root_env = self.root / ".env"
        root_env.write_text(template)
        self.run_cli("local", 1, env={})
        root_env.write_text(filled)
        self.run_cli("local", 0, env={})
        for key in LOCAL_SECRETS:
            with self.subTest(key=key):
                self.assertIn(key, self.run_cli("local", 1, env={key: ""}))

    def insert_env(self, text):
        self.compose.write_text(
            self.compose.read_text().replace(
                "      DJANGO_DEBUG:", f"      {text}\n      DJANGO_DEBUG:"
            )
        )

    def test_new_requirement_end_to_end(self):
        with (self.root / "backend/config/settings.py").open("a") as settings:
            settings.write('\nTEAM_KEY = os.environ["TEAM_KEY"]\n')
        self.assertIn("TEAM_KEY", self.run_cli("contract", 1))
        self.ini.write_text(
            self.ini.read_text().replace("[backend]", "[backend]\nTEAM_KEY = secret")
        )
        self.run_cli("contract", 0)
        self.assertIn("TEAM_KEY", self.run_cli("local", 1))
        self.insert_env("TEAM_KEY: ${TEAM_KEY:-}")
        env = self.root / ".env"
        for value in ("", " ", "change-me"):
            env.write_text(f'TEAM_KEY="{value}"\n')
            self.assertIn("TEAM_KEY", self.run_cli("local", 1))
        env.write_text(f"TEAM_KEY={CANARY}\n")
        self.run_cli("local", 0)

    def test_new_reads_and_defaults(self):
        with (self.root / "engine/engine-api/main.go").open("a") as go:
            go.write(
                '\n// os.Getenv("IGNORED")\nvar setting = os.Getenv("NEW_GO_FLAG")\n'
            )
        with (self.root / "frontend/vite.config.js").open("a") as js:
            js.write("\nconst feature = process.env.VITE_NEW_FLAG || false;\n")
        errors = self.run_cli("contract", 1)
        self.assertIn("NEW_GO_FLAG", errors)
        self.assertIn("VITE_NEW_FLAG", errors)
        self.assertNotIn("IGNORED", errors)
        self.ini.write_text(
            self.ini.read_text()
            .replace("[engine-api]", "[engine-api]\nNEW_GO_FLAG = optional")
            .replace("[frontend.local]", "[frontend.local]\nVITE_NEW_FLAG = required")
        )
        self.insert_env("OTHER: ${OPTIONAL:-}")
        self.compose.write_text(
            self.compose.read_text().replace(
                "      VITE_API_PROXY_TARGET:",
                "      VITE_NEW_FLAG: ${VITE_NEW_FLAG:-off}\n      VITE_API_PROXY_TARGET:",
            )
        )
        self.run_cli("local", 0)

    def test_dotenv_does_not_inject_a_required_variable(self):
        self.ini.write_text(
            self.ini.read_text().replace(
                "[backend.local]", "[backend.local]\nTEAM_REGION = required"
            )
        )
        (self.root / ".env").write_text(f"TEAM_REGION={CANARY}\n")
        self.assertIn("TEAM_REGION", self.run_cli("local", 1))
        self.insert_env("TEAM_REGION: ${TEAM_REGION}")
        self.run_cli("local", 0)

    def test_new_compose_interpolation(self):
        self.insert_env("NEW_TOKEN: ${NEW_TOKEN:?" + CANARY + "}")
        self.assertIn("NEW_TOKEN", self.run_cli("local", 1))
        (self.root / ".env").write_text(f"NEW_TOKEN={CANARY}\n")
        self.run_cli("local", 0)

    def test_compose_file_secret(self):
        self.ini.write_text(
            self.ini.read_text().replace(
                "[backend.local]", "[backend.local]\nTEAM_FILE = secret-file"
            )
        )
        self.insert_env("TEAM_FILE: /run/secrets/signing")
        self.assertIn("TEAM_FILE", self.run_cli("local", 1))
        self.compose.write_text(
            self.compose.read_text().replace(
                "  backend:\n    pull_policy",
                "  backend:\n    secrets: [signing]\n    pull_policy",
            )
            + "\nsecrets:\n  signing:\n    file: ./signing\n"
        )
        self.assertIn("secrets.signing", self.run_cli("local", 1))
        key = self.root / "signing"
        key.touch()
        self.assertIn("secrets.signing", self.run_cli("local", 1))
        key.write_text(CANARY)
        self.run_cli("local", 0)
