-- +goose Up
alter table reviews add column reply_text text not null default '';
alter table reviews add column reply_at bigint;
alter table reviews add column reply_by text not null default '';

-- +goose Down
alter table reviews drop column reply_by;
alter table reviews drop column reply_at;
alter table reviews drop column reply_text;
