# API LanWash

Базовый адрес — `PUBLIC_URL` сервера, все методы под `/v1`. Запросы и ответы в JSON (UTF-8), кроме загрузки фото и CSV.

- **Время** — миллисекунды Unix (`Long` в Kotlin), часовой пояс моек — Europe/Moscow.
- **Деньги** — целые рубли.
- **Модели** в ответах совпадают с Kotlin-моделями Android-приложения (`domain/Models.kt`). Неизвестные поля клиент должен игнорировать.
- **Фото** в моделях — строка `media:<id>`, файл отдаёт `GET /v1/media/<id>`.

## Авторизация

`Authorization: Bearer <token>`. Токен выдают регистрация и вход. Сессия живёт 90 дней с последнего запроса.

Ответ `401` значит, что нужно войти заново:
- сессия истекла;
- сотрудника отключили;
- пароль сменили на другом устройстве.

Поле `app` отделяет приложения:
- `client` — LanWash, роль `CLIENT`;
- `business` — LanWash Бизнес, роли `OWNER`, `EMPLOYEE` и `ADMIN`.

## Ошибки

Тело ошибки — `{"error": "текст для пользователя"}`. Текст можно показывать как есть: те же формулировки, что в приложении.

| Код | Когда |
| --- | --- |
| 400 | неверный ввод или нарушено правило («Выберите одну основную услугу») |
| 401 | нужно войти |
| 403 | действие недоступно роли или чужой мойке |
| 404 | объект не найден |
| 409 | данные изменились: сумма к оплате, бонусы. Откройте экран заново |
| 429 | слишком много попыток |
| 502 | платёжный провайдер не ответил |

## Аккаунт

| Метод | Тело | Ответ |
| --- | --- | --- |
| `POST /v1/auth/register` | `{app: "client", name, phone, password}` | `{token, user}` |
| `POST /v1/auth/login` | `{app, phone, password, userId?}` | `{token, user}` или `{accounts: [User]}` |
| `POST /v1/auth/logout` | — | `{ok}` |
| `PATCH /v1/me` | `{name, phone}` | `User` |
| `POST /v1/me/password` | `{currentPassword, newPassword}` | `{ok}`, остальные сессии закрываются |

`accounts` в ответе входа значит, что пароль подошёл к нескольким аккаунтам этого приложения, например владелец и сотрудник с одним телефоном. Повторите вход с выбранным `userId`.

## Снимок данных

`GET /v1/snapshot` → `AppSnapshot`. В снимке только то, что нужно экранам роли:

- **клиент:**
  - опубликованные мойки, включённые услуги, правила лояльности, сети, действующие абонементы сетей (`subscriptionPlans`);
  - свои авто, записи, бонусы, операции, чеки, абонементы;
  - чужие ожидающие записи с сегодняшнего дня — обезличенные, для расчёта занятых постов: `id = busy-…`, `userId = ""`, без авто и услуг;
- **сотрудник:**
  - своя запись в `employees`;
  - мойки сети, услуги своей мойки;
  - записи своей мойки с сегодняшнего дня;
  - клиенты этих записей и чеков, их бонусы и абонементы в этой сети;
  - чеки мойки: ожидающие и за 30 дней;
- **владелец:** свои мойки, услуги, записи, клиенты и сотрудники (с временным паролем, пока сотрудник его не сменил), бонусы, операции, правила, абонементы сети и купленные абонементы, чеки, сеть, свои заявки на новые мойки;
- **администратор:** все мойки, все заявки, жалобы, обезличенные предстоящие записи, владельцы.

`freePosts` считается на сервере на момент запроса. Рейтинг и число отзывов считаются по отзывам.

### Статусы записи

- `arrivedAt` — когда сотрудник отметил «Заехал в бокс».
- Ожидающая запись без отметки заезда отменяется через 20 минут после начала: `status = CANCELLED`, `cancelReason = NO_SHOW`. Резерв бонусов и абонемента освобождается.
- Другие причины отмены: `CLIENT` — отменил клиент, `WASH` — мойка, `EXPIRED` — запись прошедшего дня. Пустая строка — запись отменена до версии API с причинами.
- `walkIn = true` — визит без записи, проведённый по личному QR клиента. У такого визита нет поста (`post = 0`) и автомобиля.

## Клиент

| Метод | Тело | Ответ |
| --- | --- | --- |
| `POST /v1/cars` | `{brand, model, plate, region}` | `Car` |
| `POST /v1/cars/{id}/default` | — | `{ok}` |
| `DELETE /v1/cars/{id}` | — | `{ok}` |
| `POST /v1/appointments` | `{washId, carId, serviceIds, startAt, bonusSpend}` | `Appointment` |
| `POST /v1/appointments/{id}/cancel` | — | `{ok}`; отменить может клиент или мойка |
| `POST /v1/appointments/{id}/subscription` | `{subscriptionId}`; пустая строка — оплата на мойке | `Appointment` |
| `POST /v1/receipts` | `{washId, amount, photoMediaId?}` | `ReceiptClaim` |
| `GET /v1/washes/{id}/reviews` | — | `[Review]`, новые сверху; `userId` заполнен только у своего отзыва |
| `POST /v1/washes/{id}/reviews` | `{rating, text}` | `Review`; только после оплаченного визита или принятого чека в этой мойке, повторный отзыв заменяет прежний |

## Мойка: сотрудник

| Метод | Тело | Ответ |
| --- | --- | --- |
| `POST /v1/appointments/{id}/arrival` | `{arrived}` | `Appointment`; `false` снимает ошибочную отметку |
| `POST /v1/appointments/{id}/complete` | `{paymentChannel, expectedMoneyPaid?, expectedQuote?}` | `Appointment` |
| `GET /v1/clients/{id}` | — | `{users, bonusLots, subscriptions, appointments}` — клиент по личному QR, его бонусы и абонементы в сети |
| `POST /v1/walk-ins` | `{clientId, serviceIds, bonusSpend, paymentChannel, subscriptionId?}` | `Appointment` с `walkIn = true` и начисленным кешбэком |
| `POST /v1/receipts/{id}/decision` | `{approve}` | `{ok}` |

- `paymentChannel` принимает значения `CASHIER`, `CASH`, `CASHIER_CARD`; для записи по абонементу канал не нужен.
- `expectedQuote` — расчёт с экрана подтверждения: `{moneyPaid, bonusSpend, cashback, subscription, subscriptionId}`. Если на сервере сумма другая, ответ будет `409`.
- Подтвердить можно запись на сегодня или на будущий день: клиент мог перепутать дату и приехать раньше. Визит проводится сейчас.
- QR записи — `lanwash:booking:<id>`, личный QR клиента — `lanwash:client:<userId>`.

## Мойка: владелец

| Метод | Тело | Ответ |
| --- | --- | --- |
| `PATCH /v1/washes/{id}` | `{description, hours, coverMediaId?, logoMediaId?}` | `{ok}` |
| `DELETE /v1/washes/{id}/cover` | — | `{ok}` |
| `POST /v1/washes/{id}/services` | `{name, description, price, durationMinutes, extra}` | `Service` |
| `PATCH /v1/services/{id}` | `{name, description, price, durationMinutes, extra, enabled}` | `{ok}` |
| `PUT /v1/loyalty-rules` | `{cashbackPercent, maxSpendPercent, validityDays}` | `{ok}` |
| `POST /v1/subscription-plans` | `{title, visits, price, validityDays, maxVisitTotal}` | `SubscriptionPlan` |
| `PATCH /v1/subscription-plans/{id}` | `{title, visits, price, validityDays, maxVisitTotal, active}` | `SubscriptionPlan`; `active = false` снимает с продажи |
| `POST /v1/washes/{id}/employees` | `{name, position, phone}` | `Employee` с `temporaryPassword` |
| `POST /v1/employees/{id}/active` | `{active}` | `{ok}`; отключённый сотрудник сразу теряет сессии |
| `GET /v1/operations.csv` | — | CSV в формате приложения, `;`, UTF-8 без BOM |

- **Абонемент сети:** название, число моек (1–100), цена (100–100 000 ₽), срок в днях (1–365) и потолок стоимости одной мойки (100–100 000 ₽). Абонемент покрывает одну основную услугу без дополнительных не дороже потолка. До 10 действующих абонементов на сеть. Купленный абонемент сохраняет условия, за которые заплатили.
- **Совместимость с приложениями до 1.4.** Они присылают в `PUT /v1/loyalty-rules` поле `subscriptionPrice` — оно меняет цену первого действующего абонемента сети, 0 снимает его с продажи. В снимке `subscriptionPrice` в правилах — цена этого абонемента.
- **Временный пароль сотрудника** придумывает сервер. Владелец видит его в `employees[].temporaryPassword`, пока сотрудник не сменит пароль. Приложения до 1.4 могут прислать свой `temporaryPassword`.

## Заявки на подключение мойки

| Метод | Тело | Ответ |
| --- | --- | --- |
| `POST /v1/wash-applications` | `{contactName, phone, washName, address, posts, services, logoMediaId?, coverMediaId?, photoMediaIds, description}` | `WashApplication` |
| `GET /v1/wash-applications?ids=a,b` | — | `[WashApplication]` |
| `PATCH /v1/wash-applications/{id}` | `{contactName, washName, address, posts, description}` | `{ok}`; администратор правит заявку до решения |
| `POST /v1/wash-applications/{id}/decision` | `{approve, reason?, latitude?, longitude?}` | `{ok}`; только администратор |

- Заявку можно подать без входа. Если её подаёт вошедший владелец, мойка добавится в его сеть.
- По `id` заявки (их знает только устройство заявителя) отдаётся статус.
- Анкету можно отправить и с сайта: браузер с origin из `CORS_ORIGINS` (по умолчанию lanwash.ru, www.lanwash.ru и GitHub Pages) может звать `/v1` без токена.
- После одобрения нового владельца в заявке появляется `temporaryPassword`. Пароль хранится зашифрованным и стирается, когда владелец его сменит.

## Администратор

| Метод | Тело | Ответ |
| --- | --- | --- |
| `PATCH /v1/admin/washes/{id}` | `{name, address, latitude, longitude, posts, hours, description}` | `{ok}`; правка данных мойки и после публикации |
| `POST /v1/washes/{id}/published` | `{published}` | `{ok}` |
| `POST /v1/complaints/{id}/resolve` | — | `{ok}` |

Аккаунт администратора создаётся на сервере командой `lanwashctl create-admin` (см. README).

## Фото

`POST /v1/media`, `multipart/form-data`:
- поле `kind` — `logo`, `cover`, `application` или `receipt`;
- поле `file` — JPEG, PNG или WebP до 10 МБ.

Ответ: `{id, path: "media:<id>"}`. Полученный `id` передаётся в методы выше.

- Без входа можно загружать только материалы заявки, а фото чека — только клиенту.
- Неприкреплённые файлы удаляются через сутки.
- `GET /v1/media/{id}`: логотипы, обложки и фото заявок отдаются по ссылке. Фото чека видят клиент, сотрудники этой мойки и владелец.

## Оплата

1. `POST /v1/payments` с телом:
   - абонемент (клиент): `{kind: "subscription", planId}`; приложения до 1.4 присылают `ownerId` и покупают первый действующий абонемент сети;
   - подключение сети (владелец): `{kind: "network", networkName}`.
   - веб-клиент дополнительно передаёт `platform: "web"`; тогда возврат ведёт на `https://app.lanwash.ru/payment/<id>`.

   Ответ: `{id, kind, status: "pending", amount, description, confirmationUrl, provider}`.
2. Откройте `confirmationUrl` в Custom Tab:
   - ЮKassa — её страница оплаты;
   - тестовый шлюз — `/pay/test/{id}` с кнопками «Оплатить» и «Отказаться».
3. После оплаты страница `/pay/return/{id}` предлагает вернуться в приложение по ссылке `ru.lanwash.app://payment/{id}` или `ru.lanwash.business://payment/{id}`.
4. `GET /v1/payments/{id}` возвращает статус: `pending`, `succeeded` или `canceled`. При `succeeded` в `resultId` будет id абонемента или сети; после этого обновите снимок.

Сервер узнаёт результат оплаты тремя путями:
- вебхук ЮKassa `POST /v1/payments/yookassa/webhook`;
- запрос статуса из приложения;
- фоновая проверка свежих платежей раз в 30 секунд.

Абонемент выдаётся ровно один раз, в одной транзакции со сменой статуса.
