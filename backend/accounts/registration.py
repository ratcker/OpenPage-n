import secrets

from django.conf import settings
from django.contrib.auth.hashers import check_password, make_password
from django.core.mail import send_mail
from django.db import IntegrityError, transaction
from django.utils import timezone
from rest_framework.exceptions import ValidationError

from .models import PendingRegistration, User

REGISTRATION_CODE_TTL_MINUTES = int(
    settings.REGISTRATION_CODE_TTL.total_seconds() // 60
)
REGISTRATION_RESEND_COOLDOWN_SECONDS = int(
    settings.REGISTRATION_RESEND_COOLDOWN.total_seconds()
)

EMAIL_IN_USE = "Пользователь с таким email уже существует."
ATTEMPTS_EXHAUSTED = "Превышен лимит попыток. Запросите новый код."


class EmailDeliveryError(Exception):
    pass


def _send_verification_code(email, code):
    try:
        sent = send_mail(
            subject="Код подтверждения Опенпейч",
            message=(
                f"Ваш код подтверждения Опенпейч: {code}\n\n"
                f"Код действует {REGISTRATION_CODE_TTL_MINUTES} минут.\n"
            ),
            from_email=settings.DEFAULT_FROM_EMAIL,
            recipient_list=[email],
        )
    except Exception as error:
        raise EmailDeliveryError from error

    if sent != 1:
        raise EmailDeliveryError


def _lock_pending(email):
    return PendingRegistration.objects.select_for_update().filter(email=email).first()


def _ensure_email_available(email):
    if User.objects.filter(email__iexact=email).exists():
        raise ValidationError({"email": EMAIL_IN_USE})


@transaction.atomic
def start_registration(*, email, name, password):
    pending = _lock_pending(email)
    now = timezone.now()
    if pending and pending.sent_at > now - settings.REGISTRATION_RESEND_COOLDOWN:
        raise ValidationError(
            {
                "email": f"Код уже отправлен. Запросите новый код через {REGISTRATION_RESEND_COOLDOWN_SECONDS} секунд."
            }
        )
    _ensure_email_available(email)

    code = f"{secrets.randbelow(1_000_000):06d}"
    if pending is None:
        pending = PendingRegistration(email=email)
    pending.name = name
    pending.password_hash = make_password(password)
    pending.code_hash = make_password(code)
    pending.sent_at = now
    pending.expires_at = now + settings.REGISTRATION_CODE_TTL
    pending.failed_attempts = 0
    pending.save()

    # Сбой почты откатит и новую заявку, и обновление старой.
    _send_verification_code(email, code)


def confirm_registration(*, email, code):
    with transaction.atomic():
        pending = _lock_pending(email)
        if pending is None:
            raise ValidationError(
                {"email": "Заявка на регистрацию не найдена. Запросите новый код."}
            )
        _ensure_email_available(email)
        if pending.expires_at <= timezone.now():
            raise ValidationError(
                {"code": "Срок действия кода истёк. Запросите новый код."}
            )
        if pending.failed_attempts >= settings.REGISTRATION_MAX_ATTEMPTS:
            raise ValidationError({"code": ATTEMPTS_EXHAUSTED})

        if check_password(code, pending.code_hash):
            try:
                user = User.objects.create_user_with_encoded_password(
                    email=email,
                    encoded_password=pending.password_hash,
                    name=pending.name,
                )
            except IntegrityError as error:
                raise ValidationError({"email": EMAIL_IN_USE}) from error
            pending.delete()
            return user

        pending.failed_attempts += 1
        pending.save(update_fields=["failed_attempts"])

    # Ошибка валидации внутри atomic откатила бы счётчик неверных попыток.
    if pending.failed_attempts >= settings.REGISTRATION_MAX_ATTEMPTS:
        raise ValidationError({"code": ATTEMPTS_EXHAUSTED})
    raise ValidationError({"code": "Неверный код подтверждения."})
