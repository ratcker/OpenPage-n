from copy import deepcopy
import json
import os
from pathlib import Path
import re
import subprocess
import unittest

import yaml


CHART = Path(__file__).resolve().parents[1]
HELM = os.environ.get("HELM", "helm")


class TestRender(unittest.TestCase):
    def setUp(self):
        self.values = yaml.safe_load((CHART / "tests/values-two-services.yaml").read_text())

    def helm(self, values):
        namespace = "openpage-" + values["project"]["id"].lower()
        return subprocess.run(
            [HELM, "template", "sandbox", str(CHART), "--namespace", namespace, "-f", "-"],
            input=json.dumps(values),
            text=True,
            capture_output=True,
        )

    def render(self, values):
        result = self.helm(values)
        self.assertEqual(result.returncode, 0, result.stderr)
        return [doc for doc in yaml.safe_load_all(result.stdout) if doc]

    def test_two_services(self):
        docs = self.render(self.values)
        self.assertCountEqual(
            [doc["kind"] for doc in docs],
            ["Namespace", "Deployment", "Deployment", "Service", "Service", "HTTPRoute",
             "NetworkPolicy", "NetworkPolicy", "NetworkPolicy"],
        )
        namespace, = (doc["metadata"] for doc in docs if doc["kind"] == "Namespace")
        self.assertEqual(namespace["name"], "openpage-" + self.values["project"]["id"])
        self.assertEqual(namespace["labels"]["openpage.networking/allow-gateway"], "true")
        self.assertEqual(namespace["labels"]["pod-security.kubernetes.io/enforce"], "restricted")
        self.assertNotIn("namespace", namespace)
        self.assertTrue(all(
            doc["metadata"]["namespace"] == namespace["name"]
            for doc in docs if doc["kind"] != "Namespace"
        ))
        services = {doc["metadata"]["name"]: doc["spec"] for doc in docs if doc["kind"] == "Service"}
        self.assertEqual(set(services), set(self.values["services"]))
        for doc in docs:
            if doc["kind"] != "Deployment":
                continue
            spec = doc["spec"]
            pod = spec["template"]
            container, = pod["spec"]["containers"]
            config = self.values["services"][container["name"]]
            resource_name = container["name"]
            self.assertEqual(spec["replicas"], config["replicas"])
            self.assertEqual(spec["progressDeadlineSeconds"], 600)
            self.assertEqual(spec["strategy"]["rollingUpdate"], {"maxSurge": 1, "maxUnavailable": 0})
            self.assertEqual(container["image"], config["image"])
            self.assertNotIn("DATABASE_URL", [item["name"] for item in container.get("env", [])])
            self.assertEqual(container["resources"], config["resources"])
            self.assertEqual(container.get("readinessProbe"), config.get("readinessProbe"))
            labels = spec["selector"]["matchLabels"]
            self.assertEqual(labels, pod["metadata"]["labels"])
            self.assertEqual(labels, services[resource_name]["selector"])
            self.assertEqual(labels["openpage/project-id"], self.values["project"]["id"])
            self.assertEqual(labels["app.kubernetes.io/name"], container["name"])
            self.assertEqual(pod["metadata"]["annotations"], {
                "openpage/source-sha": self.values["project"]["sourceSHA"],
                "openpage/config-revision": self.values["project"]["configRevision"],
            })
            self.assertEqual(services[resource_name]["type"], "ClusterIP")
            self.assertEqual(services[resource_name]["ports"], [{"port": config["port"], "targetPort": config["port"]}])
            self.assertTrue(pod["spec"]["securityContext"]["runAsNonRoot"])
            self.assertEqual(pod["spec"]["securityContext"]["seccompProfile"]["type"], "RuntimeDefault")
            self.assertEqual(pod["spec"]["securityContext"]["sysctls"], [
                {"name": "net.ipv4.ip_unprivileged_port_start", "value": "0"},
            ])
            self.assertFalse(pod["spec"]["automountServiceAccountToken"])
            self.assertFalse(pod["spec"]["enableServiceLinks"])
            self.assertFalse(container["securityContext"]["allowPrivilegeEscalation"])
            self.assertEqual(container["securityContext"]["capabilities"]["drop"], ["ALL"])
            if "env" in config:
                self.assertEqual({item["name"]: item["value"] for item in container["env"]}, config["env"])

        route_doc, = (doc for doc in docs if doc["kind"] == "HTTPRoute")
        self.assertEqual(route_doc["apiVersion"], "gateway.networking.k8s.io/v1")
        route = route_doc["spec"]
        self.assertEqual(route["parentRefs"], [self.values["gateway"]])
        self.assertEqual(route["hostnames"], [self.values["project"]["hostname"]])
        self.assertEqual(route["rules"], [
            {
                "matches": [{"path": {"type": "PathPrefix", "value": item["path"]}}],
                "backendRefs": [{
                    "name": item["service"],
                    "port": self.values["services"][item["service"]]["port"],
                }],
            }
            for item in self.values["routes"]
        ])

    def test_project_isolation(self):
        values = yaml.safe_load((CHART / "tests/values-stateful.yaml").read_text())
        # У frontend два маршрута, а backend и PostgreSQL доступны только внутри проекта.
        values["routes"][1]["service"] = "frontend"
        values["gateway"]["namespace"] = "public-gateway"
        docs = self.render(values)
        policies = {doc["metadata"]["name"]: doc["spec"] for doc in docs if doc["kind"] == "NetworkPolicy"}
        self.assertEqual(set(policies), {"project-internal", "gateway-frontend"})
        self.assertEqual(policies["project-internal"], {
            "podSelector": {},
            "policyTypes": ["Ingress"],
            "ingress": [{"from": [{"podSelector": {}}]}],
        })
        self.assertEqual(policies["gateway-frontend"], {
            "podSelector": {"matchLabels": {
                "app.kubernetes.io/name": "frontend",
                "openpage/project-id": values["project"]["id"],
            }},
            "policyTypes": ["Ingress"],
            "ingress": [{
                "from": [{"namespaceSelector": {"matchLabels": {"kubernetes.io/metadata.name": "public-gateway"}}}],
                "ports": [{"protocol": "TCP", "port": 80}],
            }],
        })

    def test_internal_service_and_worker(self):
        backend = self.values["services"]["backend"]
        self.values["services"] = {
            "a" * 62 + "b": backend,
            "a" * 62 + "c": {
                "image": backend["image"],
                "replicas": 0,
                "resources": backend["resources"],
            },
        }
        self.values["routes"] = []
        self.values["gateway"] = {}
        docs = self.render(self.values)
        self.assertCountEqual([doc["kind"] for doc in docs],
                              ["Namespace", "Deployment", "Deployment", "Service", "NetworkPolicy"])
        namespace, = (doc["metadata"] for doc in docs if doc["kind"] == "Namespace")
        self.assertEqual(namespace["labels"]["openpage.networking/allow-gateway"], "true")
        deployments = [doc for doc in docs if doc["kind"] == "Deployment"]
        self.assertCountEqual([doc["spec"]["replicas"] for doc in deployments], [0, 1])
        names = [doc["metadata"]["name"] for doc in deployments]
        self.assertEqual(len(set(names)), 2)
        self.assertTrue(all(re.fullmatch(r"[a-z][a-z0-9-]{0,62}", name) for name in names))
        self.values["project"]["configRevision"] = "revision-2"
        self.assertEqual(
            names,
            [doc["metadata"]["name"] for doc in self.render(self.values) if doc["kind"] == "Deployment"],
        )

    def test_invalid_route_links(self):
        route = self.values["routes"][1]
        route["service"] = "missing"
        self.assertIn("ссылается на неизвестный сервис", self.helm(self.values).stderr)
        route["service"] = "backend"
        del self.values["services"]["backend"]["port"]
        self.assertIn("укажите порт сервиса", self.helm(self.values).stderr)
        self.values["services"]["backend"]["port"] = 8000
        self.values["routes"].append({"path": "/api/", "service": "backend"})
        self.assertIn("повторяется префикс пути маршрута", self.helm(self.values).stderr)

    def test_stateful_release(self):
        values = yaml.safe_load((CHART / "tests/values-stateful.yaml").read_text())
        docs = self.render(values)
        self.assertCountEqual(
            [doc["kind"] for doc in docs],
            ["Namespace", "Deployment", "Deployment", "StatefulSet", "Service", "Service",
             "Service", "PersistentVolumeClaim", "HTTPRoute", "SealedSecret",
             "NetworkPolicy", "NetworkPolicy", "NetworkPolicy"],
        )
        namespace, = (doc["metadata"]["name"] for doc in docs if doc["kind"] == "Namespace")
        self.assertTrue(all(
            doc["metadata"]["namespace"] == namespace for doc in docs if doc["kind"] != "Namespace"
        ))
        statefulset, = (doc["spec"] for doc in docs if doc["kind"] == "StatefulSet")
        service, = (doc["spec"] for doc in docs
                    if doc["kind"] == "Service" and doc["metadata"]["name"] == statefulset["serviceName"])
        pvc, = (doc for doc in docs if doc["kind"] == "PersistentVolumeClaim")
        pod = statefulset["template"]["spec"]
        db, = pod["containers"]
        db_values = values["postgresql"]

        self.assertEqual(statefulset["replicas"], 1)
        self.assertEqual(service["clusterIP"], "None")
        self.assertEqual(service["selector"], statefulset["selector"]["matchLabels"])
        self.assertEqual(service["selector"], statefulset["template"]["metadata"]["labels"])
        self.assertNotIn("app.kubernetes.io/name", service["selector"])
        self.assertEqual(pod["volumes"], [
            {"name": "data", "persistentVolumeClaim": {"claimName": pvc["metadata"]["name"]}},
        ])
        self.assertEqual(db["volumeMounts"], [{"name": "data", "mountPath": "/var/lib/postgresql/data"}])
        self.assertEqual(pvc["spec"]["storageClassName"], db_values["storageClass"])
        self.assertEqual(pvc["spec"]["resources"]["requests"]["storage"], db_values["storageSize"])
        self.assertEqual(db["image"], db_values["image"])
        self.assertEqual(db["resources"], db_values["resources"])
        self.assertTrue(pod["securityContext"]["runAsNonRoot"])
        self.assertEqual(pod["securityContext"]["runAsUser"], 70)
        self.assertEqual(pod["securityContext"]["fsGroup"], 70)
        self.assertNotIn("sysctls", pod["securityContext"])
        self.assertFalse(db["securityContext"]["allowPrivilegeEscalation"])
        self.assertEqual(db["securityContext"]["capabilities"]["drop"], ["ALL"])

        secret, = (doc for doc in docs if doc["kind"] == "SealedSecret")
        self.assertEqual(secret["spec"]["template"]["metadata"], secret["metadata"])
        self.assertEqual(secret["spec"]["encryptedData"], values["sealedSecrets"]["db-credentials"]["encryptedData"])
        ref = {"secretKeyRef": {"name": secret["metadata"]["name"], "key": "password"}}
        self.assertIn({"name": "POSTGRES_PASSWORD", "valueFrom": ref}, db["env"])
        env = {container["name"]: container["env"] for doc in docs if doc["kind"] == "Deployment"
               for container in doc["spec"]["template"]["spec"]["containers"]}
        self.assertEqual(env["frontend"], [{"name": "API_PATH", "value": "/api"}])
        self.assertNotIn("DATABASE_URL", [item["name"] for item in db["env"]])
        self.assertIn({"name": "DB_PASSWORD", "valueFrom": ref}, env["backend"])
        self.assertIn({"name": "DB_HOST", "value": "postgresql"}, env["backend"])
        names = [item["name"] for item in env["backend"]]
        self.assertEqual(names.count("DATABASE_URL"), 1)
        url_index = names.index("DATABASE_URL")
        for key in ("DB_HOST", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"):
            self.assertLess(names.index(key), url_index)
        self.assertEqual(env["backend"][url_index]["value"],
                         "postgresql://$(DB_USER):$(DB_PASSWORD)@$(DB_HOST):$(DB_PORT)/$(DB_NAME)")
        route, = (doc["spec"] for doc in docs if doc["kind"] == "HTTPRoute")
        self.assertTrue(all(rule["backendRefs"][0]["name"] != statefulset["serviceName"] for rule in route["rules"]))
        self.assertNotIn("fixture-only-password", yaml.safe_dump(docs))

    def test_invalid_stateful_release(self):
        values = yaml.safe_load((CHART / "tests/values-stateful.yaml").read_text())
        invalid = deepcopy(values)
        invalid["postgresql"]["storageSize"] = "0Gi"
        self.assertNotEqual(self.helm(invalid).returncode, 0)

        invalid = deepcopy(values)
        invalid["sealedSecrets"]["db-credentials"]["encryptedData"]["password"] = "plaintext"
        self.assertNotEqual(self.helm(invalid).returncode, 0)

        invalid = deepcopy(values)
        invalid["postgresql"]["passwordSecretKeyRef"]["key"] = "missing"
        self.assertIn('требуется ключ "missing"', self.helm(invalid).stderr)

        invalid = deepcopy(values)
        invalid["services"]["backend"]["env"]["DB_PASSWORD"] = "plaintext"
        self.assertIn("одновременно в env и secretEnv", self.helm(invalid).stderr)

        for section in ("env", "secretEnv"):
            with self.subTest(section=section):
                invalid = deepcopy(values)
                config = invalid["services"]["backend"][section]
                config["DATABASE_URL"] = config["DB_PASSWORD"] if section == "secretEnv" else "override"
                self.assertIn("DATABASE_URL зарезервирована", self.helm(invalid).stderr)

        for section, key in (("env", "DB_PORT"), ("secretEnv", "DB_PASSWORD")):
            with self.subTest(missing=key):
                invalid = deepcopy(values)
                del invalid["services"]["backend"][section][key]
                self.assertIn(f"для DATABASE_URL требуется {key}", self.helm(invalid).stderr)

    def test_database_access_is_explicit(self):
        values = yaml.safe_load((CHART / "tests/values-stateful.yaml").read_text())
        values["services"]["backend"]["databaseAccess"] = False
        self.assertIn("без доступа к БД", self.helm(values).stderr)
        values["services"]["backend"].pop("secretEnv")
        values["services"]["backend"].pop("env")
        for doc in self.render(values):
            if doc["kind"] == "Deployment":
                container, = doc["spec"]["template"]["spec"]["containers"]
                self.assertNotIn("DATABASE_URL", [item["name"] for item in container.get("env", [])])

    def test_invalid_values(self):
        for key, invalid in [
            ("image", "ghcr.io/example/frontend:latest"),
            ("port", 0),
            ("replicas", -1),
            ("resources", {"requests": {"cpu": "100m"}}),
        ]:
            with self.subTest(key=key):
                values = deepcopy(self.values)
                values["services"]["frontend"][key] = invalid
                self.assertNotEqual(self.helm(values).returncode, 0)

        for key, invalid in [
            ("gateway", {}),
            ("routes", [{"path": "/api//v1", "service": "backend"}]),
        ]:
            with self.subTest(key=key):
                values = dict(self.values, **{key: invalid})
                self.assertNotEqual(self.helm(values).returncode, 0)

        for name in ("INVALID", "postgresql", "kubernetes", "localhost"):
            with self.subTest(name=name):
                values = dict(self.values, routes=[], services={name: self.values["services"]["frontend"]})
                self.assertNotEqual(self.helm(values).returncode, 0)
        self.values["services"]["worker"] = self.values["services"]["frontend"]
        self.assertNotEqual(self.helm(self.values).returncode, 0)


if __name__ == "__main__":
    unittest.main()
