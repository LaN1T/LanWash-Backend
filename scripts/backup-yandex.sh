#!/usr/bin/env bash
set -euo pipefail

ENV_FILE="${BACKUP_ENV_FILE:-/root/.config/lanwash/yandex-backup.env}"
KEY_FILE="${BACKUP_KEY_FILE:-/root/.config/lanwash/backup.key}"
REMOTE_ROOT="${YANDEX_BACKUP_ROOT:-/LanWash/backups}"
PROJECT_NAME="${BACKUP_PROJECT_NAME:-lanwash-backend}"
MEDIA_PATH="${BACKUP_MEDIA_PATH:-/var/lib/docker/volumes/lanwash-backend_media/_data}"
RETENTION_DAYS="${BACKUP_RETENTION_DAYS:-14}"

if [[ ! -r "$ENV_FILE" || ! -r "$KEY_FILE" ]]; then
  echo "Backup credentials or encryption key are missing" >&2
  exit 1
fi

# shellcheck source=/dev/null
source "$ENV_FILE"
: "${YANDEX_DISK_TOKEN:?set YANDEX_DISK_TOKEN}"

STAMP="$(date +%F)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
ARCHIVE="$WORK/lanwash-$STAMP.tar.gz.enc"
AUTH=("--header" "Authorization: OAuth $YANDEX_DISK_TOKEN" "--connect-timeout" "20" "--max-time" "1800")

api() {
  curl --fail --silent --show-error "${AUTH[@]}" "$@"
}

docker exec "$PROJECT_NAME-postgres-1" pg_dump -U lanwash -d lanwash -Fc > "$WORK/database.dump"
tar -C "$MEDIA_PATH" -czf "$WORK/media.tar.gz" .
tar -C "$WORK" -czf "$WORK/lanwash-$STAMP.tar.gz" database.dump media.tar.gz
openssl enc -aes-256-cbc -pbkdf2 -salt -pass "file:$KEY_FILE" \
  -in "$WORK/lanwash-$STAMP.tar.gz" -out "$ARCHIVE"

api -X PUT --get --data-urlencode "path=/LanWash" "https://cloud-api.yandex.net/v1/disk/resources" >/dev/null || true
api -X PUT --get --data-urlencode "path=$REMOTE_ROOT" "https://cloud-api.yandex.net/v1/disk/resources" >/dev/null || true
UPLOAD_URL="$(api --get --data-urlencode "path=$REMOTE_ROOT/lanwash-$STAMP.tar.gz.enc" --data-urlencode "overwrite=true" \
  "https://cloud-api.yandex.net/v1/disk/resources/upload" | python3 -c 'import json,sys; print(json.load(sys.stdin)["href"])')"
curl --fail --silent --show-error --connect-timeout 20 --max-time 1800 -X PUT --upload-file "$ARCHIVE" "$UPLOAD_URL"
api --get --data-urlencode "path=$REMOTE_ROOT/lanwash-$STAMP.tar.gz.enc" "https://cloud-api.yandex.net/v1/disk/resources" >/dev/null

for age in $(seq "$((RETENTION_DAYS + 1))" "$((RETENTION_DAYS + 60))"); do
  OLD="$(date -d "$STAMP -$age days" +%F)"
  api -X DELETE --get --data-urlencode "path=$REMOTE_ROOT/lanwash-$OLD.tar.gz.enc" --data-urlencode "permanently=true" \
    "https://cloud-api.yandex.net/v1/disk/resources" >/dev/null 2>&1 || true
done

echo "Backup uploaded: $REMOTE_ROOT/lanwash-$STAMP.tar.gz.enc"
