from django.urls import path

from .views import ProjectBuildsView, ProjectListView

urlpatterns = [
    path("<uuid:pk>/builds/", ProjectBuildsView.as_view(), name="project_builds"),
    path("", ProjectListView.as_view(), name="projects_list"),
]
