// Package media хранит загруженные фотографии на диске (volume контейнера).
package media

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"
)

const MaxSize = 10 << 20

var ErrType = errors.New("media: unsupported image type")
var ErrSize = errors.New("media: image larger than 10 MB")

var allowed = map[string]bool{"image/jpeg": true, "image/png": true, "image/webp": true}

var idPattern = regexp.MustCompile(`^media-[0-9a-f-]{36}$`)

type Store struct{ Dir string }

func (s *Store) path(id string) (string, error) {
	if !idPattern.MatchString(id) {
		return "", errors.New("bad media id")
	}
	return filepath.Join(s.Dir, id), nil
}

// Save записывает файл, проверяя тип по содержимому, а не по имени или заголовку.
func (s *Store) Save(id string, r io.Reader) (size int64, contentType string, err error) {
	target, err := s.path(id)
	if err != nil {
		return 0, "", err
	}
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return 0, "", err
	}
	buffered := bufio.NewReaderSize(r, 512)
	head, _ := buffered.Peek(512)
	contentType = http.DetectContentType(head)
	if !allowed[contentType] {
		return 0, "", ErrType
	}
	tmp, err := os.CreateTemp(s.Dir, ".upload-*")
	if err != nil {
		return 0, "", err
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	size, err = io.Copy(tmp, io.LimitReader(buffered, MaxSize+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return 0, "", err
	}
	if size > MaxSize {
		err = ErrSize
		return 0, "", err
	}
	if err = os.Rename(tmp.Name(), target); err != nil {
		return 0, "", fmt.Errorf("media: %w", err)
	}
	return size, contentType, nil
}

func (s *Store) Open(id string) (*os.File, error) {
	p, err := s.path(id)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

// Free — свободное место на диске с фото: байты и доля от размера раздела.
func (s *Store) Free() (bytes uint64, share float64, err error) {
	if err := os.MkdirAll(s.Dir, 0o750); err != nil {
		return 0, 0, err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.Dir, &st); err != nil {
		return 0, 0, err
	}
	free := st.Bavail * uint64(st.Bsize)
	total := st.Blocks * uint64(st.Bsize)
	if total == 0 {
		return free, 0, nil
	}
	return free, float64(free) / float64(total), nil
}

// Files — id сохранённых файлов старше before (для поиска файлов без записи в базе).
func (s *Store) Files(before time.Time) ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if !idPattern.MatchString(e.Name()) {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(before) {
			ids = append(ids, e.Name())
		}
	}
	return ids, nil
}

func (s *Store) Delete(id string) {
	if p, err := s.path(id); err == nil {
		_ = os.Remove(p)
	}
}
