from django.db import migrations, models


class Migration(migrations.Migration):

    dependencies = [
        ('projects', '0004_project_deletion'),
    ]

    operations = [
        migrations.AddField(
            model_name='project',
            name='deletion_requested_at',
            field=models.DateTimeField(editable=False, null=True),
        ),
    ]
