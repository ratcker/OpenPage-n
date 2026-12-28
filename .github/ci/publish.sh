#!/usr/bin/env bash
# Задание с правом packages:write публикует готовые образы без сборки и запуска приложения.
set -euo pipefail

[[ "$GITHUB_REF" == refs/heads/main && "$GITHUB_EVENT_NAME" == push ]]
[[ "$(gh api "repos/$GITHUB_REPOSITORY/commits/main" --jq .sha)" == "$GITHUB_SHA" ]] || {
  echo '::error::Superseded main revision'
  exit 1
}
jq -e 'type == "array" and length > 0 and length == (unique | length)' <<< "$PUBLISH" >/dev/null
mapfile -t components < <(jq -r '.[]' <<< "$PUBLISH")
# Сверяем все выбранные для публикации архивы до входа в GHCR.
# При подмене одного файла публикация остальных компонентов тоже не начнётся.
for component in "${components[@]}"; do
  case "$component" in
    backend|frontend|engine-api|source-watcher|ci-adapter|deploy-scheduler) ;;
    *) exit 2 ;;
  esac
  tested=$(jq -er --arg name "$component" '.[$name]' <<< "$CHECKSUMS")
  [[ "$tested" =~ ^[0-9a-f]{64}$ ]]
  echo "$tested  candidates/$component.tar" | sha256sum --check
done
export DOCKER_CONFIG
DOCKER_CONFIG=$(mktemp -d)
trap 'docker logout ghcr.io >/dev/null' EXIT
printf '%s' "$GH_TOKEN" | docker login ghcr.io -u "$GITHUB_ACTOR" --password-stdin
digests='{}'
for component in "${components[@]}"; do
  archive="candidates/$component.tar"
  # В containerd локальный ID может указывать на манифест. Для сверки с GHCR
  # вычисляем хеш конфигурации непосредственно по содержимому архива.
  config=$(tar -xOf "$archive" manifest.json | jq -er 'select(length == 1) | .[0].Config')
  id="sha256:$(tar -xOf "$archive" -- "$config" | sha256sum | cut -d' ' -f1)"
  docker image load --input "$archive"
  image="openpage-ci-$component:$GITHUB_SHA"
  repo="ghcr.io/${GITHUB_REPOSITORY_OWNER,,}/openpage-$component"
  # Каждая попытка получает свой тег. В GitOps передаём digest манифеста из реестра.
  ref="$repo:$GITHUB_SHA-$GITHUB_RUN_ID-$GITHUB_RUN_ATTEMPT"
  docker tag "$image" "$ref"
  docker push --platform linux/amd64 "$ref" | tee "$RUNNER_TEMP/push.log"
  digest=$(sed -nE 's/.*digest: (sha256:[0-9a-f]{64}).*/\1/p' "$RUNNER_TEMP/push.log")
  [[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]
  # Убеждаемся, что опубликованный манифест ссылается на проверенную конфигурацию.
  docker buildx imagetools inspect "$repo@$digest" --raw | jq -e --arg id "$id" '.config.digest == $id'
  digests=$(jq -c --arg name "$component" --arg digest "$digest" '.[$name]=$digest' <<< "$digests")
  echo "- $repo@$digest" >> "$GITHUB_STEP_SUMMARY"
done
echo "digests=$digests" >> "$GITHUB_OUTPUT"
