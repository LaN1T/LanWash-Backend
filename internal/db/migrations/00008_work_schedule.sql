-- +goose Up
alter table employee_availability
    add column start_minute integer,
    add column end_minute integer,
    add constraint employee_availability_shift_bounds check (
        (start_minute is null and end_minute is null)
        or (start_minute is not null and end_minute is not null
            and start_minute >= 0 and end_minute <= 1440 and start_minute < end_minute)
    );

-- +goose Down
alter table employee_availability
    drop constraint employee_availability_shift_bounds,
    drop column end_minute,
    drop column start_minute;
