#!/bin/sh
set -eu

# Keep signed sessions valid across restarts without sharing keys between machines.
key=$DJANGO_DEV_SECRET_KEY_FILE
if [ ! -s "$key" ]; then
    (umask 077; python -c 'import secrets; print(secrets.token_urlsafe(64))' > "$key.tmp")
    mv "$key.tmp" "$key"
fi
python manage.py migrate --noinput
exec python manage.py runserver 0.0.0.0:8000
