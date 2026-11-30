# Создано Django 5.2.16

from django.db import migrations, models

import projects.validators


class Migration(migrations.Migration):
    dependencies = [
        ('projects', '0001_initial'),
    ]

    operations = [
        migrations.AddField(
            model_name='project',
            name='postgresql_encrypted_password',
            field=models.TextField(
                blank=True,
                default='',
                editable=False,
                validators=[projects.validators.validate_encrypted_password],
            ),
        ),
        migrations.AlterField(
            model_name='project',
            name='repo_url',
            field=models.URLField(validators=[projects.validators.validate_repo_url]),
        ),
    ]
