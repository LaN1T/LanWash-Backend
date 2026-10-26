package app

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/domain"
	"github.com/mixelka75/lanwash-backend/internal/media"
)

// Виды загрузок: логотип и обложка мойки, фото к заявке на подключение, фото чека.
var mediaKinds = map[string]bool{"logo": true, "cover": true, "application": true, "receipt": true}

// UploadMedia сохраняет фото. Без входа можно загрузить только материалы заявки на подключение мойки.
func (s *Service) UploadMedia(ctx context.Context, a *Actor, kind string, r io.Reader) (string, error) {
	if !mediaKinds[kind] {
		return "", domain.Invalid("Неизвестный тип файла")
	}
	if a == nil && kind == "receipt" {
		return "", domain.ErrSignIn
	}
	id := auth.RandomID("media")
	size, contentType, err := s.media.Save(id, r)
	if errors.Is(err, media.ErrType) {
		return "", domain.Invalid("Загрузите фотографию в формате JPEG, PNG или WebP")
	}
	if errors.Is(err, media.ErrSize) {
		return "", domain.Invalid("Фотография больше 10 МБ")
	}
	if err != nil {
		return "", err
	}
	var uploader *string
	if a != nil {
		uploader = &a.User.ID
	}
	if _, err := s.pool.Exec(ctx, `insert into media (id, kind, content_type, size, uploader_id, created_at) values ($1, $2, $3, $4, $5, $6)`,
		id, kind, contentType, size, uploader, s.Now()); err != nil {
		s.media.Delete(id)
		return "", err
	}
	return id, nil
}

// attachMedia привязывает загруженный файл к объекту. Файл должен быть своим (или анонимным для заявки) и ещё не использованным.
func attachMedia(ctx context.Context, tx pgx.Tx, a *Actor, id, kind string) error {
	var uploader *string
	err := tx.QueryRow(ctx, `select uploader_id from media where id = $1 and kind = $2 and not attached for update`, id, kind).Scan(&uploader)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.Invalid("Фотография недоступна. Загрузите её ещё раз")
	}
	if err != nil {
		return err
	}
	if uploader != nil && (a == nil || *uploader != a.User.ID) {
		return domain.Invalid("Фотография недоступна. Загрузите её ещё раз")
	}
	_, err = tx.Exec(ctx, `update media set attached = true where id = $1`, id)
	return err
}

type MediaFile struct {
	File        *os.File
	ContentType string
}

// OpenMedia отдаёт файл. Логотипы, обложки и фото заявок — по ссылке; фото чека видят клиент, сотрудники мойки и владелец.
func (s *Service) OpenMedia(ctx context.Context, a *Actor, id string) (*MediaFile, error) {
	var kind, contentType string
	var uploader *string
	err := s.pool.QueryRow(ctx, `select kind, content_type, uploader_id from media where id = $1`, id).Scan(&kind, &contentType, &uploader)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.NotFound("Файл не найден")
	}
	if err != nil {
		return nil, err
	}
	if kind == "receipt" {
		if a == nil {
			return nil, domain.ErrSignIn
		}
		allowed := uploader != nil && *uploader == a.User.ID || a.User.Role == domain.RoleAdmin
		if !allowed {
			var washID string
			err := s.pool.QueryRow(ctx, `select wash_id from receipt_claims where photo_media = $1`, id).Scan(&washID)
			if err == nil {
				allowed, err = mayManageWash(ctx, s.pool, a, washID)
			}
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return nil, err
			}
		}
		if !allowed {
			return nil, domain.NotFound("Файл не найден")
		}
	}
	f, err := s.media.Open(id)
	if err != nil {
		return nil, domain.NotFound("Файл не найден")
	}
	return &MediaFile{File: f, ContentType: contentType}, nil
}

// cleanupMedia удаляет файлы, которые загрузили, но так и не прикрепили за сутки.
func (s *Service) cleanupMedia(ctx context.Context, now int64) {
	rows, err := s.pool.Query(ctx, `delete from media where not attached and created_at < $1 returning id`, now-domain.DayMillis)
	if err != nil {
		s.log.Warn("media cleanup", "err", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			s.media.Delete(id)
		}
	}
}
