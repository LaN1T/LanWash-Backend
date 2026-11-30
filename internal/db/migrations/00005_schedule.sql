-- +goose Up
create table employee_availability (
    employee_id text not null references employees (id) on delete cascade,
    day         bigint not null,
    status      text not null check (status in ('AVAILABLE', 'UNAVAILABLE')),
    note        text not null default '',
    updated_at  bigint not null,
    updated_by  text not null,
    primary key (employee_id, day)
);

create index employee_availability_day_employee on employee_availability (day, employee_id);

-- +goose Down
drop table employee_availability;
