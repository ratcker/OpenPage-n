#!/bin/sh
set -eu
umask 077
cache=${DB_CACHE:-/trivy-db}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
export HOME=$work
mkdir "$work/empty"

# Метаданные Trivy записаны в UTC. Возраст базы считаем от времени её сборки.
timestamp() {
    value=$(sed -n 's/.*"'"$1"'"[[:space:]]*:[[:space:]]*"\([0-9-]*\)T\([0-9:]*\)\([.][0-9]*\)\{0,1\}Z".*/\1 \2/p' "$2")
    test -n "$value" && date -u -d "$value" +%s
}

usable() {
    meta=$1/db/metadata.json
    test -s "$1/db/trivy.db" && test -s "$meta" || return 1
    updated=$(timestamp UpdatedAt "$meta") || return 1
    next=$(timestamp NextUpdate "$meta") || return 1
    downloaded=$(timestamp DownloadedAt "$meta") || return 1
    now=$(date +%s)
    test "$updated" -le "$now" && test "$next" -gt "$updated" &&
        test "$downloaded" -le "$now" && test "$((now-updated))" -lt 129600
}

# На один PVC допускаем одну запись. При сбое пострадает только неактивная копия базы.
exec 9>"$cache/lock"
flock -x 9
active=a
if test -f "$cache/current" && test "$(cat "$cache/current")" = b; then active=b; fi
slot=$cache/$active
candidate=b
if test "$active" = b; then candidate=a; fi
target=$cache/$candidate

refresh() {
    rm -rf "$target" || return 1
    trivy image --cache-dir "$target" --timeout 3m --no-progress --download-db-only || return 1
    usable "$target" && test "$updated" -ge "$previous" || return 1
    # Перед переключением проверяем, что сканер может открыть новую базу.
    trivy fs --cache-dir "$target" --skip-db-update --cache-backend memory --scanners vuln \
        --skip-version-check --offline-scan "$work/empty" >/dev/null || return 1
    (cd "$target" && sha256sum db/metadata.json db/trivy.db > checksums) || return 1
    echo "$candidate" > "$cache/next" && mv -f "$cache/next" "$cache/current"
}

previous=0
if usable "$slot" && (cd "$slot" && sha256sum -c checksums >/dev/null); then
    previous=$updated
fi
if test "$previous" -gt 0 && { test "$now" -lt "$next" || test "$((now-downloaded))" -lt 21600; }; then
    echo 'OpenPage: database reused'
elif refresh; then
    slot=$target
    echo 'OpenPage: database refreshed'
elif test "$previous" -gt 0 && usable "$slot"; then
    echo 'OpenPage: database fallback' >&2
else
    echo 'OpenPage: database unavailable' >&2
    exit 1
fi

# На томе хранится только база уязвимостей. Отчёт и результаты анализа нужны до конца проверки.
report=$work/report.json
if test -n "${LOCAL_REPOSITORY:-}"; then
    digest=$(head -c 73 /output/digest)
    if ! echo "$digest" | grep -Eq '^sha256:[a-f0-9]{64}$' || test "${#digest}" != 71; then
        echo 'OpenPage: invalid digest' >&2
        exit 1
    fi
    set -- --image-src remote --insecure "$LOCAL_REPOSITORY@$digest"
else
    set -- --input "$WORKSPACE_PATH/artifacts/image"
fi
trivy image --cache-dir "$slot" --skip-db-update --cache-backend memory --timeout 40m \
    --scanners vuln --severity HIGH,CRITICAL --no-progress --skip-version-check \
    --format json --output "$report" "$@"
trivy convert --timeout 1m --scanners vuln --format table --severity HIGH,CRITICAL "$report"
trivy convert --timeout 1m --format json --severity CRITICAL --exit-code 42 "$report" >/dev/null || {
    code=$?
    if test "$code" = 42; then echo 'OpenPage: critical policy denied' >&2; fi
    exit "$code"
}
echo 'OpenPage: scan passed'
if test -n "${LOCAL_REPOSITORY:-}"; then printf '%s' "$digest" > /dev/termination-log; fi
