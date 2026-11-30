# LanWash Backend

Сервер для приложений **LanWash** (клиенты, `ru.lanwash.app`) и **LanWash Бизнес** (владельцы, сотрудники и администратор платформы, `ru.lanwash.business`).

Все бизнес-правила проверяет сервер, тексты ошибок совпадают с приложениями. Расчёты, которые приложения показывают до отправки (`BonusEngine.kt`, `BookingAvailability.kt`), повторены здесь один к одному:
- запись на пост;
- кешбэк и списание бонусов по сроку истечения;
- подтверждение визита кассиром;
- чеки;
- абонементы;
- заявки на подключение моек;
- сотрудники.

Контракт API — [docs/API.md](docs/API.md).

## Стек

- Go, стандартный `net/http`.
- PostgreSQL 17 (`pgx`), миграции `goose` вшиты в бинарник и применяются при запуске.
- Пароли — argon2id. Сессии — случайные токены, в базе хранится только их SHA-256. Веб-приложение держит сессию в cookie `HttpOnly` с CSRF-токеном.
- Оплата — ЮKassa (API v3) или встроенный тестовый шлюз.
- Фото — на диске, в томе `media`.

```
cmd/api          HTTP-сервер
cmd/lanwashctl   служебные команды: migrate, create-admin
internal/domain  модели и правила (порт Kotlin-домена) + unit-тесты
internal/app     бизнес-логика с базой: записи, бонусы, оплата, снимок по ролям
internal/httpapi маршруты, авторизация, лимиты + интеграционные тесты
internal/payments ЮKassa и тестовый шлюз
internal/db      подключение, миграции, транзакции и блокировки
internal/media   файлы фото на диске
deploy/          Caddyfile и скрипт резервного копирования
```

Каждая мутация — одна транзакция. Гонки исключены транзакционными advisory-блокировками:
- запись и бонусы сети — по владельцу;
- автомобили — по пользователю;
- аккаунты — по телефону.

Сгорание бонусов, неявки и отмену записей прошедших дней сервер выполняет раз в 30 секунд по всей базе. Мутации, которым это важно, дополнительно обслуживают только свои данные: перед расчётом баланса — бонусы клиента в сети, перед записью, проведением визита и отметкой заезда — записи клиента и мойки. Отдельная полная очистка в каждой мутации не нужна.

Каждые 30 секунд также удаляются истёкшие сессии и неиспользуемые фото, раз в сутки — файлы без записи в базе.

## Настройки

Все настройки — переменные окружения, шаблон в [.env.example](.env.example).

| Переменная | Назначение |
| --- | --- |
| `PUBLIC_URL` | внешний адрес API для ссылок оплаты, например `https://api.example.ru` |
| `WEB_APP_URL` | адрес веб-приложения, по умолчанию `https://app.lanwash.ru`: после оплаты из браузера провайдер возвращает на `WEB_APP_URL/payments/<id>`. Пусто — веб-платежи возвращаются как из Android |
| `POSTGRES_PASSWORD` | пароль базы в `compose.yml` |
| `APP_SECRET` | 32+ символа: шифрует временные пароли, подписывает CSRF-токены и личные QR клиентов. Смена ключа делает невыдаваемыми уже выданные временные пароли и сбрасывает QR |
| `YOOKASSA_SHOP_ID`, `YOOKASSA_SECRET_KEY` | ключи магазина ЮKassa (тестового или боевого) |
| `YOOKASSA_SEND_RECEIPT`, `YOOKASSA_VAT_CODE` | данные для чека 54-ФЗ, если в магазине включены «Чеки от ЮKassa» |
| `PAYMENTS_TEST_GATEWAY` | `true` — без ключей ЮKassa работает тестовая страница оплаты (деньги не списываются) |
| `CORS_ORIGINS` | сайты через запятую, с которых браузер может звать API (анкета мойки на лендинге). По умолчанию lanwash.ru, www.lanwash.ru и GitHub Pages `mixelka75.github.io`, `lan1t.github.io` |
| `API_DOMAIN` | домен для Caddy, если включён профиль `caddy` |
| `LEGACY_CLIENT_QR` | `true` (по умолчанию) — касса принимает постоянный QR клиента из приложений 1.4. Выключите, когда клиенты и кассиры обновятся: по фото постоянного QR можно провести визит со списанием чужих бонусов |
| `METRICS_ADDR` | адрес `/metrics` в формате Prometheus, в `compose.yml` — `:9090`, на сервере доступен только как `127.0.0.1:${METRICS_PORT:-9090}` |
| `TRUST_PROXY` | `true` — брать IP клиента из `X-Forwarded-For` (API за nginx или Caddy на этом же сервере); нужен для лимитов попыток |

Какой способ оплаты работает:
- есть ключи ЮKassa — ЮKassa;
- ключей нет, но `PAYMENTS_TEST_GATEWAY=true` — тестовый шлюз;
- иначе оплата отключена: `POST /v1/payments` сразу отвечает `503` «Оплата пока недоступна» и платёж не создаёт.

## Запуск

Docker на этом Mac не используется — стек поднимается на devbox:

```bash
cp .env.example .env   # заполнить
devbox run "docker compose -p lanwash-backend up -d --build"
```

API слушает `127.0.0.1:${API_PORT:-8080}` на сервере. Если своего nginx на сервере нет, HTTPS даст Caddy:

```bash
docker compose --profile caddy up -d
```

Ограничения стека (рассчитаны на сервер с 1 ГБ памяти):
- контейнеры: PostgreSQL — 512 МБ, API — 256 МБ, у обоих не больше 200 процессов; журналы Docker — 5 файлов по 10 МБ;
- PostgreSQL: до 20 соединений из API, запрос — не дольше 15 с, ожидание блокировки — 5 с, простаивающая транзакция — 30 с. Миграции при запуске идут отдельным подключением без этих ограничений.

**Проверка состояния.** `GET /healthz` отвечает `200`, если API работает и база отвечает, иначе `503`. Его же вызывает healthcheck контейнера (`api healthcheck`, в образе нет shell и curl).

**Метрики.** `curl -s 127.0.0.1:9090/metrics` на сервере:
- `lanwash_http_requests_total{route, code}`, `lanwash_http_request_seconds_total`, `lanwash_http_slow_requests_total` — запросы по маршрутам, суммарное время, ответы дольше секунды;
- `lanwash_db_conns_*`, `lanwash_db_acquire_wait_total` — пул соединений PostgreSQL и сколько раз запрос ждал свободное соединение;
- `lanwash_media_free_bytes`, `lanwash_media_free_share` — свободное место под фото;
- `lanwash_maintenance_last_success_seconds` — когда последний раз прошло фоновое обслуживание (Unix-время);
- `lanwash_goroutines`.

**Первый администратор.** Пароль вводится в консоли и в историю команд не попадает:

```bash
docker compose exec -it api lanwashctl create-admin --name "Имя" --phone +79990000000
```

## Тесты

- **Unit-тесты правил** (`internal/domain`) — зеркало Kotlin-тестов.
- **Интеграционные сценарии** на настоящем PostgreSQL (`internal/httpapi`):
  - заявка → одноразовая выдача пароля владельцу → сотрудник → визит с кешбэком и списанием → чек;
  - абонемент через тестовый шлюз, права доступа, заезд в бокс, неявка, визит без записи, отзывы;
  - расписание по постам и доступность сотрудников, 15-минутные слоты и пересечения, неявка;
  - пробные 30 дней «Сети», месячные и годовые счета, продление администратором, запрет публикации следующей мойки без тарифа, публичные ответы владельца на отзывы;
  - ETag снимка, постраничная история, cookie-сессия с CSRF, суточный QR клиента;
  - очистка неиспользуемых фото и квота загрузок;
  - исправления по аудиту безопасности: условия оплаченного абонемента, сверка оплаты с провайдером, пределы записей и чеков, свой чек кассира, защита входа.
- **Unit-тесты** определения IP за прокси и лимитера (`internal/httpapi/clientip_test.go`).

```bash
go test ./internal/domain/                 # без базы
devbox run "docker compose -p lanwash-backend-test -f compose.test.yml run --rm test go test -mod=vendor ./...; docker compose -p lanwash-backend-test -f compose.test.yml down -v"
```

С devbox `proxy.golang.org` недоступен, поэтому перед прогоном там выполните `go mod vendor`: папка `vendor/` в git не попадает. В GitHub Actions тесты идут с сервисом PostgreSQL и `-race`.

## Деплой

Деплой только через git. Push в `main` запускает [deploy.yml](.github/workflows/deploy.yml):
1. сборка образа;
2. передача на сервер по SSH (`docker save | docker load`), реестр образов не нужен;
3. `docker compose up -d`;
4. проверка `/healthz`.

Пока секретов нет, деплой пропускается с предупреждением.

| Секрет | Что это |
| --- | --- |
| `DEPLOY_HOST`, `DEPLOY_USER` | сервер и пользователь (в группе `docker`) |
| `DEPLOY_SSH_KEY` | приватный ключ для входа |
| `DEPLOY_KNOWN_HOSTS` | строка `ssh-keyscan` сервера, сверенная с ключом на самом сервере; без неё деплой останавливается |
| `DEPLOY_PATH` | каталог на сервере, по умолчанию `~/lanwash-backend` |
| `DEPLOY_ENV_FILE` | содержимое `.env`. Если не задан, `.env` должен уже лежать на сервере |

## nginx на сервере

На боевом сервере HTTPS снаружи завершает Caddy (`/opt/lanwash-caddy-test`) и передаёт запросы nginx на `127.0.0.1:8081`, а nginx — статике сайтов и API. Конфиги nginx лежат в [deploy/nginx](deploy/nginx):
- `lanwash-app.conf` — веб-приложение app.lanwash.ru с SPA fallback;
- `snippets/lanwash-api.conf` — прокси `/v1/` и `/pay/` для лендинга;
- `snippets/` — заголовки безопасности приложения (HSTS, nosniff, Referrer-Policy, CSP с явно разрешёнными источниками для Яндекс Карт и Метрики), сжатие статики.

Конфиг лендинга lanwash.ru со строгим CSP — в репозитории LanWash-Site (`deploy/nginx/lanwash.ru.conf`).

Что конфиг приложения даёт по сравнению с прежним:
- заголовки безопасности, включая ответы с ошибкой;
- файлы сборки с хешем (`/assets/`) кэшируются на год, страницы — `no-cache`;
- сжатие CSS, JS, SVG и шрифтов (раньше сжимался только HTML);
- фото до 10 МБ через app.lanwash.ru (раньше nginx отклонял запросы больше 1 МБ);
- версия nginx не раскрывается;
- статика сжимается и за Caddy (`gzip_proxied any`: Caddy добавляет заголовок `Via`, без этой строки nginx не сжимал);
- у `/v1/` и `/pay/` заголовки безопасности ставит API, nginx добавляет только HSTS, без дублей.

Перед выкладкой проверьте конфиги на devbox: `devbox run "deploy/nginx/check.sh"` проверяет синтаксис и заголовки на nginx той же версии. Затем на сервере:

```bash
cp deploy/nginx/snippets/*.conf /etc/nginx/snippets/
cp deploy/nginx/lanwash-app.conf /etc/nginx/sites-available/lanwash-app
nginx -t && systemctl reload nginx
```

Строки `# managed by Certbot` совпадают с текущими; если certbot перевыпустит сертификат с другими путями, перенесите их.

Конфиг внешнего Caddy — [deploy/front/Caddyfile](deploy/front/Caddyfile), совпадает с сервером. Сертификаты выпускает certbot, `/etc/letsencrypt` смонтирован в контейнер. `www.lanwash.ru` перенаправляется на `lanwash.ru` с тем же сертификатом. Применение:

```bash
cd /opt/lanwash-caddy-test
docker run --rm --network none -v $PWD/Caddyfile.new:/etc/caddy/Caddyfile:ro -v /etc/letsencrypt:/etc/letsencrypt:ro caddy:2-alpine caddy validate --config /etc/caddy/Caddyfile
cat Caddyfile.new > Caddyfile   # не mv: файл смонтирован в контейнер, новый inode контейнер не увидит
docker exec lanwash-caddy caddy reload --config /etc/caddy/Caddyfile
```

`caddy fmt` портит кириллицу в комментариях: отступы в файле — табы, форматировать его не нужно.

## Резервные копии

На боевом сервере ежедневную копию делает таймер systemd `lanwash-backup.timer` (03:17 MSK): дамп базы и фото шифруются и загружаются на Яндекс Диск скриптом `/usr/local/sbin/lanwash-backup-yandex`. Контейнер `lanwash-backend-postgres-1` и том `lanwash-backend_media`, с которыми он работает, задаются именем проекта compose; при переименовании каталога стека поправьте `BACKUP_PROJECT_NAME`. Журнал: `journalctl -u lanwash-backup.service`. cron на сервере не установлен.

[deploy/backup.sh](deploy/backup.sh) — локальная копия на самом сервере, например перед миграцией базы:
- дамп базы `pg_dump -Fc`;
- архив тома с фото;
- проверка, что дамп читается.

```bash
cd /opt/lanwash-backend && ./deploy/backup.sh /var/backups/lanwash
```

Копии старше 14 дней (`KEEP_DAYS`) удаляются при следующем запуске. Копия на том же диске не спасёт при потере сервера, поэтому основная — на Яндекс Диске.

**Проверка восстановления** — на отдельной базе, рабочая не затрагивается:

```bash
cd /opt/lanwash-backend
docker compose exec -T postgres createdb -U lanwash lanwash_restore_check
docker compose exec -T postgres pg_restore -U lanwash -d lanwash_restore_check --no-owner < /var/backups/lanwash/lanwash-<время>.dump
docker compose exec -T postgres psql -U lanwash -d lanwash_restore_check -c "select count(*) from users"
docker compose exec -T postgres dropdb -U lanwash lanwash_restore_check
```

**Восстановление после потери данных.** Перезаписывает рабочую базу и фото, поэтому сначала сделайте копию текущего состояния:

```bash
cd /opt/lanwash-backend
docker compose stop api
docker compose exec -T postgres pg_restore -U lanwash -d lanwash --clean --if-exists --no-owner < /var/backups/lanwash/lanwash-<время>.dump
docker run --rm -v lanwash-backend_media:/media -v /var/backups/lanwash:/backup:ro alpine:3.20 tar -xzf /backup/media-<время>.tar.gz -C /media
docker compose start api
```

## ЮKassa

1. В личном кабинете ЮKassa создайте тестовый магазин и возьмите `shopId` и секретный ключ (раздел «Интеграция → Ключи API»).
2. В «Интеграция → HTTP-уведомления» укажите `https://<домен API>/v1/payments/yookassa/webhook` и включите события `payment.succeeded` и `payment.canceled`.
3. Запишите ключи в `.env`, уберите `PAYMENTS_TEST_GATEWAY` и перезапустите API.

Тестовые карты — в документации ЮKassa.

Уведомления ЮKassa не подписаны, поэтому сервер всегда перепроверяет статус платежа запросом к API.

**Перед боевыми платежами.** Деньги за абонементы приходят платформе за услуги владельцев моек. Это агентская схема: нужно подключить в ЮKassa сплитование платежей и оформить договоры.
