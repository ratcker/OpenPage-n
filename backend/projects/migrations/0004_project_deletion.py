# Создано Django 5.2.16

from django.conf import settings
from django.db import migrations, models

import projects.models


class Migration(migrations.Migration):
    dependencies = [
        ('projects', '0003_deployment_approval'),
        migrations.swappable_dependency(settings.AUTH_USER_MODEL),
    ]

    operations = [
        migrations.RemoveConstraint(
            model_name='project',
            name='projects_project_owner_unique',
        ),
        migrations.AddField(
            model_name='project',
            name='deletion_status',
            field=models.CharField(
                choices=[
                    ('active', 'Активен'),
                    ('deleting', 'Удаляется'),
                    ('deleted', 'Удалён'),
                ],
                default='active',
                max_length=8,
                verbose_name='Состояние удаления',
            ),
        ),
        migrations.AlterField(
            model_name='project',
            name='owner',
            field=models.ForeignKey(
                blank=True,
                null=True,
                on_delete=projects.models.protect_project_owner,
                related_name='projects',
                to=settings.AUTH_USER_MODEL,
            ),
        ),
        migrations.AddConstraint(
            model_name='project',
            constraint=models.UniqueConstraint(
                condition=models.Q(('deletion_status', 'deleted'), _negated=True),
                fields=('owner',),
                name='projects_project_current_owner_unique',
                violation_error_code='project_limit',
                violation_error_message='У пользователя уже есть проект.',
            ),
        ),
        migrations.AddConstraint(
            model_name='project',
            constraint=models.CheckConstraint(
                condition=models.Q(
                    ('deletion_status__in', ('active', 'deleting', 'deleted'))
                ),
                name='projects_project_deletion_status_valid',
            ),
        ),
        migrations.AddConstraint(
            model_name='project',
            constraint=models.CheckConstraint(
                condition=models.Q(
                    ('deletion_status', 'deleted'),
                    ('owner__isnull', False),
                    _connector='OR',
                ),
                name='projects_project_current_owner_required',
            ),
        ),
    ]
