from django.core.exceptions import ValidationError
from drf_spectacular.utils import extend_schema_field
from rest_framework import serializers

from .engine_api import BUILD_STATUSES, project_hostname
from .models import Project
from .validators import CONFIG_VALIDATOR


def _config_schema(schema):
    # OpenAPI 3.0 описывает null через nullable. Секреты в запросе ещё открытые.
    result = {}
    for key, value in schema.items():
        if key in ("propertyNames", "contentEncoding", "pattern"):
            continue
        if key == "type" and isinstance(value, list):
            result.update(type=value[0], nullable=True)
        elif isinstance(value, dict):
            result[key] = _config_schema(value)
        else:
            result[key] = value
    return result


@extend_schema_field(_config_schema(CONFIG_VALIDATOR.schema))
class ProjectConfigField(serializers.JSONField):
    pass


class ProjectTextField(serializers.CharField):
    def to_internal_value(self, data):
        if not isinstance(data, str):
            self.fail("invalid")
        return super().to_internal_value(data)


class ProjectCreateSerializer(serializers.Serializer):
    name = ProjectTextField(max_length=Project._meta.get_field("name").max_length)
    repo_url = serializers.URLField(
        max_length=Project._meta.get_field("repo_url").max_length,
        help_text="Публичный HTTPS-адрес репозитория с путём.",
    )
    subdomain = ProjectTextField(
        help_text="Одна DNS-метка. Допускается кириллица. До 63 символов в IDNA.",
    )
    config = ProjectConfigField(
        write_only=True,
        help_text=(
            "В services укажите сервисы по техническим именам. "
            "Для публичных маршрутов требуется порт. "
            "env и secrets содержат строки с именами переменных вида APP_TOKEN. "
            "Имена не должны совпадать. secrets передаются в открытом виде."
        ),
    )


class ProjectServiceSerializer(serializers.Serializer):
    id = serializers.CharField()
    dockerfile = serializers.CharField()
    context = serializers.CharField()
    port = serializers.IntegerField(allow_null=True)
    routes = serializers.ListField(child=serializers.CharField())
    database_access = serializers.BooleanField()


class ProjectSerializer(serializers.ModelSerializer):
    services = serializers.DictField(child=ProjectServiceSerializer(), read_only=True)
    postgresql_enabled = serializers.BooleanField(read_only=True)
    subdomain = serializers.SerializerMethodField()
    domain = serializers.SerializerMethodField()
    build_status = serializers.ChoiceField(
        choices=BUILD_STATUSES, allow_null=True, read_only=True
    )

    class Meta:
        model = Project
        fields = (
            "id",
            "name",
            "repo_url",
            "subdomain",
            "domain",
            "services",
            "postgresql_enabled",
            "registration_status",
            "deletion_status",
            "build_status",
        )
        read_only_fields = fields

    def get_subdomain(self, project) -> str:
        return project.subdomain.encode("ascii").decode("idna")

    def get_domain(self, project) -> str | None:
        try:
            return project_hostname(project.subdomain)
        except ValidationError:
            return None


class ProjectConflictSerializer(serializers.Serializer):
    code = serializers.ChoiceField(choices=("project_limit", "subdomain_conflict"))
    detail = serializers.CharField()


class ProjectRegistrationErrorSerializer(serializers.Serializer):
    code = serializers.ChoiceField(
        choices=(
            "engine_registration_failed",
            "encryption_unavailable",
            "registration_unavailable",
        )
    )
    detail = serializers.CharField()
    project = ProjectSerializer(allow_null=True)


class RebuildSerializer(serializers.Serializer):
    observed_revision = serializers.IntegerField(min_value=1, max_value=2**63 - 1)
    config_revision = serializers.IntegerField(min_value=1, max_value=2**63 - 1)
    last_build_id = serializers.UUIDField(allow_null=True)
