-- +goose Up
-- Время — миллисекунды Unix (bigint), как в Android-моделях. Деньги — целые рубли.

create table users (
    id            text primary key,
    name          text not null,
    phone         text not null,
    role          text not null check (role in ('CLIENT', 'OWNER', 'EMPLOYEE', 'ADMIN')),
    owner_id      text,
    wash_id       text,
    tax_id        text not null default '',
    password_hash text not null,
    created_at    bigint not null
);
-- Клиент и владелец с одним телефоном — разные аккаунты; внутри роли телефон уникален.
create unique index users_phone_role on users (phone, role);
create index users_phone on users (phone);

create table sessions (
    token_hash   bytea primary key,
    user_id      text not null references users (id) on delete cascade,
    app          text not null check (app in ('client', 'business')),
    created_at   bigint not null,
    last_used_at bigint not null,
    expires_at   bigint not null
);
create index sessions_user on sessions (user_id);

create table media (
    id           text primary key,
    kind         text not null check (kind in ('logo', 'cover', 'application', 'receipt')),
    content_type text not null,
    size         bigint not null,
    uploader_id  text references users (id) on delete set null,
    attached     boolean not null default false,
    created_at   bigint not null
);

create table washes (
    id           text primary key,
    owner_id     text not null,
    name         text not null,
    address      text not null,
    latitude     double precision not null,
    longitude    double precision not null,
    posts        int not null check (posts between 1 and 20),
    hours        text not null default '08:00–22:00',
    published    boolean not null default true,
    open         boolean not null default true,
    logo_media   text references media (id),
    cover_media  text references media (id),
    description  text not null default '',
    created_at   bigint not null
);
create index washes_owner on washes (owner_id);

create table services (
    id               text primary key,
    wash_id          text not null references washes (id) on delete cascade,
    name             text not null,
    description      text not null default '',
    price            int not null,
    duration_minutes int not null,
    extra            boolean not null default false,
    enabled          boolean not null default true,
    position         int not null default 0
);
create index services_wash on services (wash_id);

create table cars (
    id         text primary key,
    user_id    text not null references users (id) on delete cascade,
    brand      text not null,
    model      text not null,
    plate      text not null,
    region     text not null,
    is_default boolean not null default false,
    created_at bigint not null
);
create index cars_user on cars (user_id);

create table loyalty_rules (
    owner_id           text primary key,
    cashback_percent   int not null,
    max_spend_percent  int not null,
    validity_days      int not null,
    subscription_price int not null default 0
);

create table subscriptions (
    id               text primary key,
    user_id          text not null references users (id),
    owner_id         text not null,
    title            text not null,
    remaining_visits int not null,
    expires_at       bigint not null,
    created_at       bigint not null,
    payment_id       text
);
create index subscriptions_user on subscriptions (user_id);
create index subscriptions_owner on subscriptions (owner_id);

create table appointments (
    id                  text primary key,
    user_id             text not null references users (id),
    wash_id             text not null references washes (id),
    car_id              text not null,
    service_ids         text[] not null,
    start_at            bigint not null,
    duration_minutes    int not null,
    total               int not null,
    bonus_spend         int not null default 0,
    cashback            int not null default 0,
    status              text not null check (status in ('EXPECTED', 'COMPLETED', 'CANCELLED')),
    post                int not null,
    completed_at        bigint,
    service_quotes      jsonb not null default '[]',
    car_title           text not null default '',
    car_plate           text not null default '',
    car_region          text not null default '',
    subscription_id     text references subscriptions (id),
    loyalty_rules_quote jsonb,
    created_at          bigint not null
);
create index appointments_wash_start on appointments (wash_id, start_at);
create index appointments_user on appointments (user_id);
create index appointments_expected on appointments (start_at) where status = 'EXPECTED';

create table bonus_lots (
    id         text primary key,
    user_id    text not null references users (id),
    owner_id   text not null,
    amount     int not null,
    remaining  int not null check (remaining >= 0),
    expires_at bigint not null,
    created_at bigint not null
);
create index bonus_lots_wallet on bonus_lots (user_id, owner_id);
create index bonus_lots_expiring on bonus_lots (expires_at) where remaining > 0;

create table wallet_operations (
    id              text primary key,
    user_id         text not null references users (id),
    owner_id        text not null,
    type            text not null,
    amount          int not null,
    created_at      bigint not null,
    description     text not null,
    source_id       text not null,
    wash_id         text,
    actor_user_id   text,
    payment_channel text not null default 'UNKNOWN'
);
create index wallet_operations_owner on wallet_operations (owner_id, created_at);
create index wallet_operations_user on wallet_operations (user_id);

create table wash_applications (
    id                 text primary key,
    applicant_id       text references users (id) on delete set null,
    contact_name       text not null,
    phone              text not null,
    wash_name          text not null,
    address            text not null,
    posts              int not null,
    services           jsonb not null,
    logo_media         text references media (id),
    photo_media        text[] not null default '{}',
    status             text not null check (status in ('PENDING', 'APPROVED', 'REJECTED')),
    rejection_reason   text not null default '',
    created_at         bigint not null,
    latitude           double precision,
    longitude          double precision,
    wash_id            text,
    existing_owner_id  text,
    -- Выдаётся заявителю один раз; очищается, когда владелец сменит пароль.
    temporary_password text not null default '',
    description        text not null default '',
    cover_media        text references media (id)
);

create table complaints (
    id          text primary key,
    wash_id     text not null references washes (id),
    title       text not null,
    description text not null,
    created_at  bigint not null,
    resolved    boolean not null default false
);

create table employees (
    id       text primary key references users (id),
    owner_id text not null,
    wash_id  text not null references washes (id),
    name     text not null,
    position text not null,
    active   boolean not null default true,
    phone    text not null
);
create index employees_owner on employees (owner_id);

create table receipt_claims (
    id          text primary key,
    user_id     text not null references users (id),
    wash_id     text not null references washes (id),
    amount      int not null,
    created_at  bigint not null,
    approved    boolean,
    photo_media text references media (id),
    approved_at bigint,
    cashback    int not null default 0
);
create index receipt_claims_wash on receipt_claims (wash_id);
create index receipt_claims_user on receipt_claims (user_id);

create table networks (
    id         text primary key,
    owner_id   text not null,
    name       text not null,
    price      int not null,
    wash_count int not null,
    created_at bigint not null,
    active     boolean not null default true,
    payment_id text
);
create unique index networks_one_active on networks (owner_id) where active;

create table reviews (
    id         text primary key,
    wash_id    text not null references washes (id),
    author     text not null,
    rating     int not null check (rating between 1 and 5),
    created_at bigint not null,
    text       text not null
);
create index reviews_wash on reviews (wash_id, created_at desc);

create table payments (
    id                  text primary key,
    user_id             text not null references users (id),
    app                 text not null check (app in ('client', 'business')),
    kind                text not null check (kind in ('subscription', 'network')),
    owner_id            text not null,
    network_name        text not null default '',
    amount              int not null check (amount > 0),
    description         text not null,
    status              text not null check (status in ('pending', 'succeeded', 'canceled')),
    provider            text not null,
    provider_payment_id text,
    confirmation_url    text not null default '',
    result_id           text,
    created_at          bigint not null,
    updated_at          bigint not null
);
create unique index payments_provider_id on payments (provider, provider_payment_id) where provider_payment_id is not null;
create index payments_pending on payments (created_at) where status = 'pending';

-- +goose Down
drop table payments, reviews, networks, receipt_claims, employees, complaints, wash_applications,
    wallet_operations, bonus_lots, appointments, subscriptions, loyalty_rules, cars, services, washes,
    media, sessions, users;
