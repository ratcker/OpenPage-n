import os
from datetime import timedelta
from pathlib import Path

from django.core.exceptions import ImproperlyConfigured

BASE_DIR = Path(__file__).resolve().parent.parent

# Основные настройки
DEBUG = os.environ.get("DJANGO_DEBUG", "False").strip().lower() in {
    "1",
    "true",
    "yes",
    "on",
}
SECRET_KEY = os.environ.get("DJANGO_SECRET_KEY")
if not SECRET_KEY:
    if not DEBUG:
        raise ImproperlyConfigured(
            "DJANGO_SECRET_KEY must be set when DJANGO_DEBUG=False."
        )
    SECRET_KEY = "dev-only-secret-key-change-me-before-production"

ALLOWED_HOSTS = [
    host.strip()
    for host in os.environ.get(
        "DJANGO_ALLOWED_HOSTS",
        "localhost,127.0.0.1",
    ).split(",")
    if host.strip()
]

# Приложения
INSTALLED_APPS = [
    "django.contrib.admin",
    "django.contrib.auth",
    "django.contrib.contenttypes",
    "django.contrib.sessions",
    "django.contrib.messages",
    "django.contrib.staticfiles",
    "rest_framework",
    "drf_spectacular",
    "core",
    "accounts",
    "knowledge",
    "rest_framework_simplejwt.token_blacklist",
]

MIDDLEWARE = [
    "django.middleware.security.SecurityMiddleware",
    "core.middleware.RequestBodyLimitMiddleware",
    "core.middleware.RequestLoggingMiddleware",
    "django.contrib.sessions.middleware.SessionMiddleware",
    "django.middleware.common.CommonMiddleware",
    "django.middleware.csrf.CsrfViewMiddleware",
    "django.contrib.auth.middleware.AuthenticationMiddleware",
    "django.contrib.messages.middleware.MessageMiddleware",
    "django.middleware.clickjacking.XFrameOptionsMiddleware",
]

ROOT_URLCONF = "config.urls"

TEMPLATES = [
    {
        "BACKEND": "django.template.backends.django.DjangoTemplates",
        "DIRS": [BASE_DIR / "templates"],
        "APP_DIRS": True,
        "OPTIONS": {
            "context_processors": [
                "django.template.context_processors.request",
                "django.contrib.auth.context_processors.auth",
                "django.contrib.messages.context_processors.messages",
            ],
        },
    },
]

WSGI_APPLICATION = "config.wsgi.application"

DATABASE_ENGINE = os.environ.get("DJANGO_DATABASE_ENGINE", "sqlite3")
if DATABASE_ENGINE == "sqlite3":
    DATABASES = {
        "default": {
            "ENGINE": "django.db.backends.sqlite3",
            "NAME": BASE_DIR / "db.sqlite3",
        }
    }
elif DATABASE_ENGINE == "postgresql":
    DATABASES = {
        "default": {
            "ENGINE": "django.db.backends.postgresql",
            "NAME": os.environ["POSTGRES_DB"],
            "USER": os.environ["POSTGRES_USER"],
            "PASSWORD": os.environ["POSTGRES_PASSWORD"],
            "HOST": os.environ["POSTGRES_HOST"],
            "PORT": os.environ.get("POSTGRES_PORT", "5432"),
        }
    }
else:
    raise ImproperlyConfigured(f"Unsupported DJANGO_DATABASE_ENGINE: {DATABASE_ENGINE}")

LANGUAGE_CODE = "ru-ru"
TIME_ZONE = "Europe/Moscow"
USE_I18N = True
USE_TZ = True

STATIC_URL = "/static/"
STATIC_ROOT = BASE_DIR / "staticfiles"

# Локальное хранилище файлов приложений
MEDIA_ROOT = BASE_DIR / "media"

# S3-compatible storage используется при заданном внутреннем endpoint.
S3_ENDPOINT_URL = os.environ.get("S3_ENDPOINT_URL", "")
S3_PUBLIC_ENDPOINT_URL = os.environ.get("S3_PUBLIC_ENDPOINT_URL", S3_ENDPOINT_URL)
S3_BUCKET_NAME = os.environ.get("S3_BUCKET_NAME", "")
S3_ACCESS_KEY_ID = os.environ.get("S3_ACCESS_KEY_ID", "")
S3_SECRET_ACCESS_KEY = os.environ.get("S3_SECRET_ACCESS_KEY", "")
S3_REGION_NAME = os.environ.get("S3_REGION_NAME", "us-east-1")
KNOWLEDGE_CONTENT_URL_TTL_SECONDS = int(
    os.environ.get("KNOWLEDGE_CONTENT_URL_TTL_SECONDS", "300")
)
KNOWLEDGE_ARTICLE_UPLOAD_TTL_SECONDS = int(
    os.environ.get("KNOWLEDGE_ARTICLE_UPLOAD_TTL_SECONDS", "86400")
)
KNOWLEDGE_BOOK_MAX_UPLOAD_BYTES = int(
    os.environ.get("KNOWLEDGE_BOOK_MAX_UPLOAD_BYTES", str(75 * 1024 * 1024))
)
if KNOWLEDGE_BOOK_MAX_UPLOAD_BYTES <= 0:
    raise ImproperlyConfigured("KNOWLEDGE_BOOK_MAX_UPLOAD_BYTES must be positive.")

# Bound request parsing independently from individual file validators.
REQUEST_MAX_JSON_BYTES = int(os.environ.get("REQUEST_MAX_JSON_BYTES", str(1024 * 1024)))
REQUEST_MAX_OTHER_BYTES = int(
    os.environ.get("REQUEST_MAX_OTHER_BYTES", str(1024 * 1024))
)
REQUEST_MAX_MULTIPART_BYTES = int(
    os.environ.get(
        "REQUEST_MAX_MULTIPART_BYTES",
        str(KNOWLEDGE_BOOK_MAX_UPLOAD_BYTES + 6 * 1024 * 1024),
    )
)
if min(
    REQUEST_MAX_JSON_BYTES,
    REQUEST_MAX_OTHER_BYTES,
    REQUEST_MAX_MULTIPART_BYTES,
) <= 0:
    raise ImproperlyConfigured("Request body limits must be positive.")
DATA_UPLOAD_MAX_MEMORY_SIZE = REQUEST_MAX_JSON_BYTES
FILE_UPLOAD_MAX_MEMORY_SIZE = 2 * 1024 * 1024
DATA_UPLOAD_MAX_NUMBER_FIELDS = 100
DATA_UPLOAD_MAX_NUMBER_FILES = 10

# Счётчики запросов хранятся в PostgreSQL и общие для всех воркеров Gunicorn.
CACHES = {
    "default": {
        "BACKEND": "django.core.cache.backends.db.DatabaseCache",
        "LOCATION": "openpage_cache",
        "KEY_PREFIX": "openpage",
        "OPTIONS": {"MAX_ENTRIES": 100_000},
    }
}

DEFAULT_AUTO_FIELD = "django.db.models.BigAutoField"

AUTH_USER_MODEL = "accounts.User"

AUTH_PASSWORD_VALIDATORS = [
    {
        "NAME": (
            "django.contrib.auth.password_validation.UserAttributeSimilarityValidator"
        ),
        "OPTIONS": {"user_attributes": ("email", "name")},
    },
    {"NAME": ("django.contrib.auth.password_validation.MinimumLengthValidator")},
    {"NAME": ("django.contrib.auth.password_validation.CommonPasswordValidator")},
    {"NAME": ("django.contrib.auth.password_validation.NumericPasswordValidator")},
]

# Email
EMAIL_BACKEND = os.environ.get(
    "DJANGO_EMAIL_BACKEND",
    "django.core.mail.backends.console.EmailBackend",
)
DEFAULT_FROM_EMAIL = os.environ.get(
    "DJANGO_DEFAULT_FROM_EMAIL",
    "Опенпейч <noreply@localhost>",
)
EMAIL_HOST = os.environ.get("DJANGO_EMAIL_HOST", "smtp.gmail.com")
EMAIL_PORT = int(os.environ.get("DJANGO_EMAIL_PORT", "587"))
EMAIL_USE_TLS = os.environ.get("DJANGO_EMAIL_USE_TLS", "True") == "True"
EMAIL_HOST_USER = os.environ.get("DJANGO_EMAIL_HOST_USER", "")
EMAIL_HOST_PASSWORD = os.environ.get("DJANGO_EMAIL_HOST_PASSWORD", "")
EMAIL_TIMEOUT = int(os.environ.get("DJANGO_EMAIL_TIMEOUT", "10"))
REGISTRATION_CODE_TTL = timedelta(
    minutes=int(os.environ.get("REGISTRATION_CODE_TTL_MINUTES", "10"))
)
REGISTRATION_RESEND_COOLDOWN = timedelta(seconds=60)
REGISTRATION_MAX_ATTEMPTS = 5

# API
REST_FRAMEWORK = {
    "DEFAULT_SCHEMA_CLASS": "drf_spectacular.openapi.AutoSchema",
    "DEFAULT_AUTHENTICATION_CLASSES": (
        "rest_framework_simplejwt.authentication.JWTAuthentication",
    ),
    "DEFAULT_THROTTLE_RATES": {
        "auth_login_ip": os.environ.get("DRF_THROTTLE_AUTH_LOGIN_IP_RATE", "30/hour"),
        "auth_login_email": os.environ.get(
            "DRF_THROTTLE_AUTH_LOGIN_EMAIL_RATE", "10/hour"
        ),
        "auth_register_ip": os.environ.get(
            "DRF_THROTTLE_AUTH_REGISTER_IP_RATE", "10/hour"
        ),
        "auth_register_email": os.environ.get(
            "DRF_THROTTLE_AUTH_REGISTER_EMAIL_RATE", "3/hour"
        ),
        "auth_email_ip": os.environ.get("DRF_THROTTLE_AUTH_EMAIL_IP_RATE", "30/hour"),
        "auth_email": os.environ.get("DRF_THROTTLE_AUTH_EMAIL_RATE", "10/hour"),
        "knowledge_book_upload": os.environ.get(
            "DRF_THROTTLE_KNOWLEDGE_BOOK_UPLOAD_RATE", "10/hour"
        ),
        "knowledge_article_image_upload": os.environ.get(
            "DRF_THROTTLE_KNOWLEDGE_ARTICLE_IMAGE_UPLOAD_RATE", "60/hour"
        ),
    },
    "NUM_PROXIES": int(os.environ.get("DRF_NUM_PROXIES", "1")),
}

SPECTACULAR_SETTINGS = {
    "TITLE": "Опенпейч API",
    "DESCRIPTION": (
        "Контракт существующего API платформы Опенпейч. Access-токен передаётся "
        "в заголовке `Authorization: Bearer <access-token>`. Refresh-токен "
        "хранится только в HttpOnly-cookie и не возвращается в JSON."
    ),
    "VERSION": "0.1.0",
    "SERVE_INCLUDE_SCHEMA": False,
    "COMPONENT_SPLIT_REQUEST": True,
    "TAGS": [
        {
            "name": "Авторизация",
            "description": "Регистрация, пользовательская сессия и профиль.",
        },
        {
            "name": "Состояние",
            "description": "Простая проверка доступности процесса API.",
        },
        {
            "name": "База знаний",
            "description": "Загрузка книг, каталог, библиотека и профиль автора.",
        },
    ],
    "SWAGGER_UI_SETTINGS": {
        "deepLinking": True,
        "displayRequestDuration": True,
        "docExpansion": "list",
        "filter": True,
        "persistAuthorization": False,
    },
    "SWAGGER_UI_FAVICON_HREF": "/static/openpage/mark.svg",
}

# JWT
SIMPLE_JWT = {
    "ACCESS_TOKEN_LIFETIME": timedelta(minutes=15),
    "REFRESH_TOKEN_LIFETIME": timedelta(days=30),
    "ROTATE_REFRESH_TOKENS": True,
    "BLACKLIST_AFTER_ROTATION": True,
    "AUTH_HEADER_TYPES": ("Bearer",),
}

SECURE_PROXY_SSL_HEADER = ("HTTP_X_FORWARDED_PROTO", "https")
SECURE_SSL_REDIRECT = not DEBUG
SECURE_HSTS_SECONDS = 31_536_000 if not DEBUG else 0
SECURE_HSTS_INCLUDE_SUBDOMAINS = False
SECURE_HSTS_PRELOAD = False
SESSION_COOKIE_SECURE = not DEBUG
CSRF_COOKIE_SECURE = not DEBUG
SECURE_CONTENT_TYPE_NOSNIFF = True
SECURE_REFERRER_POLICY = "same-origin"

LOGGING = {
    "version": 1,
    "disable_existing_loggers": False,
    "formatters": {
        "console": {
            "format": "%(asctime)s %(levelname)s [%(name)s] %(message)s",
            "datefmt": "%Y-%m-%d %H:%M:%S",
        },
    },
    "handlers": {
        "console": {
            "class": "logging.StreamHandler",
            "formatter": "console",
        },
    },
    "root": {
        "handlers": ["console"],
        "level": os.environ.get("DJANGO_LOG_LEVEL", "INFO"),
    },
    "loggers": {
        "django.request": {
            "handlers": ["console"],
            "level": "ERROR",
            "propagate": False,
        },
    },
}
