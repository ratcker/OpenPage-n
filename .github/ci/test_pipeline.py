"""Локальные проверки планировщика, команд GitHub Actions и подготовки релиза."""

import json
import os
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import plan
import release
import yaml

CI = Path(__file__).resolve().parent
ROOT = CI.parents[1]
BASE, HEAD = "a" * 40, "b" * 40
REPO, REF = "example/OpenPage-n", "refs/heads/main"
DIGEST, UPDATED = "sha256:" + "1" * 64, "sha256:" + "2" * 64


def workflow(name):
    return yaml.safe_load((CI.parent / "workflows" / f"{name}.yml").read_text())


def command(name, job, step=None):
    # Читаем команды прямо из YAML, чтобы тесты проверяли актуальный код шагов.
    steps = workflow(name)["jobs"][job]["steps"]
    return next(s["run"] for s in steps if s.get("id") == step)


class PlanTests(unittest.TestCase):
    def test_graph(self):
        for path, names in {
            "engine/engine-api/internal/ci.go": ["engine-api"],
            "engine/migrations/13.sql": ["engine-api"],
            "engine/manifest-generator/values.go": ["deploy-scheduler"],
            "engine/gitops-writer/writer.go": ["deploy-scheduler"],
            "engine/charts/openpage-app/values.yaml": ["deploy-scheduler"],
            "engine/internal/apiclient/test.go": plan.ENGINE[1:],
            "engine/internal/buildlog/log.go": ["ci-adapter", "engine-api"],
            "engine/internal/validate/validate.go": plan.ENGINE,
            "engine/go.sum": plan.ENGINE,
            "engine/.dockerignore": plan.ENGINE,
            "engine/other/package.go": plan.ENGINE,
            "frontend/package-lock.json": ["frontend"],
            "backend/config/settings.py": ["backend"],
            ".github/ci/plan.py": plan.ALL,
            "docker-compose.yml": plan.ALL,
            "README.md": [],
        }.items():
            self.assertEqual(plan.affected(path), set(names), path)

    def test_test_partners_never_published(self):
        for mode in ("pr", "branch", "release"):
            result = plan.selection(mode, {"backend/Dockerfile"})
            self.assertEqual(result["publish"], ["backend"] if mode == "release" else [])
            self.assertEqual(result["build"], [] if mode == "branch" else ["backend", "engine-api"])
            self.assertEqual("frontend" in result["verify"], mode == "release")
            self.assertIn("backend", result["verify"])

    @patch("plan.api")
    def test_exact_duplicate_only(self, api):
        args = ("push", {}, REPO, "refs/heads/feature/one&two", HEAD, "")
        api.return_value = [{"head": {"sha": HEAD, "repo": {"full_name": REPO}}}]
        self.assertEqual(plan.plan(*args)["mode"], "duplicate")
        self.assertIn("feature%2Fone%26two", api.call_args.args[0])
        api.side_effect = [[{"head": {"sha": BASE}}], {"files": []}]
        self.assertEqual(plan.plan(*args)["mode"], "branch")

    @patch("plan.api")
    def test_renamed_and_removed_files(self, api):
        api.return_value = {"files": [
            {"filename": "frontend/new", "previous_filename": "backend/old"},
            {"filename": "engine/ci-adapter/file", "status": "removed"},
        ]}
        payload = {"pull_request": {"base": {"sha": BASE}, "head": {"sha": HEAD}}}
        result = plan.plan("pull_request", payload, REPO, "refs/pull/42/merge", "merge", "")
        self.assertEqual(result["build"], ["backend", "ci-adapter", "engine-api", "frontend"])
        api.assert_called_once_with(f"repos/{REPO}/compare/{BASE}...{HEAD}")

    @patch("plan.api")
    def test_main_compares_last_release_not_last_push(self, api):
        api.return_value = {"files": [{"filename": "frontend/src/index.js"}], "status": "ahead"}
        result = plan.plan("push", {"before": "c" * 40}, REPO, REF, HEAD, BASE)
        api.assert_called_once_with(f"repos/{REPO}/compare/{BASE}...{HEAD}")
        self.assertEqual(result["publish"], ["frontend"])
        self.assertEqual(result["verify"], ["backend", "engine", "frontend"])

    @patch("plan.api")
    def test_unknown_base_and_partial_diff(self, api):
        for base, data in [
            ("", {}),
            (BASE, {"status": "ahead", "files": [{"filename": "docs/x"}] * 300}),
            (BASE, {"status": "diverged", "files": []}),
            (BASE, {"status": "ahead"}),
        ]:
            api.return_value = data
            self.assertEqual(set(plan.plan("push", {}, REPO, REF, HEAD, base)["publish"]), set(plan.ALL))


class WorkflowTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        (self.root / "candidates").mkdir()
        (self.root / "candidates/backend.tar").write_bytes(b"fixture")
        # Подменяем внешние команды через PATH. Код 5 у sleep показывает, что
        # проверка Argo CD перешла к ожиданию следующего опроса.
        for name, script in {
            "gh": 'echo "$LATEST"',
            "docker": 'touch docker-called; if [ "$2" = inspect ]; then echo "$CONFIG"; fi',
            "curl": 'echo "$STATUS"',
            "sleep": "exit 5",
        }.items():
            tool = self.root / name
            tool.write_text("#!/bin/sh\n" + script)
            tool.chmod(0o700)

    def shell(self, script, **env):
        return subprocess.run(
            ["bash", "-eo", "pipefail", "-c", script], cwd=self.root, capture_output=True,
            env=dict(PATH=f"{self.root}:{os.environ['PATH']}", GITHUB_SHA=HEAD,
                     GITHUB_OUTPUT=os.devnull, GITHUB_STEP_SUMMARY=os.devnull, **env),
        )

    def test_publication_rejects_stale_or_replaced_artifact_before_login(self):
        for latest in (HEAD, BASE):
            result = self.shell(
                (CI / "publish.sh").read_text(), LATEST=latest, GITHUB_REF=REF,
                GITHUB_EVENT_NAME="push", GITHUB_REPOSITORY=REPO, PUBLISH='["backend"]',
                CHECKSUMS=json.dumps({"backend": "0" * 64}),
            )
            self.assertNotEqual(result.returncode, 0)
            self.assertIn(b"FAILED" if latest == HEAD else b"Superseded", result.stdout)
            self.assertFalse((self.root / "docker-called").exists())

    def test_observer_requires_matching_revision_and_health(self):
        observe = command("delivery", "promote", "observe")
        for sha, health, code in [(HEAD, "Healthy", 0), (BASE, "Healthy", 5), (HEAD, "Degraded", 1)]:
            status = {"sync": {"revision": sha, "status": "Synced"}, "health": {"status": health}}
            result = self.shell(observe, REVISION=HEAD, STATUS=json.dumps({"status": status}),
                                ARGOCD_SERVER="https://example.invalid", ARGOCD_AUTH_TOKEN="fixture")
            self.assertEqual(result.returncode, code, result.stderr)

    def test_gate_requires_exact_jobs(self):
        gate = command("ci", "gate")
        planned = {"mode": "pr", "verify": '["backend"]', "build": '["backend","engine-api"]'}
        jobs = {name: {"result": "success"} for name in ("plan", "contracts", "verify", "images")}
        jobs["plan"]["outputs"] = planned
        self.assertEqual(self.shell(gate, JOBS=json.dumps(jobs)).returncode, 0)
        for job in jobs:
            for status in ("skipped", "failure", "cancelled"):
                jobs[job]["result"] = status
                self.assertNotEqual(self.shell(gate, JOBS=json.dumps(jobs)).returncode, 0, (job, status))
            jobs[job]["result"] = "success"
        planned.update(verify="[]", build="[]")
        jobs["verify"]["result"] = jobs["images"]["result"] = "skipped"
        self.assertEqual(self.shell(gate, JOBS=json.dumps(jobs)).returncode, 0)

    def test_actions_are_pinned_and_checkouts_discard_credentials(self):
        for name in ("ci", "verify", "images", "delivery"):
            config = workflow(name)
            self.assertEqual(config["permissions"], {"contents": "read"})
            for job in config["jobs"].values():
                for step in job.get("steps", []):
                    if "uses" in step:
                        self.assertRegex(step["uses"], "@[0-9a-f]{40}$")
                        if step["uses"].startswith("actions/checkout@"):
                            self.assertIs(step["with"]["persist-credentials"], False)

    def test_dependency_policy(self):
        packages = json.loads((ROOT / "frontend/package-lock.json").read_text())["packages"]
        for name, package in packages.items():
            if name:
                self.assertTrue(package.get("resolved", "").startswith("https://registry.npmjs.org/"), name)
                self.assertRegex(package.get("integrity", ""), r"^sha512-[A-Za-z0-9+/]{86}==$", name)
        for line in (ROOT / "backend/requirements.txt").read_text().splitlines():
            if line.strip() and not line.startswith("#"):
                self.assertRegex(line, r"^[a-zA-Z0-9._-]+==[0-9][a-zA-Z0-9.]*$")

    def test_runtime_policy(self):
        check = command("images", "integration", "candidates")
        config = {"User": "65532:65532", "Labels": {"org.opencontainers.image.revision": HEAD}}
        for override in ({}, {"User": ""}, {"User": "0:0"}, {"Env": ["ENGINE_CI_TOKEN=example"]},
                         {"Labels": {"org.opencontainers.image.revision": BASE}}):
            result = self.shell(check, COMPONENTS='["backend"]', CONFIG=json.dumps(config | override))
            self.assertEqual(result.returncode == 0, not override, result.stderr)


class PromotionTests(unittest.TestCase):
    def setUp(self):
        self.initial = release.promote({}, "example", BASE, "", plan.ALL, dict.fromkeys(plan.ALL, DIGEST))
        self.next = release.promote(self.initial, "example", HEAD, BASE, ["backend"], {"backend": UPDATED})

    def test_partial_promotion_and_rollback(self):
        initial, updated = self.initial["current"]["images"], self.next["current"]["images"]
        self.assertEqual([name for name in initial if initial[name] != updated[name]], ["backend"])
        reverted = release.promote(self.next, "example", HEAD, "", [], {}, rollback=True)
        self.assertEqual(reverted["current"], self.initial["current"])
        self.assertEqual(reverted["previous"], self.next["current"])
        with self.assertRaises(ValueError):
            release.promote(reverted, "example", HEAD, BASE, ["backend"], {"backend": UPDATED})
        for record, owner in [(self.initial, "example"), (self.next, "untrusted")]:
            with self.assertRaises(ValueError):
                release.promote(record, owner, HEAD, "", [], {}, rollback=True)

    def test_reject_incomplete_stale_and_mutable_images(self):
        for record, baseline, digests in [
            ({}, "", {"backend": DIGEST}),
            (self.initial, HEAD, {"backend": DIGEST}),
            (self.initial, BASE, {}),
            (self.initial, BASE, {"backend": "main"}),
            (self.initial, BASE, {"backend": DIGEST, "frontend": UPDATED}),
        ]:
            with self.assertRaises(ValueError):
                release.promote(record, "example", HEAD, baseline, ["backend"], digests)

    def test_request_pins_expected_deploy_head(self):
        payload = release.request({release.LOCK: "{}"}, HEAD, "test")["variables"]["input"]
        self.assertEqual(payload["expectedHeadOid"], HEAD)
        self.assertEqual(payload["branch"]["repositoryNameWithOwner"], release.DEPLOY)
        self.assertEqual(payload["fileChanges"]["additions"], [{"path": release.LOCK, "contents": "e30="}])

    # Kustomize запускаем по-настоящему. В минимальных манифестах нет настроек
    # окружения, для которых предусмотрены отдельные тесты инфраструктуры.
    @patch("release.production.validate", return_value=[])
    def test_real_kustomize_and_migration_drift(self, _validate):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            for group in release.GROUPS:
                directory = root / group / "overlays/production"
                directory.mkdir(parents=True)
                resources = []
                for kind, name, container, component in release.workloads(group):
                    api = "apps/v1" if kind == "Deployment" else "batch/v1"
                    resources.append(f"{name}.yml")
                    (directory / f"{name}.yml").write_text(f"""apiVersion: {api}
kind: {kind}
metadata: {{name: {name}, namespace: openpage-{group}}}
spec:
  template:
    spec:
      containers:
        - name: {container}
          image: {release.BASE}{component}:main
""")
                (directory / "kustomization.yml").write_text(yaml.safe_dump({"resources": resources}))
            for name in ("ci", "cert-manager"):
                directory = root / "infrastructure" / name
                directory.mkdir(parents=True)
                stub = f"configMapGenerator:\n- name: {name}\n  literals: [x=y]\n"
                (directory / "kustomization.yml").write_text(stub)
            self.assertEqual(len(release.render(root, self.initial)), 3)
            expected = {release.LOCK, "platform/overlays/production/kustomization.yml"}
            self.assertEqual(set(release.render(root, self.next)), expected)
            path = root / "platform/overlays/production/django-migrate.yml"
            path.write_text(path.read_text().replace("openpage-backend", "other"))
            with self.assertRaisesRegex(ValueError, "django-migrate"):
                release.check_render(root, self.next["current"]["images"])
