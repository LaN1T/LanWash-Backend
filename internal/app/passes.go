package app

import (
	"context"
	"crypto/hmac"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/domain"
)

// Личный QR клиента для кассы меняется раз в сутки (в полночь по Москве) и после смены пароля.
// Код вычисляется из аккаунта, поэтому Android и веб показывают один и тот же код и хранить его не нужно.
// Формат: lanwash:pass:<userId>.<ГГГГММДД>.<подпись>. Снимок или фото кода перестаёт работать на следующий день.

const (
	clientPassPrefix = "lanwash:pass:"
	// clientPassGrace — после полуночи ещё 15 минут принимается вчерашний код: клиент мог открыть QR в 23:59.
	clientPassGrace = 15 * 60_000
)

// ClientPass — код для экрана личного QR; ValidUntil — начало следующих суток по Москве (epoch ms).
type ClientPass struct {
	Code       string `json:"code"`
	ValidUntil int64  `json:"validUntil"`
}

var (
	errClientPassInvalid = &domain.Error{Status: 410,
		Message: "QR-код устарел или недействителен. Попросите клиента заново открыть личный QR в приложении LanWash"}
	errLegacyClientQR = &domain.Error{Status: 410,
		Message: "Этот QR-код больше не принимается. Попросите клиента обновить приложение LanWash и показать личный QR"}
)

func passDay(ms int64) string { return domain.At(ms).Format("20060102") }

// ClientPass выдаёт клиенту сегодняшний код.
func (s *Service) ClientPass(ctx context.Context, a *Actor) (ClientPass, error) {
	if err := requireRole(a, domain.RoleClient); err != nil {
		return ClientPass{}, err
	}
	var epoch int
	if err := s.pool.QueryRow(ctx, `select pass_epoch from users where id = $1`, a.User.ID).Scan(&epoch); err != nil {
		return ClientPass{}, err
	}
	now := s.Now()
	day := passDay(now)
	return ClientPass{
		Code:       clientPassPrefix + a.User.ID + "." + day + "." + s.box.ClientPassMAC(a.User.ID, day, epoch),
		ValidUntil: domain.StartOfDay(now) + domain.DayMillis,
	}, nil
}

// ResolveClientPass — кассир сканирует личный QR клиента и получает его карточку для визита без записи.
func (s *Service) ResolveClientPass(ctx context.Context, a *Actor, code string) (ClientCard, error) {
	if err := requireRole(a, domain.RoleEmployee); err != nil {
		return ClientCard{}, err
	}
	clientID, err := s.clientFromPass(ctx, code)
	if err != nil {
		return ClientCard{}, err
	}
	return s.clientCard(ctx, a, clientID)
}

// clientFromPass проверяет подпись и день кода и возвращает id клиента.
func (s *Service) clientFromPass(ctx context.Context, code string) (string, error) {
	rest, ok := strings.CutPrefix(strings.TrimSpace(code), clientPassPrefix)
	parts := strings.Split(rest, ".")
	if !ok || len(parts) != 3 {
		return "", errClientPassInvalid
	}
	userID, day, mac := parts[0], parts[1], parts[2]
	now := s.Now()
	yesterday := day == passDay(now-domain.DayMillis) && now-domain.StartOfDay(now) < clientPassGrace
	if day != passDay(now) && !yesterday {
		return "", errClientPassInvalid
	}
	var epoch int
	err := s.pool.QueryRow(ctx, `select pass_epoch from users where id = $1 and role = 'CLIENT'`, userID).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", errClientPassInvalid
	}
	if err != nil {
		return "", err
	}
	if !hmac.Equal([]byte(mac), []byte(s.box.ClientPassMAC(userID, day, epoch))) {
		return "", errClientPassInvalid
	}
	return userID, nil
}
