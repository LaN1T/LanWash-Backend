# LanWash Backend

Сервер для приложений **LanWash** (клиенты, `ru.lanwash.app`) и **LanWash Бизнес** (владельцы, сотрудники и администратор платформы, `ru.lanwash.business`).

Бизнес-правила перенесены из Android-приложения (`LocalLanWashRepository.kt`, `BonusEngine.kt`, `BookingAvailability.kt`) один к одному, с теми же текстами ошибок, но теперь их проверяет сервер:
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
- Пароли — argon2id. Сессии — случайные токены, в базе хранится только их SHA-256.
- Оплата услуг — только на кассе мойки; подключение сети владельцем бесплатно.
- Фото — на диске, в томе `media`.

```
cmd/api          HTTP-сервер
cmd/lanwashctl   служебные команды: migrate, create-admin
internal/domain  модели и правила (порт Kotlin-домена) + unit-тесты
internal/app     бизнес-логика с базой: записи, бонусы, оплата, снимок по ролям
internal/httpapi маршруты, авторизация, лимиты + интеграционные тесты
internal/db      подключение, миграции, транзакции и блокировки
```

Каждая мутация — одна транзакция. Гонки исключены транзакционными advisory-блокировками:
- запись и бонусы сети — по владельцу;
- автомобили — по пользователю;
- аккаунты — по телефону.

Сгорание бонусов и отмену записей прошедших дней сервер выполняет перед каждой мутацией и раз в 30 секунд.

## Настройки

Все настройки — переменные окружения, шаблон в [.env.example](.env.example).

| Переменная | Назначение |
| --- | --- |
| `PUBLIC_URL` | внешний адрес API, например `https://api.example.ru` |
| `POSTGRES_PASSWORD` | пароль базы в `compose.yml` |
| `APP_SECRET` | 32+ символа, шифрует временные пароли владельцев и сотрудников. Не меняйте после запуска |
| `CORS_ORIGINS` | сайты через запятую, с которых браузер может звать API (анкета мойки на лендинге и PWA). По умолчанию lanwash.ru, www.lanwash.ru, app.lanwash.ru и GitHub Pages `mixelka75.github.io`, `lan1t.github.io` |
| `API_DOMAIN` | домен для Caddy, если включён профиль `caddy` |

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

**Первый администратор.** Пароль вводится в консоли и в историю команд не попадает:

```bash
docker compose exec -it api lanwashctl create-admin --name "Имя" --phone +79990000000
```

## Тесты

Тестов немного, они проверяют главное:
- **unit-тесты правил** (`internal/domain`) — зеркало Kotlin-тестов;
- **три интеграционных сценария** на настоящем PostgreSQL:
  - заявка → владелец → сотрудник → визит с кешбэком и списанием → чек;
  - продажа абонемента кассиром и бесплатное подключение сети;
  - права доступа.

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
| `DEPLOY_KNOWN_HOSTS` | строка `ssh-keyscan` сервера (желательно) |
| `DEPLOY_PATH` | каталог на сервере, по умолчанию `~/lanwash-backend` |
| `DEPLOY_ENV_FILE` | содержимое `.env`. Если не задан, `.env` должен уже лежать на сервере |
