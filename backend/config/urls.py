from django.contrib import admin
from django.urls import include, path
from drf_spectacular.views import SpectacularAPIView, SpectacularSwaggerView

from projects.views import authorize_deployment, reconcile_deletions

admin.site.site_header = 'Опенпейч'
admin.site.site_title = 'Администрирование Опенпейч'
admin.site.index_title = 'Управление платформой'

urlpatterns = [
    path('admin/', admin.site.urls),
    path('api/', include('core.urls')),
    path('api/auth/', include('accounts.urls')),
    path('api/knowledge/', include('knowledge.urls')),
    path('api/projects/', include('projects.urls')),
    path(
        'api/internal/projects/reconcile-deletions/',
        reconcile_deletions,
        name='reconcile-deletions',
    ),
    path(
        'api/internal/deployments/authorize/',
        authorize_deployment,
        name='authorize-deployment',
    ),
    path('api/schema/', SpectacularAPIView.as_view(), name='schema'),
    path(
        'api/docs/',
        SpectacularSwaggerView.as_view(
            url_name='schema',
            template_name='drf_spectacular/swagger_ui_openpage.html',
            title='Опенпейч API — документация',
        ),
        name='swagger-ui',
    ),
]
