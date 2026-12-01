import json
from uuid import UUID

from django.conf import settings
from django.core.exceptions import NON_FIELD_ERRORS
from django.core.exceptions import ValidationError as DjangoValidationError
from django.db import IntegrityError
from django.http import JsonResponse
from django.utils.crypto import constant_time_compare
from django.views.decorators.cache import never_cache
from django.views.decorators.csrf import csrf_exempt
from django.views.decorators.http import require_POST
from drf_spectacular.utils import OpenApiResponse, extend_schema
from rest_framework import status
from rest_framework.exceptions import ValidationError
from rest_framework.parsers import JSONParser
from rest_framework.permissions import IsAuthenticated
from rest_framework.response import Response
from rest_framework.views import APIView

from accounts.serializers import DetailResponseSerializer

from .engine_api import EngineAPIError, EngineRegistrationError
from .models import DeploymentApproval, Project
from .sealing import SecretEncryptionError
from .serializers import (
    ProjectConflictSerializer,
    ProjectCreateSerializer,
    ProjectRegistrationErrorSerializer,
    ProjectSerializer,
)
from .services import refresh_project_deletion, register_project
from .validators import SOURCE_SHA, is_sealed_secret

PROJECT_CONFLICTS = {
    "owner": ("project_limit", "У пользователя уже есть проект."),
    "subdomain": ("subdomain_conflict", "Этот поддомен уже занят."),
}
VALIDATION_ERROR_SCHEMA = {
    "type": "object",
    "additionalProperties": {
        "oneOf": [
            {"type": "string"},
            {"type": "array", "items": {"type": "string"}},
        ]
    },
}


def _project_conflict(field):
    code, detail = PROJECT_CONFLICTS[field]
    return Response({"code": code, "detail": detail}, status=status.HTTP_409_CONFLICT)


@extend_schema(tags=["Проекты"])
class ProjectListView(APIView):
    permission_classes = (IsAuthenticated,)
    parser_classes = (JSONParser,)

    @extend_schema(
        operation_id="projects_list",
        summary="Получить свои проекты",
        description=(
            "Возвращает текущий проект или последний удалённый, если текущего нет. "
            "build_status равен null во время и после удаления, если сборки ещё нет или Engine недоступен. "
            "domain равен null, если базовый домен Django не настроен корректно."
        ),
        responses={200: ProjectSerializer(many=True), 401: DetailResponseSerializer},
    )
    def get(self, request):
        projects = Project.objects.filter(owner=request.user)
        project = projects.exclude(
            deletion_status=Project.DeletionStatus.DELETED
        ).first()
        if project is None:
            project = projects.order_by("-updated_at", "-pk").first()
        if (
            project is not None
            and project.deletion_status == Project.DeletionStatus.DELETING
        ):
            try:
                refresh_project_deletion(project)
            except EngineAPIError:
                pass
        return Response(ProjectSerializer([project] if project else [], many=True).data)

    @extend_schema(
        operation_id="projects_create",
        summary="Зарегистрировать проект",
        description=(
            "Сохраняет зашифрованные секреты в Django и передаёт конфигурацию в Engine. "
            "Если Engine не подтвердил регистрацию, в ответе 503 есть сохранённый проект. "
            "Он доступен в списке и учитывается в лимите проектов."
        ),
        request=ProjectCreateSerializer,
        responses={
            201: ProjectSerializer,
            400: OpenApiResponse(
                VALIDATION_ERROR_SCHEMA, description="Ошибка в полях запроса."
            ),
            401: DetailResponseSerializer,
            409: OpenApiResponse(
                ProjectConflictSerializer,
                description="Занятый поддомен или исчерпан лимит проектов.",
            ),
            415: DetailResponseSerializer,
            503: OpenApiResponse(
                ProjectRegistrationErrorSerializer,
                description=(
                    "Engine не подтвердил регистрацию (project содержит сохранённую запись). "
                    "При сбое шифрования project равен null."
                ),
            ),
        },
    )
    def post(self, request):
        serializer = ProjectCreateSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        projects = Project.objects.filter(owner=request.user)
        try:
            project = register_project(owner=request.user, **serializer.validated_data)
        except DjangoValidationError as error:
            errors = getattr(error, "error_dict", {})
            if any(
                issue.code == "project_limit"
                for issue in errors.get(NON_FIELD_ERRORS, ())
            ):
                return _project_conflict("owner")
            if any(issue.code == "unique" for issue in errors.get("subdomain", ())):
                return _project_conflict("subdomain")
            detail = error.message_dict if errors else {"config": error.messages}
            raise ValidationError(detail) from None
        except IntegrityError:
            # Конкурентный запрос мог занять владельца или поддомен после проверки модели.
            if projects.exclude(
                deletion_status=Project.DeletionStatus.DELETED
            ).exists():
                return _project_conflict("owner")
            if Project.objects.filter(
                subdomain=serializer.validated_data["subdomain"]
            ).exists():
                return _project_conflict("subdomain")
            raise
        except EngineRegistrationError as error:
            project = projects.filter(pk=error.project_id).first()
            return Response(
                {
                    "code": "engine_registration_failed",
                    "detail": "Engine не подтвердил регистрацию проекта.",
                    "project": ProjectSerializer(
                        project, context={"skip_engine": True}
                    ).data
                    if project
                    else None,
                },
                status=status.HTTP_503_SERVICE_UNAVAILABLE,
            )
        except SecretEncryptionError:
            return Response(
                {
                    "code": "encryption_unavailable",
                    "detail": "Не удалось зашифровать секреты проекта.",
                    "project": None,
                },
                status=status.HTTP_503_SERVICE_UNAVAILABLE,
            )
        return Response(ProjectSerializer(project).data, status=status.HTTP_201_CREATED)


@csrf_exempt
@require_POST
@never_cache
def authorize_deployment(request):
    scheme, _, supplied_token = request.headers.get("Authorization", "").partition(" ")
    token = settings.DJANGO_SCHEDULER_TOKEN
    if (
        not token
        or scheme.lower() != "bearer"
        or not constant_time_compare(token, supplied_token)
    ):
        return JsonResponse(
            {"error": "unauthorized"},
            status=401,
            headers={"WWW-Authenticate": "Bearer"},
        )

    try:
        raw_body = request.read(4097)
        if len(raw_body) > 4096:
            raise ValueError
        body = json.loads(raw_body)
        if not isinstance(body, dict) or body.keys() != {
            "project_id",
            "source_sha",
            "config_revision",
        }:
            raise ValueError
        project_id = UUID(body["project_id"])
        sha = body["source_sha"]
        revision = body["config_revision"]
        if (
            str(project_id) != body["project_id"].lower()
            or not SOURCE_SHA.fullmatch(sha)
            or type(revision) is not int
            or not 1 <= revision < 2**63
        ):
            raise ValueError
    except (ValueError, TypeError, AttributeError, OSError, RecursionError):
        return JsonResponse({"error": "invalid deployment revision"}, status=400)

    approval = (
        DeploymentApproval.objects.select_related("project")
        .filter(
            project_id=project_id,
            project__enabled=True,
            project__deletion_status=Project.DeletionStatus.ACTIVE,
            source_sha=sha,
            config_revision=revision,
        )
        .first()
    )
    if approval is None:
        return JsonResponse({"allowed": False})

    result = {"allowed": True}
    project = approval.project
    if project.postgresql_enabled:
        if not is_sealed_secret(project.postgresql_encrypted_password):
            return JsonResponse({"allowed": False})
        result["postgresql"] = {
            "host": "postgresql",
            "port": 5432,
            "database": "app",
            "user": "app",
            "encrypted_password": project.postgresql_encrypted_password,
        }
    return JsonResponse(result)
