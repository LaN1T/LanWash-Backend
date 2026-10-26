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

func (s *Store) Delete(id string) {
	if p, err := s.path(id); err == nil {
		_ = os.Remove(p)
	}
}
