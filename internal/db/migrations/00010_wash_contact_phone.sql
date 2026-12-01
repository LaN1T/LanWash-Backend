-- +goose Up
alter table wash_applications add column contact_phone text not null default '';
alter table washes add column contact_phone text not null default '';

-- +goose Down
alter table wash_applications drop column contact_phone;
alter table washes drop column contact_phone;
