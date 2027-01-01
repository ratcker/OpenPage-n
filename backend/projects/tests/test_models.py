import base64
import uuid
from datetime import timedelta
from unittest.mock import patch

from django.contrib.auth import get_user_model
from django.core.exceptions import ValidationError
from django.db import IntegrityError, transaction
from django.db.models.deletion import ProtectedError
from django.test import TestCase

from projects.models import Project


class ProjectTests(TestCase):
    @classmethod
    def setUpTestData(cls):
        cls.owner = get_user_model().objects.create_user(
            email="owner@example.com", name="Владелец проекта"
        )

    def project(self, **changes):
        fields = {
            "owner": self.owner,
            "name": "Демо",
            "repo_url": "https://git.example.org/team/demo.git",
            "subdomain": "demo",
            "config": {"services": {"frontend": {"dockerfile": "web/Dockerfile"}}},
        }
        fields.update(changes)
        return Project(**fields)

    def test_project_defaults_and_timestamps(self):
        project = self.project()
        project.full_clean()
        project.save()
        project.refresh_from_db()

        self.assertIsInstance(project.pk, uuid.UUID)
        self.assertEqual(project.pk.version, 4)
        self.assertNotEqual(project.pk, self.project().pk)
        self.assertEqual(
            project.registration_status, Project.RegistrationStatus.PENDING
        )
        self.assertEqual(project.config_revision, 1)
        self.assertEqual(project.deletion_status, Project.DeletionStatus.ACTIVE)
        self.assertTrue(project.enabled)
        self.assertEqual(self.owner.projects.get(), project)

        created_at = project.created_at
        update_time = project.updated_at + timedelta(seconds=1)
        with patch("django.utils.timezone.now", return_value=update_time):
            project.name = "Новое имя"
            project.save()
        project.refresh_from_db()

        self.assertEqual(project.created_at, created_at)
        self.assertEqual(project.updated_at, update_time)

    def test_config_is_stored_in_engine_format_without_hostname(self):
        config = {
            "services": {
                "frontend": {"dockerfile": "web/Dockerfile", "port": 3000},
                "backend": {"dockerfile": "api/Dockerfile", "context": "."},
            },
            "postgresql": {"enabled": True},
            "env": {"APP_MODE": "production"},
            "secrets": {
                "API_TOKEN": base64.b64encode(b"\x01\x00" + bytes(272)).decode()
            },
        }
        project = self.project(config=config)
        project.full_clean()
        project.save()
        project.refresh_from_db()

        self.assertEqual(project.config, config)

    def test_config_accepts_null_optional_fields(self):
        project = self.project(
            config={
                "services": {
                    "backend": {
                        "dockerfile": "Dockerfile",
                        "context": None,
                        "port": None,
                    }
                },
                "postgresql": None,
                "env": None,
                "secrets": None,
            }
        )
        project.full_clean()

    def test_service_ids_are_stable_across_reloads_and_unique_to_the_project(self):
        project = self.project(
            config={
                "services": {
                    "api": {"dockerfile": "api/./Dockerfile", "port": 65535},
                    "worker": {"dockerfile": "Dockerfile"},
                }
            }
        )
        project.full_clean()
        services = project.services
        self.assertNotEqual(services["api"]["id"], services["worker"]["id"])
        self.assertEqual(services["api"]["routes"], [])
        self.assertEqual(services["api"]["context"], "api")
        self.assertIsNone(services["worker"]["port"])
        self.assertEqual(services["worker"]["context"], ".")
        self.assertNotEqual(
            services["api"]["id"],
            self.project(config=project.config).services["api"]["id"],
        )
        project.save()
        project.refresh_from_db()
        self.assertEqual(project.services, services)

    def test_service_names_and_count(self):
        service = {"dockerfile": "Dockerfile"}
        self.project(
            config={"services": {"a": service, "a" * 63: service}}
        ).full_clean()
        for name in (
            "",
            "a" * 64,
            "9web",
            "-api",
            "api-",
            "web.api",
            "web_api",
            "сайт",
            "api\n",
            "localhost",
            "postgresql",
            "kubernetes",
        ):
            with self.subTest(name=name), self.assertRaises(ValidationError):
                self.project(config={"services": {name: service}}).full_clean()
        with self.assertRaises(ValidationError):
            self.project(
                config={"services": dict.fromkeys(("api", "web", "bot"), service)}
            ).full_clean()

    def test_public_routes_are_unique_across_services(self):
        def project(routes):
            return self.project(
                config={
                    "services": {
                        "api": {
                            "dockerfile": "Dockerfile",
                            "port": 1,
                            "routes": ["/api"],
                        },
                        "web": {
                            "dockerfile": "Dockerfile",
                            "port": 1,
                            "routes": routes,
                        },
                    }
                }
            )

        project(["/", "/api/v1", "/%D0%B0", "/" + "a" * 1023]).full_clean()
        project([f"/{n}" for n in range(15)]).full_clean()
        for routes in (
            ["/api"],
            ["/api/"],
            ["/%61pi"],
            ["/auth", "/auth/"],
            [f"/{n}" for n in range(16)],
        ):
            with self.subTest(routes=routes), self.assertRaises(ValidationError):
                project(routes).full_clean()

    def test_invalid_service_options(self):
        service = {"dockerfile": "Dockerfile", "port": 8000}
        for changes in (
            {"id": "0" * 32},
            {"name": "other"},
            {"port": False},
            {"port": 0},
            {"port": None, "routes": ["/"]},
            {"database_access": True},
            {"database_access": "true"},
            {"routes": "/api"},
            {"routes": [1]},
            {"routes": None},
            {"env": {"TOKEN": "test"}},
            {"resources": {}},
        ):
            with self.subTest(changes=changes), self.assertRaises(ValidationError):
                self.project(
                    config={"services": {"bot": service | changes}}
                ).full_clean()
        for path in (
            "",
            "api",
            "//",
            "/v1//auth",
            "/.",
            "/../auth",
            "/v1/%2e.",
            "/api#foo",
            "/api?foo",
            "/api%2Fauth",
            "/%5c",
            "/%00",
            "/api%",
            "/hello world",
            "/" + "a" * 1024,
        ):
            with self.subTest(path=path), self.assertRaises(ValidationError):
                self.project(
                    config={"services": {"api": {**service, "routes": [path]}}}
                ).full_clean()

    def test_config_rejects_invalid_values(self):
        services = {"services": {"frontend": {"dockerfile": "Dockerfile"}}}
        for config in (
            {"postgresql": {"enabled": False}},
            {"services": {}},
            {"services": {"Worker": {"dockerfile": "Dockerfile"}}},
            {"services": {"frontend": {"context": "."}}},
            {"services": {"frontend": {"dockerfile": "web/../Dockerfile"}}},
            {"services": {"frontend": {"dockerfile": "Dockerfile", "context": "/web"}}},
            {"services": {"backend": {"dockerfile": "Dockerfile", "port": 65536}}},
            {"services": {"backend": {"dockerfile": "Dockerfile", "port": 80.0}}},
            {**services, "hostname": "demo.example.org"},
            {**services, "postgresql": {"enabled": "true"}},
            {**services, "env": {"APP-MODE": "dev"}},
            {**services, "secrets": {"TOKEN": None}},
            {**services, "secrets": {"TOKEN": "plaintext"}},
            {**services, "env": {"TOKEN": "dev"}, "secrets": {"TOKEN": "YQ=="}},
        ):
            with self.subTest(config=config):
                with self.assertRaises(ValidationError) as error:
                    self.project(config=config).full_clean()
                self.assertIn("config", error.exception.message_dict)

    def test_subdomain_requires_one_dns_label(self):
        for subdomain in ("demo.example.org", "-demo", "demo-", "a" * 64, "xn--a"):
            with self.subTest(subdomain=subdomain):
                with self.assertRaises(ValidationError) as error:
                    self.project(subdomain=subdomain).full_clean()
                self.assertIn("subdomain", error.exception.message_dict)

    def test_database_requires_unique_subdomain(self):
        first = self.project(subdomain="ПриМер")
        first.save()
        first.refresh_from_db()
        self.assertEqual(first.subdomain, "xn--e1afmkfd")
        other_owner = get_user_model().objects.create_user(
            email="other@example.com", name="Другой владелец"
        )
        with self.assertRaises(IntegrityError), transaction.atomic():
            self.project(owner=other_owner, subdomain="XN--E1AFMKFD").save()
        latin = self.project(owner=other_owner, subdomain="Demo")
        latin.full_clean()
        self.assertEqual(latin.subdomain, "demo")

    def test_database_allows_only_one_project_per_owner(self):
        self.project().save()
        with self.assertRaises(IntegrityError), transaction.atomic():
            self.project(subdomain="other").save()

    def test_database_rejects_invalid_registration_data(self):
        for changes in (
            {"config_revision": 0},
            {"registration_status": "unknown"},
            {"deletion_status": "unknown"},
            {"owner": None},
            {"config": {"hostname": "demo.example.org"}},
        ):
            with self.subTest(changes=changes):
                with self.assertRaises(IntegrityError), transaction.atomic():
                    self.project(**changes).save()

    def test_owner_deletion_requires_cleaned_infrastructure_and_keeps_project(self):
        project = self.project()
        project.save()
        archived = self.project(subdomain="archived", deletion_status="deleted")
        archived.save()
        owner_id = self.owner.pk
        for state in ("active", "deleting"):
            with self.subTest(state=state):
                Project.objects.filter(pk=project.pk).update(deletion_status=state)
                with self.assertRaises(ProtectedError):
                    get_user_model().objects.filter(pk=owner_id).delete()
                archived.refresh_from_db()
                self.assertEqual(archived.owner_id, owner_id)

        Project.objects.filter(pk=project.pk).update(deletion_status="deleted")
        self.owner.delete()

        self.assertEqual(Project.objects.filter(owner=None).count(), 2)
