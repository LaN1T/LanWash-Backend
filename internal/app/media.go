package app

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mixelka75/lanwash-backend/internal/auth"
	"github.com/mixelka75/lanwash-backend/internal/db"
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
	if kind == "receipt" {
		if a == nil {
			return "", domain.ErrSignIn
		}
		if a.User.Role != domain.RoleClient {
			return "", domain.ErrWrongRole
		}
	}
	id := auth.RandomID("media")
	err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		lockKey := "media-upload:anonymous"
		if a != nil {
			lockKey = userKey(a.User.ID)
		}
		if err := db.Lock(ctx, tx, lockKey); err != nil {
			return err
		}
		if err := s.checkUploadQuota(ctx, tx, a, 0); err != nil {
			return err
		}
		size, contentType, err := s.media.Save(id, r)
		if errors.Is(err, media.ErrType) {
			return domain.Invalid("Загрузите фотографию в формате JPEG, PNG или WebP")
		}
		if errors.Is(err, media.ErrSize) {
			return domain.Invalid("Фотография больше 10 МБ")
		}
		if err != nil {
			return err
		}
		if err := s.checkUploadQuota(ctx, tx, a, size); err != nil {
			s.media.Delete(id)
			return err
		}
		var uploader *string
		if a != nil {
			uploader = &a.User.ID
		}
		if _, err := tx.Exec(ctx, `insert into media (id, kind, content_type, size, uploader_id, created_at) values ($1, $2, $3, $4, $5, $6)`,
			id, kind, contentType, size, uploader, s.Now()); err != nil {
			s.media.Delete(id)
			return err
		}
		return nil
	})
	return id, err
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

// Квоты загрузок. Анонимные загрузки (материалы заявки) дополнительно ограничены по IP на уровне HTTP.
const (
	uploadsPerDay       = 100
	uploadBytesPerDay   = 300 << 20
	uploadBytesTotal    = 1 << 30 // всё, что пользователь хранит, включая прикреплённые фото
	anonymousPoolBytes  = 2 << 30 // неприкреплённые анонимные загрузки суммарно
	minFreeDiskBytes    = 1 << 30 // меньше 1 ГБ или 5 % свободного места — новые фото не принимаются
	minFreeDiskShare    = 0.05
	mediaSweepBatch     = 500
	mediaOrphanGraceDay = 1
)

var errStorageFull = &domain.Error{Status: 507, Message: "Хранилище фотографий заполнено. Попробуйте позже"}

// checkUploadQuota: место на диске, дневная квота пользователя, общий объём анонимных загрузок.
func (s *Service) checkUploadQuota(ctx context.Context, q db.Q, a *Actor, additionalBytes int64) error {
	if free, share, err := s.media.Free(); err == nil && (free < minFreeDiskBytes || share < minFreeDiskShare) {
		s.log.Error("media disk almost full", "free_bytes", free, "free_share", share)
		return errStorageFull
	}
	since := s.Now() - domain.DayMillis
	if a != nil {
		var count int
		var size, total int64
		if err := q.QueryRow(ctx, `select count(*) filter (where created_at >= $2)::int,
			coalesce(sum(size) filter (where created_at >= $2), 0)::bigint, coalesce(sum(size), 0)::bigint
			from media where uploader_id = $1`, a.User.ID, since).Scan(&count, &size, &total); err != nil {
			return err
		}
		if count >= uploadsPerDay || size >= uploadBytesPerDay || size+additionalBytes > uploadBytesPerDay {
			return &domain.Error{Status: 429, Message: "Слишком много фотографий за сутки. Попробуйте завтра"}
		}
		if total >= uploadBytesTotal || total+additionalBytes > uploadBytesTotal {
			return &domain.Error{Status: 429, Message: "Достигнут предел хранения фотографий. Напишите в поддержку"}
		}
		return nil
	}
	var pending int64
	if err := q.QueryRow(ctx, `select coalesce(sum(size), 0)::bigint from media where uploader_id is null and not attached`).Scan(&pending); err != nil {
		return err
	}
	if pending >= anonymousPoolBytes || pending+additionalBytes > anonymousPoolBytes {
		return &domain.Error{Status: 429, Message: "Сервер занят. Попробуйте отправить заявку позже"}
	}
	return nil
}

// mediaUnused — на файл не ссылается ни мойка, ни заявка, ни чек. Флаг attached для удаления не важен:
// удаляется только то, на что нет ни одной ссылки.
const mediaUnused = `not exists(select 1 from washes w where w.logo_media = m.id or w.cover_media = m.id)
	and not exists(select 1 from wash_applications a where a.logo_media = m.id or a.cover_media = m.id or m.id = any(a.photo_media))
	and not exists(select 1 from receipt_claims r where r.photo_media = m.id)`

// cleanupMedia удаляет загрузки старше суток, на которые ничего не ссылается: брошенные формы и заменённые логотипы.
// Строки блокируются (прикрепление тоже берёт блокировку строки media), затем ссылки проверяются ещё раз новым снимком —
// так фото, прикреплённое в момент очистки, не удалится. Файлы стираются после фиксации транзакции.
func (s *Service) cleanupMedia(ctx context.Context, now int64) {
	var ids []string
	err := db.Tx(ctx, s.pool, func(tx pgx.Tx) error {
		ids = nil
		locked, err := db.Column[string](ctx, tx, `select m.id from media m where m.created_at < $1 and `+mediaUnused+`
			order by m.created_at limit $2 for update skip locked`, now-mediaOrphanGraceDay*domain.DayMillis, mediaSweepBatch)
		if err != nil || len(locked) == 0 {
			return err
		}
		ids, err = db.Column[string](ctx, tx, `delete from media m where m.id = any($1) and `+mediaUnused+` returning m.id`, locked)
		return err
	})
	if err != nil {
		s.log.Warn("media cleanup", "err", err)
		return
	}
	for _, id := range ids {
		s.media.Delete(id)
	}
	if len(ids) > 0 {
		s.log.Info("media cleanup", "deleted", len(ids))
	}
}

// sweepMediaFiles раз в сутки удаляет файлы, у которых нет строки в media (сбой между записью файла и строки).
func (s *Service) sweepMediaFiles(ctx context.Context, now int64) {
	files, err := s.media.Files(time.UnixMilli(now - mediaOrphanGraceDay*domain.DayMillis))
	if err != nil {
		s.log.Warn("media sweep", "err", err)
		return
	}
	for len(files) > 0 {
		batch := files[:min(len(files), mediaSweepBatch)]
		files = files[len(batch):]
		var known []string
		if err := s.pool.QueryRow(ctx, `select coalesce(array_agg(id), '{}') from media where id = any($1)`, batch).Scan(&known); err != nil {
			s.log.Warn("media sweep", "err", err)
			return
		}
		exists := make(map[string]bool, len(known))
		for _, id := range known {
			exists[id] = true
		}
		for _, id := range batch {
			if !exists[id] {
				s.media.Delete(id)
				s.log.Info("media sweep: file without row deleted", "media", id)
			}
		}
	}
}
