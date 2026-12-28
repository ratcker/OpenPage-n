#!/usr/bin/env bash
# Контейнеры общаются по внутренней сети Docker. Порты хоста, .env и kubeconfig не нужны.
set -euo pipefail

tag=${IMAGE_TAG:?}
network=$(docker network create --internal "op-ci-$(openssl rand -hex 8)")
containers=()
cleanup() {
  local id
  for id in "${containers[@]}"; do
    docker rm -fv "$id" >/dev/null || true
  done
  docker network rm "$network" >/dev/null
}
trap cleanup EXIT
# ready и docker exec обращаются к последнему запущенному контейнеру по переменной id.
start() {
  id=$(docker run -d --network "$network" "$@")
  containers+=("$id")
}
ready() {
  for _ in {1..40}; do
    if docker exec "$id" "$@" >/dev/null 2>&1; then return; fi
    sleep 1
  done
  echo "Readiness check failed for $id" >&2
  docker logs --tail 30 "$id" >&2
  return 1
}
has() { [[ " $components " == *" $1 "* ]]; }
components="$*"
# Проверяем именно загруженные архивы. Если образа нет, Docker должен завершиться с ошибкой.
isolated=(--pull=never --security-opt=no-new-privileges --cap-drop=ALL)

if has frontend; then
  # У бинарного файла Caddy задана cap_net_bind_service. Без неё ядро блокирует запуск.
  start "${isolated[@]}" --cap-add=NET_BIND_SERVICE "openpage-ci-frontend:$tag"
  ready wget -qO- http://127.0.0.1:8080/
  # Маршрут приложения должен вернуть index.html, а отсутствующий модуль — ошибку.
  docker exec "$id" wget -qO- http://127.0.0.1:8080/projects | grep 'id="root"'
  if docker exec "$id" wget -qO- http://127.0.0.1:8080/assets/missing.js; then
    echo 'Missing asset unexpectedly returned HTTP 200' >&2
    exit 1
  fi
fi
for component in ci-adapter deploy-scheduler; do
  if has "$component"; then
    docker run --rm --network none "${isolated[@]}" "openpage-ci-$component:$tag" -help
  fi
done
if has deploy-scheduler; then
  docker run --rm --network none "${isolated[@]}" --entrypoint helm \
    "openpage-ci-deploy-scheduler:$tag" show chart /charts/openpage-app
fi
if ! has engine-api; then exit 0; fi

# Один временный PostgreSQL обслуживает две отдельные БД со своими миграциями.
start --network-alias pg --tmpfs /var/lib/postgresql/data \
  -e POSTGRES_PASSWORD=temporary -e POSTGRES_DB=engine postgres:17-alpine
ready pg_isready -h 127.0.0.1 -U postgres -d engine
docker exec "$id" createdb -U postgres platform
dsn='postgres://postgres:temporary@pg:5432/engine?sslmode=disable'
api="openpage-ci-engine-api:$tag"
docker run --rm --network "$network" "${isolated[@]}" --entrypoint /migrate \
  "$api" -path /migrations -database "$dsn" up
start "${isolated[@]}" --network-alias engine-api -e ENGINE_HTTP_ADDR=0.0.0.0:4444 \
  -e ENGINE_DATABASE_URL="$dsn" -e ENGINE_WATCHER_TOKEN=watcher-test \
  -e ENGINE_PLATFORM_TOKEN=platform-test -e ENGINE_CI_TOKEN=ci-test \
  -e ENGINE_SCHEDULER_TOKEN=scheduler-test "$api"
ready /engine-api -healthcheck

if has source-watcher; then
  # Пока проектов нет, watcher проверит связь с API без обращения к внешним репозиториям.
  docker run --rm --network "$network" "${isolated[@]}" \
    -e ENGINE_API_URL=http://engine-api:4444 -e ENGINE_WATCHER_TOKEN=watcher-test \
    "openpage-ci-source-watcher:$tag" -once
fi
django=("${isolated[@]}" -e DJANGO_DEBUG=False -e DJANGO_SECRET_KEY=temporary-check \
  -e DJANGO_DATABASE_ENGINE=postgresql -e POSTGRES_DB=platform -e POSTGRES_USER=postgres \
  -e POSTGRES_PASSWORD=temporary -e POSTGRES_HOST=pg -e ENGINE_API_URL=http://engine-api:4444 \
  -e ENGINE_PLATFORM_TOKEN=platform-test "openpage-ci-backend:$tag")
docker run --rm --network "$network" "${django[@]}" python manage.py migrate --noinput
start "${django[@]}"
ready python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8000/api/ready/', timeout=2)"
# Через клиент Django регистрируем проект в Engine и отдельным запросом читаем его состояние.
docker exec -i "$id" python manage.py shell -c "$(cat <<'PY'
from projects import engine_api as api
from projects.models import Project

project = Project(repo_url="https://example.org/team/project", enabled=True,
                  config={"services": {"frontend": {"dockerfile": "web/Dockerfile"}}})
body = api.registration_body(project, "demo.example.org")
revision = api.send_registration(project, body)
state = api.get_project_state(project.pk)
if state["config_revision"] != revision or not state["enabled"]:
    raise RuntimeError("Engine did not persist the expected registration")
print("Django → Engine → PostgreSQL registration and state verified")
PY
)"
