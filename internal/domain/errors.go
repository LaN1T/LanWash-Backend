package domain

import (
	"errors"
	"net/http"
)

// Error — ошибка, текст которой можно показать пользователю. Status — HTTP-код ответа.
type Error struct {
	Status  int
	Message string
}

func (e *Error) Error() string { return e.Message }

// Invalid — нарушено правило или неверный ввод (Kotlin require).
func Invalid(msg string) error { return &Error{http.StatusBadRequest, msg} }

// NotFound — объект не найден.
func NotFound(msg string) error { return &Error{http.StatusNotFound, msg} }

// Forbidden — у пользователя нет прав на действие.
func Forbidden(msg string) error { return &Error{http.StatusForbidden, msg} }

// Unauthorized — нужно войти заново.
func Unauthorized(msg string) error { return &Error{http.StatusUnauthorized, msg} }

// Conflict — состояние изменилось, действие нужно повторить с новыми данными.
func Conflict(msg string) error { return &Error{http.StatusConflict, msg} }

// Require возвращает Invalid(msg), если условие ложно. Повторяет Kotlin require.
func Require(ok bool, msg string) error {
	if ok {
		return nil
	}
	return Invalid(msg)
}

// AsError достаёт ошибку для пользователя из цепочки.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

var (
	ErrSignIn        = Unauthorized("Войдите в аккаунт")
	ErrWrongRole     = Forbidden("Действие недоступно для вашей роли")
	ErrEmployeeOff   = Forbidden("Доступ сотрудника отключён")
	ErrBadCredential = Unauthorized("Неверный телефон или пароль")
)
