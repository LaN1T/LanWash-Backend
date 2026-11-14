-- +goose Up
-- Временный пароль владельца выдаётся один раз по claimToken (его знает только устройство заявителя) и живёт 7 дней.
alter table wash_applications
    add column claim_hash             bytea,
    add column credentials_expires_at bigint,
    add column credentials_claimed_at bigint;
-- Пароли, выданные до этой версии, получить уже нельзя (у старых заявок нет claimToken) — их выдаёт заново администратор.
update wash_applications set credentials_expires_at = created_at + 7 * 86400000 where temporary_password <> '';

-- Личный QR клиента меняется каждые сутки; поколение растёт при смене пароля, и сегодняшний код тоже перестаёт действовать.
alter table users add column pass_epoch int not null default 0;

-- Условия абонемента на момент начала оплаты: клиент получает то, за что заплатил, даже если владелец изменил план.
alter table payments add column plan_terms jsonb;

-- Индексы под реальные запросы:
-- maintain() удаляет истёкшие сессии: delete from sessions where expires_at <= now.
create index sessions_expires on sessions (expires_at);
-- Резерв моек абонемента: where subscription_id = $1 and status = 'EXPECTED'.
create index appointments_subscription on appointments (subscription_id) where subscription_id is not null;
-- Снимок и история клиента: where user_id = $1 order by start_at desc (вместо индекса только по user_id).
create index appointments_user_start on appointments (user_id, start_at);
drop index appointments_user;
-- Снимок и история клиента: where user_id = $1 order by created_at desc.
create index wallet_operations_user_created on wallet_operations (user_id, created_at);
drop index wallet_operations_user;
-- Снимок владельца: бонусы сети where owner_id = $1 (существующий индекс начинается с user_id).
create index bonus_lots_owner on bonus_lots (owner_id);
-- Очистка неприкреплённых загрузок и дневная квота загрузок пользователя.
create index media_unattached on media (created_at) where not attached;
create index media_uploader_created on media (uploader_id, created_at) where uploader_id is not null;
-- Доступ к фото чека и сборка мусора: where photo_media = $1.
create index receipt_claims_photo on receipt_claims (photo_media) where photo_media is not null;

-- +goose Down
drop index receipt_claims_photo;
drop index media_uploader_created;
drop index media_unattached;
drop index bonus_lots_owner;
create index wallet_operations_user on wallet_operations (user_id);
drop index wallet_operations_user_created;
create index appointments_user on appointments (user_id);
drop index appointments_user_start;
drop index appointments_subscription;
drop index sessions_expires;
alter table payments drop column plan_terms;
alter table users drop column pass_epoch;
alter table wash_applications drop column credentials_claimed_at, drop column credentials_expires_at, drop column claim_hash;
