# Создано Django 5.2.16

import re

import django.core.validators
import django.db.models.deletion
from django.conf import settings
from django.core.exceptions import ValidationError
from django.db import migrations, models

import projects.models
from projects.validators import normalize_subdomain


def normalize_existing_projects(apps, schema_editor):
    project = apps.get_model("projects", "Project")
    projects = project.objects.using(schema_editor.connection.alias)
    if (
        projects.values("owner_id")
        .annotate(total=models.Count("pk"))
        .filter(total__gt=1)
        .exists()
    ):
        raise RuntimeError(
            "У некоторых владельцев больше одного проекта. Сохраните по одному проекту перед миграцией."
        )

    seen = set()
    changes = []
    for project_id, subdomain in projects.values_list("pk", "subdomain").iterator():
        try:
            normalized = normalize_subdomain(subdomain)
        except ValidationError:
            raise RuntimeError("Найден некорректный поддомен проекта.") from None
        if normalized in seen:
            raise RuntimeError("Найдены совпадающие поддомены после нормализации IDNA.")
        seen.add(normalized)
        if normalized != subdomain:
            changes.append((project_id, normalized))
    for project_id, normalized in changes:
        projects.filter(pk=project_id).update(subdomain=normalized)


class Migration(migrations.Migration):
    dependencies = [
        ('projects', '0002_postgresql_credentials'),
        migrations.swappable_dependency(settings.AUTH_USER_MODEL),
    ]

    operations = [
        migrations.RunPython(normalize_existing_projects, migrations.RunPython.noop),
        migrations.CreateModel(
            name='DeploymentApproval',
            fields=[
                (
                    'id',
                    models.BigAutoField(
                        auto_created=True,
                        primary_key=True,
                        serialize=False,
                        verbose_name='ID',
                    ),
                ),
                (
                    'source_sha',
                    models.CharField(
                        max_length=64,
                        validators=[
                            django.core.validators.RegexValidator(
                                re.compile('\\A(?:[0-9a-f]{40}|[0-9a-f]{64})\\Z'),
                                'Укажите полный Git SHA.',
                            )
                        ],
                    ),
                ),
                ('config_revision', models.PositiveBigIntegerField()),
                ('approved_at', models.DateTimeField(auto_now_add=True)),
            ],
        ),
        migrations.AlterField(
            model_name='project',
            name='subdomain',
            field=projects.models.SubdomainField(max_length=63, unique=True),
        ),
        migrations.AddConstraint(
            model_name='project',
            constraint=models.UniqueConstraint(
                fields=('owner',), name='projects_project_owner_unique'
            ),
        ),
        migrations.AddField(
            model_name='deploymentapproval',
            name='approved_by',
            field=models.ForeignKey(
                on_delete=django.db.models.deletion.PROTECT, to=settings.AUTH_USER_MODEL
            ),
        ),
        migrations.AddField(
            model_name='deploymentapproval',
            name='project',
            field=models.ForeignKey(
                on_delete=django.db.models.deletion.CASCADE, to='projects.project'
            ),
        ),
        migrations.AddConstraint(
            model_name='deploymentapproval',
            constraint=models.UniqueConstraint(
                fields=('project', 'source_sha', 'config_revision'),
                name='projects_deployment_approval_unique',
            ),
        ),
        migrations.AddConstraint(
            model_name='deploymentapproval',
            constraint=models.CheckConstraint(
                condition=models.Q(('config_revision__gte', 1)),
                name='projects_deployment_approval_revision_positive',
            ),
        ),
    ]
