#!/usr/bin/env bash
# Резервная копия LanWash: дамп PostgreSQL (pg_dump -Fc) и архив тома с фото.
# Запуск на сервере из каталога стека (/opt/lanwash-backend): ./deploy/backup.sh [каталог]
# По расписанию — cron от пользователя с доступом к docker, например:
#   17 3 * * * cd /opt/lanwash-backend && ./deploy/backup.sh /var/backups/lanwash >> /var/log/lanwash-backup.log 2>&1
# Восстановление — в README, раздел «Резервные копии». Скрипт ничего не удаляет из базы и тома, только старые архивы.
set -euo pipefail

DEST=${1:-/var/backups/lanwash}
KEEP_DAYS=${KEEP_DAYS:-14}
STAMP=$(date -u +%Y%m%d-%H%M%S)
PROJECT=${COMPOSE_PROJECT_NAME:-$(basename "$PWD")}

mkdir -p "$DEST"
chmod 700 "$DEST"

# Дамп в собственном формате: сжат, восстанавливается выборочно и параллельно (pg_restore -j).
docker compose exec -T postgres pg_dump -U lanwash -d lanwash -Fc -Z 6 > "$DEST/lanwash-$STAMP.dump.part"
mv "$DEST/lanwash-$STAMP.dump.part" "$DEST/lanwash-$STAMP.dump"

# Фото: архив тома media через временный контейнер (том подключается только на чтение).
docker run --rm -v "${PROJECT}_media:/media:ro" -v "$DEST:/backup" alpine:3.20 \
  tar -czf "/backup/media-$STAMP.tar.gz.part" -C /media .
mv "$DEST/media-$STAMP.tar.gz.part" "$DEST/media-$STAMP.tar.gz"

# Проверка, что дамп читается: оглавление без восстановления.
docker compose exec -T postgres pg_restore --list < "$DEST/lanwash-$STAMP.dump" > /dev/null

find "$DEST" -maxdepth 1 -type f \( -name 'lanwash-*.dump' -o -name 'media-*.tar.gz' \) -mtime +"$KEEP_DAYS" -delete
echo "$(date -u +%FT%TZ) backup ok: $DEST/lanwash-$STAMP.dump, $DEST/media-$STAMP.tar.gz"
