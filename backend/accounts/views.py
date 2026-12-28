import logging

from django.conf import settings
from drf_spectacular.types import OpenApiTypes
from drf_spectacular.utils import (
    OpenApiExample,
    OpenApiParameter,
    OpenApiResponse,
    PolymorphicProxySerializer,
    extend_schema,
)
from rest_framework import status
from rest_framework.exceptions import ValidationError
from rest_framework.parsers import JSONParser
from rest_framework.permissions import AllowAny, IsAuthenticated
from rest_framework.response import Response
from rest_framework.views import APIView
from rest_framework_simplejwt.exceptions import TokenError
from rest_framework_simplejwt.tokens import RefreshToken

from core.schema import VALIDATION_ERROR_SCHEMA
from core.throttles import (
    LoginEmailThrottle,
    LoginIPThrottle,
    RegisterEmailThrottle,
    RegisterIPThrottle,
    VerificationEmailThrottle,
    VerificationIPThrottle,
)

from .models import User
from .registration import (
    REGISTRATION_CODE_TTL_MINUTES,
    REGISTRATION_RESEND_COOLDOWN_SECONDS,
    EmailDeliveryError,
    confirm_registration,
    start_registration,
)
from .serializers import (
    AuthSessionSerializer,
    DetailResponseSerializer,
    InvalidTokenErrorSerializer,
    LoginSerializer,
    RegisterSerializer,
    RegistrationAcceptedSerializer,
    UserSerializer,
    VerifyEmailSerializer,
)

logger = logging.getLogger(__name__)
REFRESH_COOKIE = "refresh_token"
REFRESH_COOKIE_PATH = "/api/auth"
REFRESH_COOKIE_SAMESITE = "Lax"
AUTH_TAG = "Авторизация"
REFRESH_COOKIE_MAX_AGE = int(
    settings.SIMPLE_JWT["REFRESH_TOKEN_LIFETIME"].total_seconds()
)


EXAMPLE_USER = {
    "id": 42,
    "email": "anna@example.test",
    "name": "Анна",
    "date_joined": "2026-08-04T09:30:00Z",
    "last_login": "2026-08-04T10:00:00Z",
}
EXAMPLE_SESSION = {
    "access": "eyJhbGciOiJIUzI1NiJ9.example-access-token",
    "user": EXAMPLE_USER,
}

REFRESH_COOKIE_DESCRIPTION = (
    "HttpOnly-cookie `refresh_token`. Она недоступна JavaScript и отправляется "
    "браузером автоматически для пути `/api/auth`. Используется `SameSite=Lax`, "
    f"`Path=/api/auth`, `Max-Age={REFRESH_COOKIE_MAX_AGE}`; `Secure` включается "
    "при `DEBUG=False`. "
    "Для cross-origin fetch браузерный клиент должен использовать "
    "`credentials: 'include'`."
)


def _refresh_cookie_parameter(*, required):
    return OpenApiParameter(
        name=REFRESH_COOKIE,
        type=OpenApiTypes.STR,
        location=OpenApiParameter.COOKIE,
        required=required,
        description=REFRESH_COOKIE_DESCRIPTION,
    )


SET_REFRESH_COOKIE_HEADER = OpenApiParameter(
    name="Set-Cookie",
    type=OpenApiTypes.STR,
    location=OpenApiParameter.HEADER,
    response=[200],
    description=(
        "Устанавливает или обновляет `refresh_token`: `HttpOnly`, "
        f"`SameSite=Lax`, `Path=/api/auth`, `Max-Age={REFRESH_COOKIE_MAX_AGE}`; "
        "`Secure` включается при `DEBUG=False`. Для cross-origin fetch нужны "
        "`credentials: 'include'`."
    ),
)
CLEAR_INVALID_REFRESH_COOKIE_HEADER = OpenApiParameter(
    name="Set-Cookie",
    type=OpenApiTypes.STR,
    location=OpenApiParameter.HEADER,
    response=[401],
    description=(
        "Удаляет переданную недействительную refresh-cookie через `Max-Age=0`. "
        "При отсутствии cookie заголовок также может отсутствовать."
    ),
)
CLEAR_LOGOUT_COOKIE_HEADER = OpenApiParameter(
    name="Set-Cookie",
    type=OpenApiTypes.STR,
    location=OpenApiParameter.HEADER,
    response=[200],
    description=(
        "Удаляет refresh-cookie через `Max-Age=0`, `Path=/api/auth` и `SameSite=Lax`."
    ),
)


def set_refresh_cookie(response, refresh):
    lifetime = settings.SIMPLE_JWT["REFRESH_TOKEN_LIFETIME"]
    response.set_cookie(
        key=REFRESH_COOKIE,
        value=str(refresh),
        max_age=int(lifetime.total_seconds()),
        httponly=True,
        secure=not settings.DEBUG,
        samesite=REFRESH_COOKIE_SAMESITE,
        path=REFRESH_COOKIE_PATH,
    )


def clear_refresh_cookie(response):
    response.delete_cookie(
        REFRESH_COOKIE,
        path=REFRESH_COOKIE_PATH,
        samesite=REFRESH_COOKIE_SAMESITE,
    )


def auth_response(user, *, event):
    refresh = RefreshToken.for_user(user)
    response = Response(
        {"access": str(refresh.access_token), "user": UserSerializer(user).data}
    )
    set_refresh_cookie(response, refresh)
    logger.info(event, extra={"user_id": user.pk})
    return response


class MeView(APIView):
    permission_classes = (IsAuthenticated,)

    @extend_schema(
        operation_id="auth_me",
        summary="Получить текущего пользователя",
        description=(
            "Возвращает пользователя, которому принадлежит access-токен из "
            "`Authorization: Bearer <access-token>`."
        ),
        tags=[AUTH_TAG],
        responses={
            200: OpenApiResponse(
                response=UserSerializer,
                description="Текущий пользователь.",
                examples=[
                    OpenApiExample(
                        "Пользователь",
                        value=EXAMPLE_USER,
                        response_only=True,
                    )
                ],
            ),
            401: OpenApiResponse(
                response=PolymorphicProxySerializer(
                    component_name="AuthenticationError",
                    serializers=[
                        DetailResponseSerializer,
                        InvalidTokenErrorSerializer,
                    ],
                    resource_type_field_name=None,
                ),
                description="Access-токен отсутствует, просрочен или недействителен.",
                examples=[
                    OpenApiExample(
                        "Токен отсутствует",
                        value={"detail": "Учетные данные не были предоставлены."},
                        response_only=True,
                    ),
                    OpenApiExample(
                        "Токен недействителен",
                        value={
                            "detail": (
                                "Данный токен недействителен для любого типа токенов"
                            ),
                            "code": "token_not_valid",
                            "messages": [
                                {
                                    "token_class": "AccessToken",
                                    "token_type": "access",
                                    "message": "Токен недействителен или просрочен",
                                }
                            ],
                        },
                        response_only=True,
                    ),
                ],
            ),
        },
    )
    def get(self, request):
        return Response(UserSerializer(request.user).data)


class PublicAuthView(APIView):
    authentication_classes = ()
    permission_classes = (AllowAny,)


class RegisterView(PublicAuthView):
    parser_classes = (JSONParser,)
    throttle_classes = (RegisterIPThrottle, RegisterEmailThrottle)

    @extend_schema(
        operation_id="auth_register",
        summary="Начать регистрацию",
        description=(
            "Проверяет данные, сохраняет незавершённую регистрацию и отправляет "
            "шестизначный код на email. Пользователь и токены на этом шаге не "
            f"создаются. Код действует {REGISTRATION_CODE_TTL_MINUTES} минут; "
            "повторная отправка разрешена через "
            f"{REGISTRATION_RESEND_COOLDOWN_SECONDS} секунд."
        ),
        tags=[AUTH_TAG],
        auth=[],
        request=RegisterSerializer,
        responses={
            202: OpenApiResponse(
                response=RegistrationAcceptedSerializer,
                description="Код подтверждения отправлен.",
                examples=[
                    OpenApiExample(
                        "Регистрация принята",
                        value={
                            "detail": "Код подтверждения отправлен на email.",
                            "email": "anna@example.test",
                        },
                        response_only=True,
                    )
                ],
            ),
            400: OpenApiResponse(
                response=VALIDATION_ERROR_SCHEMA,
                description="Ошибка данных или слишком ранняя повторная отправка.",
                examples=[
                    OpenApiExample(
                        "Пароли не совпадают",
                        value={"password_confirm": ["Пароли не совпадают."]},
                        response_only=True,
                    )
                ],
            ),
            415: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Тело запроса передано не как JSON.",
            ),
            429: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Превышен лимит регистрации или отправки писем.",
            ),
            503: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Не удалось отправить письмо.",
                examples=[
                    OpenApiExample(
                        "Почтовый сервис недоступен",
                        value={
                            "detail": (
                                "Не удалось отправить код подтверждения. "
                                "Попробуйте позже."
                            )
                        },
                        response_only=True,
                    )
                ],
            ),
        },
        examples=[
            OpenApiExample(
                "Новая регистрация",
                value={
                    "email": "anna@example.test",
                    "name": "Анна",
                    "password": "Example-password-123!",
                    "password_confirm": "Example-password-123!",
                },
                request_only=True,
            )
        ],
    )
    def post(self, request):
        serializer = RegisterSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        data = serializer.validated_data
        email = data["email"]
        try:
            start_registration(
                email=email, name=data["name"], password=data["password"]
            )
        except EmailDeliveryError:
            logger.exception("auth.email_failed")
            return Response(
                {
                    "detail": (
                        "Не удалось отправить код подтверждения. Попробуйте позже."
                    )
                },
                status=status.HTTP_503_SERVICE_UNAVAILABLE,
            )

        logger.info("auth.code_sent")
        return Response(
            {
                "detail": "Код подтверждения отправлен на email.",
                "email": email,
            },
            status=status.HTTP_202_ACCEPTED,
        )


class VerifyEmailView(PublicAuthView):
    parser_classes = (JSONParser,)
    throttle_classes = (VerificationIPThrottle, VerificationEmailThrottle)

    @extend_schema(
        operation_id="auth_verify_email",
        summary="Подтвердить email",
        description=(
            "Проверяет код незавершённой регистрации и создаёт обычного "
            "пользователя. После "
            f"{settings.REGISTRATION_MAX_ATTEMPTS} неверных попыток код "
            "блокируется. Токены и refresh-cookie не выдаются."
        ),
        tags=[AUTH_TAG],
        auth=[],
        request=VerifyEmailSerializer,
        responses={
            201: OpenApiResponse(
                response=UserSerializer,
                description="Email подтверждён, пользователь создан.",
                examples=[
                    OpenApiExample(
                        "Созданный пользователь",
                        value={**EXAMPLE_USER, "last_login": None},
                        response_only=True,
                    )
                ],
            ),
            400: OpenApiResponse(
                response=VALIDATION_ERROR_SCHEMA,
                description="Заявка или код недействительны, либо email уже занят.",
                examples=[
                    OpenApiExample(
                        "Неверный код",
                        value={"code": "Неверный код подтверждения."},
                        response_only=True,
                    )
                ],
            ),
            415: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Тело запроса передано не как JSON.",
            ),
            429: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Превышен лимит проверки кода подтверждения.",
            ),
        },
        examples=[
            OpenApiExample(
                "Код из письма",
                value={"email": "anna@example.test", "code": "123456"},
                request_only=True,
            )
        ],
    )
    def post(self, request):
        serializer = VerifyEmailSerializer(data=request.data)
        serializer.is_valid(raise_exception=True)
        try:
            user = confirm_registration(**serializer.validated_data)
        except ValidationError:
            logger.warning("auth.verification_rejected")
            raise
        logger.info("auth.registered", extra={"user_id": user.pk})
        return Response(
            UserSerializer(user).data,
            status=status.HTTP_201_CREATED,
        )


class LoginView(PublicAuthView):
    throttle_classes = (LoginIPThrottle, LoginEmailThrottle)

    @extend_schema(
        operation_id="auth_login",
        summary="Войти",
        description=(
            "Проверяет email и пароль, возвращает access-токен и пользователя, "
            "а также устанавливает HttpOnly refresh-cookie. JavaScript получает "
            "только JSON-ответ и не читает refresh-токен напрямую."
        ),
        tags=[AUTH_TAG],
        auth=[],
        request=LoginSerializer,
        parameters=[SET_REFRESH_COOKIE_HEADER],
        responses={
            200: OpenApiResponse(
                response=AuthSessionSerializer,
                description="Сессия создана.",
                examples=[
                    OpenApiExample(
                        "Успешный вход",
                        value=EXAMPLE_SESSION,
                        response_only=True,
                    )
                ],
            ),
            400: OpenApiResponse(
                response=VALIDATION_ERROR_SCHEMA,
                description="Данные отсутствуют или email и пароль не подошли.",
                examples=[
                    OpenApiExample(
                        "Неверные данные",
                        value={"non_field_errors": ["Неверный email или пароль."]},
                        response_only=True,
                    )
                ],
            ),
            415: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Неподдерживаемый Content-Type запроса.",
            ),
            429: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Превышен лимит попыток входа.",
            ),
        },
        examples=[
            OpenApiExample(
                "Данные входа",
                value={
                    "email": "anna@example.test",
                    "password": "Example-password-123!",
                },
                request_only=True,
            )
        ],
    )
    def post(self, request):
        serializer = LoginSerializer(data=request.data, context={"request": request})
        try:
            serializer.is_valid(raise_exception=True)
        except ValidationError:
            logger.warning("auth.login_rejected")
            raise
        return auth_response(serializer.validated_data["user"], event="auth.login")


class RefreshView(PublicAuthView):
    @extend_schema(
        operation_id="auth_refresh",
        summary="Обновить сессию",
        description=(
            "Читает HttpOnly refresh-cookie, блокирует использованный refresh-"
            "токен, возвращает новый access-токен и пользователя и заменяет "
            "refresh-cookie. Тело запроса не используется. Swagger UI не может "
            "задать заголовок Cookie вручную: браузер отправит cookie, полученную "
            "от login, автоматически."
        ),
        tags=[AUTH_TAG],
        auth=[],
        request=None,
        parameters=[
            _refresh_cookie_parameter(required=True),
            SET_REFRESH_COOKIE_HEADER,
            CLEAR_INVALID_REFRESH_COOKIE_HEADER,
        ],
        responses={
            200: OpenApiResponse(
                response=AuthSessionSerializer,
                description="Токены обновлены.",
                examples=[
                    OpenApiExample(
                        "Обновлённая сессия",
                        value=EXAMPLE_SESSION,
                        response_only=True,
                    )
                ],
            ),
            401: OpenApiResponse(
                response=DetailResponseSerializer,
                description=(
                    "Refresh-cookie отсутствует, недействительна, просрочена "
                    "или принадлежит неактивному пользователю."
                ),
                examples=[
                    OpenApiExample(
                        "Cookie отсутствует",
                        value={"detail": "Refresh-токен отсутствует."},
                        response_only=True,
                    )
                ],
            ),
        },
    )
    def post(self, request):
        refresh_value = request.COOKIES.get(REFRESH_COOKIE)
        if not refresh_value:
            return Response(
                {"detail": "Refresh-токен отсутствует."},
                status=status.HTTP_401_UNAUTHORIZED,
            )

        try:
            old_refresh = RefreshToken(refresh_value)
            user = User.objects.get(
                id=old_refresh["user_id"],
                is_active=True,
            )
            old_refresh.blacklist()
        except (TokenError, User.DoesNotExist, KeyError):
            logger.warning("auth.refresh_rejected")
            response = Response(
                {"detail": "Refresh-токен недействителен или истёк."},
                status=status.HTTP_401_UNAUTHORIZED,
            )
            clear_refresh_cookie(response)
            return response

        return auth_response(user, event="auth.refreshed")


class LogoutView(PublicAuthView):
    @extend_schema(
        operation_id="auth_logout",
        summary="Выйти",
        description=(
            "Если refresh-cookie содержит пригодный токен, добавляет его в "
            "blacklist. Независимо от наличия и состояния токена удаляет cookie "
            "и возвращает успешный ответ. Тело запроса игнорируется."
        ),
        tags=[AUTH_TAG],
        auth=[],
        request=None,
        parameters=[
            _refresh_cookie_parameter(required=False),
            CLEAR_LOGOUT_COOKIE_HEADER,
        ],
        responses={
            200: OpenApiResponse(
                response=DetailResponseSerializer,
                description="Локальная refresh-cookie удалена.",
                examples=[
                    OpenApiExample(
                        "Успешный выход",
                        value={"detail": "Вы вышли из аккаунта."},
                        response_only=True,
                    )
                ],
            )
        },
    )
    def post(self, request):
        refresh_value = request.COOKIES.get(REFRESH_COOKIE)

        if refresh_value:
            try:
                refresh = RefreshToken(refresh_value)
                refresh.blacklist()
                logger.info("auth.logout", extra={"user_id": refresh.get("user_id")})
            except TokenError:
                # Выход должен сработать и с недействительным токеном в cookie.
                pass

        response = Response({"detail": "Вы вышли из аккаунта."})
        clear_refresh_cookie(response)
        return response
