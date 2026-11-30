package app

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

func (s *Service) AddCar(ctx context.Context, a *Actor, brand, model, plate, region string) (domain.Car, error) {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return domain.Car{}, err
	}
	car, err := validatedCar(brand, model, plate, region)
	if err != nil {
		return domain.Car{}, err
	}
	car.ID = auth.RandomID("car")
	car.UserID = a.User.ID
	err = s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, userKey(a.User.ID)); err != nil {
			return err
		}
		var duplicate, hasCars bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from cars where user_id = $1 and plate = $2 and region = $3),
			exists(select 1 from cars where user_id = $1)`, a.User.ID, car.Plate, car.Region).Scan(&duplicate, &hasCars); err != nil {
			return err
		}
		if duplicate {
			return domain.Invalid("Этот автомобиль уже добавлен")
		}
		car.IsDefault = !hasCars
		_, err := tx.Exec(ctx, `insert into cars (id, user_id, brand, model, plate, region, is_default, created_at)
			values ($1, $2, $3, $4, $5, $6, $7, $8)`, car.ID, car.UserID, car.Brand, car.Model, car.Plate, car.Region, car.IsDefault, now)
		return err
	})
	return car, err
}

func validatedCar(brand, model, plate, region string) (domain.Car, error) {
	brand, model = domain.Trim(brand), domain.Trim(model)
	if domain.Len(brand) < 2 || domain.Len(brand) > 50 || domain.Len(model) < 2 || domain.Len(model) > 50 ||
		domain.HasControl(brand) || domain.HasControl(model) {
		return domain.Car{}, domain.Invalid("Введите марку и модель от 2 до 50 символов")
	}
	normalized := domain.NormalizePlate(plate)
	if !domain.IsValidPlate(normalized) || !domain.IsValidRegion(region) {
		return domain.Car{}, domain.Invalid("Введите номер в формате А000АА и действующий код региона РФ")
	}
	return domain.Car{Brand: brand, Model: model, Plate: normalized, Region: region}, nil
}

func (s *Service) SetDefaultCar(ctx context.Context, a *Actor, id string) error {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, userKey(a.User.ID)); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update cars set is_default = (id = $2) where user_id = $1 and exists(select 1 from cars where id = $2 and user_id = $1)`,
			a.User.ID, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.NotFound("Автомобиль не найден")
		}
		return nil
	})
}

func (s *Service) DeleteCar(ctx context.Context, a *Actor, id string) error {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return err
	}
	return s.write(ctx, func(tx pgx.Tx, now int64) error {
		if err := db.Lock(ctx, tx, userKey(a.User.ID)); err != nil {
			return err
		}
		var exists, active bool
		if err := tx.QueryRow(ctx, `select exists(select 1 from cars where id = $1 and user_id = $2),
			exists(select 1 from appointments where car_id = $1 and status = 'EXPECTED')`, id, a.User.ID).Scan(&exists, &active); err != nil {
			return err
		}
		if !exists {
			return domain.NotFound("Автомобиль не найден")
		}
		if active {
			return domain.Invalid("Сначала отмените активные записи этого автомобиля")
		}
		if _, err := tx.Exec(ctx, `delete from cars where id = $1`, id); err != nil {
			return err
		}
		// Основным остаётся прежний основной автомобиль, иначе — первый добавленный.
		_, err := tx.Exec(ctx, `update cars set is_default = (id = coalesce(
			(select id from cars where user_id = $1 and is_default limit 1),
			(select id from cars where user_id = $1 order by created_at, id limit 1))) where user_id = $1`, a.User.ID)
		return err
	})
}
