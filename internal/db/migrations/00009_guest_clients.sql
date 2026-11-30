-- +goose Up
-- Гостевые записи создаёт сотрудник без аккаунта и входа. Зарегистрированный клиент с тем же телефоном — отдельная учётная запись.
alter table users add column guest boolean not null default false;
drop index users_phone_role;
create unique index users_phone_role on users (phone, role) where not guest;

-- +goose Down
drop index users_phone_role;
alter table users drop column guest;
create unique index users_phone_role on users (phone, role);
