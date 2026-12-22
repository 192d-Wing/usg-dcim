// Package localpw holds the one password policy + hash used by every
// writer of users.password_hash: the admin API and the offline
// first-administrator bootstrap.
package localpw

import (
	"errors"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
)

const (
	minRunes = 12
	maxBytes = 72 // bcrypt refuses longer inputs
)

// Policy errors. The messages are safe to show to the caller.
var (
	ErrTooShort = errors.New("password must be at least 12 characters")
	ErrTooLong  = errors.New("password must be at most 72 bytes")
)

// Hash checks the password against the policy and returns its bcrypt
// hash, at the cost auth's /auth/login path verifies.
func Hash(password string) (string, error) {
	if utf8.RuneCountInString(password) < minRunes {
		return "", ErrTooShort
	}
	if len(password) > maxBytes {
		return "", ErrTooLong
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	return string(h), err
}
