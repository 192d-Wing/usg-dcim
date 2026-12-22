package localpw

import (
	"errors"
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

func TestHash(t *testing.T) {
	cases := []struct {
		name, in string
		want     error
	}{
		{"empty", "", ErrTooShort},
		{"11 chars", strings.Repeat("a", 11), ErrTooShort},
		{"12 chars", strings.Repeat("a", 12), nil},
		{"72 bytes", strings.Repeat("a", 72), nil},
		{"73 bytes", strings.Repeat("a", 73), ErrTooLong},
	}
	for _, c := range cases {
		h, err := Hash(c.in)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
		}
		if c.want == nil && bcrypt.CompareHashAndPassword([]byte(h), []byte(c.in)) != nil {
			t.Errorf("%s: hash does not verify", c.name)
		}
	}
}
