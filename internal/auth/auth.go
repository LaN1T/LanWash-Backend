// Package auth — хэши паролей, токены сессий и шифрование временных паролей.
package auth

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// Параметры argon2id по рекомендации OWASP (19 МиБ, 2 прохода).
const (
	argonMemory  = 19 * 1024
	argonTime    = 2
	argonThreads = 1
	argonKeyLen  = 32
	saltLen      = 16
)

var b64 = base64.RawStdEncoding

// argonSlots ограничивает число одновременных вычислений argon2id. Каждое занимает 19 МиБ, и без ограничения
// три десятка одновременных входов съедают больше памяти, чем есть у контейнера API (256 МБ).
var argonSlots = make(chan struct{}, 4)

// argonWait — сколько запрос ждёт свободного вычисления, прежде чем получить ErrBusy.
const argonWait = 10 * time.Second

// ErrBusy — все вычисления пароля заняты дольше argonWait: сервер перегружен входами.
var ErrBusy = errors.New("password hashing is busy")

func withArgon(f func()) error {
	timer := time.NewTimer(argonWait)
	defer timer.Stop()
	select {
	case argonSlots <- struct{}{}:
	case <-timer.C:
		return ErrBusy
	}
	defer func() { <-argonSlots }()
	f()
	return nil
}

func HashPassword(password string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	var key []byte
	if err := withArgon(func() { key = argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen) }); err != nil {
		return "", err
	}
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key)), nil
}

// CheckPassword сверяет пароль с хешем. Ошибка — только ErrBusy (сервер перегружен), неверный пароль — false без ошибки.
func CheckPassword(password, encoded string) (bool, error) {
	parts := strings.Split(encoded, "$")
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false, nil
	}
	var memory, iterations uint32
	var threads uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &iterations, &threads); err != nil {
		return false, nil
	}
	// Параметры берутся из хеша; разумный потолок не даёт одной записи занять всю память.
	if memory > 64*1024 || iterations > 10 || threads > 4 {
		return false, nil
	}
	salt, err1 := b64.DecodeString(parts[4])
	want, err2 := b64.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 || len(want) > 64 {
		return false, nil
	}
	var got []byte
	if err := withArgon(func() { got = argon2.IDKey([]byte(password), salt, iterations, memory, threads, uint32(len(want))) }); err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare(got, want) == 1, nil
}

// dummyHash выравнивает время ответа, когда телефона нет в базе. Считается без очереди: при старте сервера запросов ещё нет.
var dummyHash = func() string {
	salt := make([]byte, saltLen)
	key := argon2.IDKey([]byte("lanwash-timing-equalizer"), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemory, argonTime, argonThreads,
		b64.EncodeToString(salt), b64.EncodeToString(key))
}()

// BurnPasswordCheck тратит то же время, что и проверка настоящего пароля.
func BurnPasswordCheck(password string) error {
	_, err := CheckPassword(password, dummyHash)
	return err
}

// NewToken — непрозрачный токен сессии и его SHA-256 для хранения в базе.
func NewToken() (token string, hash []byte, err error) {
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", nil, err
	}
	token = base64.RawURLEncoding.EncodeToString(raw)
	return token, HashToken(token), nil
}

func HashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// RandomID — UUIDv4 с префиксом, как newId() в Android-приложении.
func RandomID(prefix string) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%s-%x-%x-%x-%x-%x", prefix, b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// TemporaryPassword — 4 буквы и 4 цифры без похожих символов (generateTemporaryPassword в Android).
func TemporaryPassword() string {
	const letters = "abcdefghjkmnpqrstuvwxyz"
	const digits = "23456789"
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	out := make([]byte, 8)
	for i := range 4 {
		out[i] = letters[int(b[i])%len(letters)]
		out[4+i] = digits[int(b[4+i])%len(digits)]
	}
	return string(out)
}

// Box шифрует короткие секреты (временные пароли) ключом приложения, AES-256-GCM, и подписывает CSRF-токены (HMAC-SHA256).
type Box struct {
	aead   cipher.AEAD
	macKey [32]byte
	// passKey подписывает суточный QR клиента; отдельный ключ, чтобы подпись QR нельзя было выдать за CSRF-токен и наоборот.
	passKey [32]byte
}

func NewBox(secret string) (*Box, error) {
	if len(secret) < 32 {
		return nil, errors.New("APP_SECRET должен быть не короче 32 символов")
	}
	key := sha256.Sum256([]byte("lanwash-box:" + secret))
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead, macKey: sha256.Sum256([]byte("lanwash-csrf:" + secret)),
		passKey: sha256.Sum256([]byte("lanwash-pass:" + secret))}, nil
}

// CSRFToken — токен, привязанный к сессии: веб-клиент с cookie-сессией шлёт его в X-CSRF-Token.
// Хранить не нужно — сервер пересчитывает его из хэша сессии.
func (b *Box) CSRFToken(sessionHash []byte) string {
	m := hmac.New(sha256.New, b.macKey[:])
	m.Write(sessionHash)
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// CheckCSRF сравнивает токен за постоянное время.
func (b *Box) CheckCSRF(sessionHash []byte, token string) bool {
	return token != "" && hmac.Equal([]byte(b.CSRFToken(sessionHash)), []byte(token))
}

func (b *Box) Seal(plain string) string {
	if plain == "" {
		return ""
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		panic(err)
	}
	return base64.RawStdEncoding.EncodeToString(b.aead.Seal(nonce, nonce, []byte(plain), nil))
}

func (b *Box) Open(sealed string) string {
	if sealed == "" {
		return ""
	}
	raw, err := base64.RawStdEncoding.DecodeString(sealed)
	if err != nil || len(raw) < b.aead.NonceSize() {
		return ""
	}
	plain, err := b.aead.Open(nil, raw[:b.aead.NonceSize()], raw[b.aead.NonceSize():], nil)
	if err != nil {
		return ""
	}
	return string(plain)
}

// ClientPassMAC — подпись личного QR клиента: пользователь, день по Москве (ГГГГММДД) и поколение кода,
// которое растёт при смене пароля. 128 бит, base64url.
func (b *Box) ClientPassMAC(userID, day string, epoch int) string {
	m := hmac.New(sha256.New, b.passKey[:])
	m.Write([]byte(userID + "|" + day + "|" + strconv.Itoa(epoch)))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil)[:16])
}
