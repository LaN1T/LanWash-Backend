# Бэкап на Яндекс Диск

Ежедневно в 03:17 по Москве сервер создаёт PostgreSQL dump и архив фото, шифрует их AES-256-CBC с PBKDF2 и загружает на Яндекс Диск в `LanWash/backups`. Файлы старше 14 дней удаляются.

## Подготовка

1. Создайте OAuth-приложение в [Яндекс OAuth](https://oauth.yandex.ru/client/new), выдайте доступ к Яндекс Диску и получите токен. WebDAV не требуется: на бесплатном тарифе он недоступен. Не передавайте токен в чат.
2. На сервере создайте секреты:

```bash
install -d -m 700 /root/.config/lanwash
openssl rand -base64 36 > /root/.config/lanwash/backup.key
cat > /root/.config/lanwash/yandex-backup.env <<'EOF'
YANDEX_DISK_TOKEN=ваш_oauth_токен
EOF
chmod 600 /root/.config/lanwash/backup.key /root/.config/lanwash/yandex-backup.env
```

`backup.key` нужно сохранить отдельно в менеджере паролей: без него архив невозможно расшифровать.

3. Установите скрипт и timer:

```bash
install -m 700 scripts/backup-yandex.sh /usr/local/sbin/lanwash-backup-yandex
install -m 644 deploy/lanwash-backup.service deploy/lanwash-backup.timer /etc/systemd/system/
systemctl daemon-reload
systemctl enable --now lanwash-backup.timer
/usr/local/sbin/lanwash-backup-yandex
systemctl list-timers lanwash-backup.timer
```

Проверка читается в `journalctl -u lanwash-backup.service -n 50 --no-pager`. Пароли в лог не выводятся.

## Восстановление

Скачайте нужный `.tar.gz.enc`, затем на сервере:

```bash
openssl enc -d -aes-256-cbc -pbkdf2 -pass file:/root/.config/lanwash/backup.key \
  -in lanwash-YYYY-MM-DD.tar.gz.enc -out backup.tar.gz
tar -tzf backup.tar.gz
```

Внутри: `database.dump` (формат `pg_dump -Fc`) и `media.tar.gz`. Восстановление выполняйте только на стенде после проверки архива; боевую базу не перезаписывайте автоматически.
