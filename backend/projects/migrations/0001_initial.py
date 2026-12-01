# Создано Django 5.2.16

import uuid

import django.core.validators
import django.db.models.deletion
from django.conf import settings
from django.db import migrations, models

import projects.validators


class Migration(migrations.Migration):
    initial = True

    dependencies = [
        migrations.swappable_dependency(settings.AUTH_USER_MODEL),
    ]

    operations = [
        migrations.CreateModel(
            name='Project',
            fields=[
                (
                    'id',
                    models.UUIDField(
                        default=uuid.uuid4,
                        editable=False,
                        primary_key=True,
                        serialize=False,
                    ),
                ),
                ('name', models.CharField(max_length=255)),
                ('repo_url', models.URLField()),
                (
                    'subdomain',
                    models.CharField(
                        max_length=63,
                        unique=True,
                        validators=[
                            django.core.validators.RegexValidator(
                                '\\A[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\\Z',
                                'Укажите DNS-метку в нижнем регистре.',
                            )
                        ],
                    ),
                ),
                (
                    'config',
                    models.JSONField(
                        help_text=(
                            'Укажите services с frontend и/или backend. '
                            'Дополнительно доступны postgresql, env и secrets (Sealed Secrets). '
                            'Hostname формируется из поддомена и базового домена.'
                        ),
                        validators=[projects.validators.validate_config],
                    ),
                ),
                ('config_revision', models.PositiveIntegerField(default=1)),
                (
                    'registration_status',
                    models.CharField(
                        choices=[
                            ('pending', 'Ожидает регистрации'),
                            ('registered', 'Зарегистрирован'),
                            ('failed', 'Ошибка регистрации'),
                        ],
                        default='pending',
                        max_length=10,
                    ),
                ),
                ('enabled', models.BooleanField(default=True)),
                ('created_at', models.DateTimeField(auto_now_add=True)),
                ('updated_at', models.DateTimeField(auto_now=True)),
                (
                    'owner',
                    models.ForeignKey(
                        on_delete=django.db.models.deletion.CASCADE,
                        related_name='projects',
                        to=settings.AUTH_USER_MODEL,
                    ),
                ),
            ],
            options={
                'verbose_name': 'проект',
                'verbose_name_plural': 'проекты',
                'constraints': [
                    models.CheckConstraint(
                        condition=models.Q(('config_revision__gte', 1)),
                        name='projects_project_config_revision_positive',
                    ),
                    models.CheckConstraint(
                        condition=models.Q(
                            (
                                'registration_status__in',
                                ('pending', 'registered', 'failed'),
                            )
                        ),
                        name='projects_project_registration_status_valid',
                    ),
                    models.CheckConstraint(
                        condition=models.Q(
                            ('config__has_key', 'hostname'), _negated=True
                        ),
                        name='projects_project_config_without_hostname',
                    ),
                ],
            },
        ),
    ]
