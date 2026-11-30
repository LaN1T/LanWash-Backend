package app

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
	"github.com/mixelka75/lanwash-backend/internal/domain"
)

func (s *Service) ActivateNetwork(ctx context.Context, a *Actor, name string) (domain.WashNetwork, error) {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return domain.WashNetwork{}, err
	}
	name = domain.Trim(name)
	if domain.Len(name) < 2 || domain.Len(name) > 60 {
		return domain.WashNetwork{}, domain.Invalid("Введите название сети от 2 до 60 символов")
	}
	var result domain.WashNetwork
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		ownerID := a.User.Owner()
		if err := db.Lock(ctx, tx, ownerKey(ownerID)); err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*)::int from washes where owner_id = $1 and published`, ownerID).Scan(&count); err != nil {
			return err
		}
		if count < 1 {
			return domain.Invalid("Сначала опубликуйте первую мойку")
		}
		existing, err := db.One[domain.WashNetwork](ctx, tx, `select `+networkCols+` from networks where owner_id = $1 and active order by created_at desc limit 1`, ownerID)
		if err != nil {
			return err
		}
		if existing != nil && existing.ActiveAt(now) {
			return domain.Invalid("Сеть уже активна")
		}
		if existing != nil {
			return domain.Invalid("Пробный период уже был использован. Продлите сеть по счёту")
		}
		validUntil := now + 30*domain.DayMillis
		price := domain.NetworkPrice(count)
		if existing == nil {
			result = domain.WashNetwork{ID: auth.RandomID("network"), OwnerID: ownerID, Name: name, Price: price, WashCount: count,
				CreatedAt: now, Active: true, ValidUntil: validUntil, BillingPeriod: domain.NetworkTrial}
			_, err = tx.Exec(ctx, `insert into networks (id, owner_id, name, price, wash_count, created_at, active, valid_until, billing_period)
				values ($1, $2, $3, $4, $5, $6, true, $7, 'TRIAL')`, result.ID, ownerID, name, price, count, now, validUntil)
			return err
		}
		result = *existing
		result.Name, result.Price, result.WashCount, result.CreatedAt, result.Active, result.ValidUntil, result.BillingPeriod = name, price, count, now, true, validUntil, domain.NetworkTrial
		_, err = tx.Exec(ctx, `update networks set name = $2, price = $3, wash_count = $4, created_at = $5, active = true,
			valid_until = $6, billing_period = 'TRIAL' where id = $1`, existing.ID, name, price, count, now, validUntil)
		return err
	})
	return result, err
}

func (s *Service) CreateNetworkInvoice(ctx context.Context, a *Actor, period domain.NetworkPeriod) (domain.NetworkInvoice, error) {
	if err := requireRole(a, domain.RoleOwner); err != nil {
		return domain.NetworkInvoice{}, err
	}
	var result domain.NetworkInvoice
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		ownerID := a.User.Owner()
		if err := db.Lock(ctx, tx, ownerKey(ownerID)); err != nil {
			return err
		}
		network, err := db.One[domain.WashNetwork](ctx, tx, `select `+networkCols+` from networks where owner_id = $1 and active order by created_at desc limit 1`, ownerID)
		if err != nil {
			return err
		}
		if network == nil {
			return domain.Invalid("Сначала активируйте бесплатные 30 дней сети")
		}
		var count int
		if err := tx.QueryRow(ctx, `select count(*)::int from washes where owner_id = $1 and published`, ownerID).Scan(&count); err != nil {
			return err
		}
		if count < 1 {
			return domain.Invalid("Сначала опубликуйте первую мойку")
		}
		amount, err := domain.NetworkInvoicePrice(count, period)
		if err != nil {
			return err
		}
		existing, err := db.One[domain.NetworkInvoice](ctx, tx, `select `+invoiceCols+` from network_invoices
			where network_id = $1 and period = $2 and status = 'REQUESTED'`, network.ID, period)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.Amount != amount || existing.WashCount != count {
				if err := tx.QueryRow(ctx, `update network_invoices set amount = $2, wash_count = $3 where id = $1 returning id`, existing.ID, amount, count).Scan(new(string)); err != nil {
					return err
				}
				existing.Amount, existing.WashCount = amount, count
			}
			result = *existing
			return nil
		}
		result = domain.NetworkInvoice{ID: auth.RandomID("invoice"), NetworkID: network.ID, OwnerID: ownerID, Period: period,
			Amount: amount, WashCount: count, Status: "REQUESTED", CreatedAt: now}
		_, err = tx.Exec(ctx, `insert into network_invoices (id, network_id, owner_id, period, amount, wash_count, status, created_at)
			values ($1, $2, $3, $4, $5, $6, 'REQUESTED', $7)`, result.ID, result.NetworkID, ownerID, period, amount, count, now)
		return err
	})
	return result, err
}

func (s *Service) NetworkInvoices(ctx context.Context, a *Actor) ([]domain.NetworkInvoice, error) {
	if a == nil {
		return nil, domain.ErrSignIn
	}
	if a.User.Role != domain.RoleOwner && a.User.Role != domain.RoleAdmin {
		return nil, domain.ErrWrongRole
	}
	ownerID := ""
	if a.User.Role == domain.RoleOwner {
		ownerID = a.User.Owner()
	}
	invoices, err := db.All[domain.NetworkInvoice](ctx, s.pool, `select `+invoiceCols+` from network_invoices
		where ($1 = '' or owner_id = $1) order by created_at desc limit 100`, ownerID)
	return invoices, err
}

func (s *Service) MarkNetworkInvoicePaid(ctx context.Context, a *Actor, invoiceID string) (domain.NetworkInvoice, error) {
	if err := requireRole(a, domain.RoleAdmin); err != nil {
		return domain.NetworkInvoice{}, err
	}
	var result domain.NetworkInvoice
	err := s.write(ctx, func(tx pgx.Tx, now int64) error {
		invoice, err := db.One[domain.NetworkInvoice](ctx, tx, `select `+invoiceCols+` from network_invoices where id = $1 for update`, invoiceID)
		if err != nil {
			return err
		}
		if invoice == nil {
			return domain.NotFound("Счёт не найден")
		}
		if invoice.Status == "PAID" {
			result = *invoice
			return nil
		}
		if invoice.Status != "REQUESTED" {
			return domain.Invalid("Счёт уже обработан")
		}
		if err := db.Lock(ctx, tx, ownerKey(invoice.OwnerID)); err != nil {
			return err
		}
		network, err := db.One[domain.WashNetwork](ctx, tx, `select `+networkCols+` from networks where id = $1 for update`, invoice.NetworkID)
		if err != nil {
			return err
		}
		if network == nil {
			return domain.NotFound("Сеть не найдена")
		}
		var published int
		if err := tx.QueryRow(ctx, `select count(*)::int from washes where owner_id = $1 and published`, invoice.OwnerID).Scan(&published); err != nil {
			return err
		}
		expected, err := domain.NetworkInvoicePrice(published, invoice.Period)
		if err != nil {
			return err
		}
		if invoice.WashCount != published || invoice.Amount != expected {
			return domain.Invalid("Состав сети или цена изменились. Сформируйте актуальный счёт")
		}
		months := 1
		if invoice.Period == domain.NetworkYear {
			months = 10
		}
		base := max(network.ValidUntil, now)
		validUntil := time.UnixMilli(base).In(domain.Zone).AddDate(0, months, 0).UnixMilli()
		if _, err := tx.Exec(ctx, `update networks set active = true, price = $2, wash_count = $3, valid_until = $4, billing_period = $5 where id = $1`,
			network.ID, domain.NetworkPrice(invoice.WashCount), invoice.WashCount, validUntil, invoice.Period); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update network_invoices set status = 'PAID', paid_at = $2 where id = $1`, invoice.ID, now); err != nil {
			return err
		}
		invoice.Status, invoice.PaidAt = "PAID", &now
		result = *invoice
		return nil
	})
	return result, err
}
