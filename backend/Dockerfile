FROM python:3.13-slim AS kubeseal
RUN set -eu; \
    arch="$(dpkg --print-architecture)"; \
    case "$arch" in \
        amd64) checksum=a34e855d7a52992a093701f7bf5c65d9768a52a4e2c9159d686def742b2c9875 ;; \
        arm64) checksum=378e37bf24c1f04f25f1856e52943df1c1abe427deb1f5275b3e27f013897bf8 ;; \
        armhf) arch=arm; checksum=57af490d27c7f21a89b2ee2c2b22167b2547ee2eda1b5c506718808e9741b48e ;; \
        *) exit 1 ;; \
    esac; \
    version=0.35.0; \
    python -c 'import sys; from urllib.request import urlretrieve; urlretrieve(sys.argv[1], sys.argv[2])' \
        "https://github.com/bitnami/sealed-secrets/releases/download/v$version/kubeseal-$version-linux-$arch.tar.gz" \
        /tmp/kubeseal.tar.gz; \
    printf '%s  /tmp/kubeseal.tar.gz\n' "$checksum" | sha256sum -c -; \
    tar -xzf /tmp/kubeseal.tar.gz -C /usr/local/bin kubeseal; \
    kubeseal --version

# Общий образ backend
FROM python:3.13-slim AS base
ENV PYTHONDONTWRITEBYTECODE=1
ENV PYTHONUNBUFFERED=1
WORKDIR /app
COPY --from=kubeseal /usr/local/bin/kubeseal /usr/local/bin/kubeseal
RUN groupadd --system app && useradd --system --gid app --no-create-home app #создать пользователя, чтобы не запускать приложение от root
COPY requirements.txt .
RUN pip install --no-cache-dir -r requirements.txt
COPY . .

# Образ для разработки
FROM base AS development
EXPOSE 8000
CMD ["sh", "-c", "python manage.py migrate && python manage.py runserver 0.0.0.0:8000"]

# Образ для production
FROM base AS production
RUN install -d -m 0755 -o app -g app /app/staticfiles
USER app
# Эти значения действуют только во время сборки статики.
RUN DJANGO_DEBUG=False DJANGO_SECRET_KEY=collectstatic-build-only \
    DJANGO_DATABASE_ENGINE=sqlite3 S3_ENDPOINT_URL= \
    python manage.py collectstatic --noinput
EXPOSE 8000
CMD ["gunicorn", "config.wsgi:application", "--bind", "0.0.0.0:8000", "--workers", "2"]
