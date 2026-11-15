-- +goose Up
-- Платёж из веб-приложения: после оплаты провайдер возвращает в браузер (WEB_APP_URL/payments/<id>),
-- а не по ссылке Android-приложения.
alter table payments add column web boolean not null default false;

-- +goose Down
alter table payments drop column web;
