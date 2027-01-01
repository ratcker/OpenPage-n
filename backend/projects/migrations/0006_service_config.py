import projects.validators
from django.db import migrations, models


class Migration(migrations.Migration):
    dependencies = [
        ('projects', '0005_deletion_requested_at'),
    ]

    operations = [
        migrations.AlterField(
            model_name='project',
            name='config',
            field=models.JSONField(
                help_text='В services укажите сервисы по техническим именам и пути к Dockerfile. Дополнительно доступны postgresql, env и secrets (Sealed Secrets). Hostname формируется из поддомена и базового домена.',
                validators=[projects.validators.validate_config],
            ),
        ),
    ]
