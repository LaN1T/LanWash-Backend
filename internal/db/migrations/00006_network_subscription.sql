-- +goose Up
alter table networks add column valid_until bigint not null default 0;
alter table networks add column billing_period text not null default 'ONE_TIME';

create table network_invoices (
    id          text primary key,
    network_id  text not null references networks (id) on delete cascade,
    owner_id    text not null,
    period      text not null check (period in ('MONTH', 'YEAR')),
    amount      int not null check (amount > 0),
    wash_count  int not null check (wash_count > 0),
    status      text not null check (status in ('REQUESTED', 'PAID')),
    created_at  bigint not null,
    paid_at     bigint
);
create unique index network_invoices_pending on network_invoices (network_id, period) where status = 'REQUESTED';
create index network_invoices_owner on network_invoices (owner_id, created_at desc);

-- +goose Down
drop table network_invoices;
alter table networks drop column billing_period;
alter table networks drop column valid_until;
