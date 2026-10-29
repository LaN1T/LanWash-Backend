-- +goose Up
-- Заезд в бокс, причина отмены и визиты без записи.
alter table appointments
    add column arrived_at    bigint,
    add column cancel_reason text not null default '' check (cancel_reason in ('', 'CLIENT', 'WASH', 'NO_SHOW', 'EXPIRED')),
    add column walk_in       boolean not null default false;

-- Отзывы клиентов: один отзыв клиента на мойку, его можно обновить.
alter table reviews add column user_id text references users (id) on delete set null;
create unique index reviews_one_per_user on reviews (wash_id, user_id) where user_id is not null;

-- Временный пароль сотрудника видит владелец, пока сотрудник не сменит пароль. Хранится зашифрованным, как у заявок.
alter table employees add column temporary_password text not null default '';

-- Абонементы, которые настраивает владелец.
create table subscription_plans (
    id              text primary key,
    owner_id        text not null,
    title           text not null,
    visits          int not null check (visits between 1 and 100),
    price           int not null check (price between 100 and 100000),
    validity_days   int not null check (validity_days between 1 and 365),
    max_visit_total int not null check (max_visit_total between 100 and 100000),
    active          boolean not null default true,
    created_at      bigint not null
);
create index subscription_plans_owner on subscription_plans (owner_id);

-- Прежний абонемент «10 базовых моек» с ценой из правил становится первым абонементом сети.
insert into subscription_plans (id, owner_id, title, visits, price, validity_days, max_visit_total, active, created_at)
select 'plan-' || md5(owner_id), owner_id, '10 базовых моек', 10, subscription_price, 30, 800, true,
    (extract(epoch from now()) * 1000)::bigint
from loyalty_rules where subscription_price between 100 and 100000;

alter table subscriptions
    add column plan_id         text,
    add column total_visits    int not null default 10,
    add column max_visit_total int not null default 800;

alter table payments add column plan_id text;

-- +goose Down
alter table payments drop column plan_id;
alter table subscriptions drop column max_visit_total, drop column total_visits, drop column plan_id;
drop table subscription_plans;
alter table employees drop column temporary_password;
drop index reviews_one_per_user;
alter table reviews drop column user_id;
alter table appointments drop column walk_in, drop column cancel_reason, drop column arrived_at;
