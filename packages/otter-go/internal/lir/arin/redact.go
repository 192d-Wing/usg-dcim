// API key redaction. Reg-RWS takes the key as a URL parameter, so
// net/http and net/url quote it in their errors and a server or proxy
// can echo it back. Client errors end up in the worker log and in
// arin_last_error, which the API returns, so the client removes the key
// before anything leaves it. The same path makes the text storable.
//
// This covers error text and RawXML only.
// POAM: the key is stored in plaintext in system_settings (SC-28), and
// an http:// endpoint is accepted and sends it in clear text (SC-8).
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SI-11 (Error Handling) — ARIN API key kept out of client errors, in the encodings listed at keyPattern
// - NIST 800-53: IA-5 (Authenticator Management) — and so out of the worker log and arin_last_error
package arin

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"
)

const redactedKey = "[REDACTED]"

// maxErrorText caps the text after the error class, in bytes. With the
// class it stays well inside
// arin_last_error, a VARCHAR(2048); Postgres rejects a longer value
// rather than cutting it, and then the attempt is never recorded.
const maxErrorText = 1024

const truncatedMark = "...[truncated]"

// keyPattern matches key with each character raw, percent-encoded,
// XML-escaped or backslash-quoted, ignoring case. Matching per
// character covers encoders that disagree on which characters to
// escape. Not matched: JSON \u escapes, double percent-encoding, and a
// key the server already cut short. The first two only matter for keys
// with characters other than letters, digits and hyphens. Returns nil
// for a blank key, which the client refuses to send anyway.
func keyPattern(key string) *regexp.Regexp {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	var b strings.Builder
	b.WriteString("(?i)")
	for _, r := range key {
		raw := string(r)
		alts := []string{
			regexp.QuoteMeta(raw),
			"%" + strings.ReplaceAll(fmt.Sprintf("% X", raw), " ", "%"),
			fmt.Sprintf("&#0*%d;", r),
			fmt.Sprintf("&#x0*%x;", r),
		}
		switch r {
		case ' ':
			alts = append(alts, `\+`)
		case '&':
			alts = append(alts, "&amp;")
		case '<':
			alts = append(alts, "&lt;")
		case '>':
			alts = append(alts, "&gt;")
		case '"':
			alts = append(alts, "&quot;")
		case '\'':
			alts = append(alts, "&apos;")
		}
		b.WriteString(`\\?(?:` + strings.Join(alts, "|") + ")")
	}
	return regexp.MustCompile(b.String())
}

// redact replaces the API key in s, in the encodings keyPattern lists.
func (c *Client) redact(s string) string {
	if c.keyRE == nil {
		return s
	}
	return c.keyRE.ReplaceAllLiteralString(s, redactedKey)
}

// safeCause describes a net/http or net/url error without the request
// URL. *url.Error quotes the full URL, so only the error it wraps is
// kept (timeout, DNS, TLS, bad port). That text can quote a URL as well,
// so callers pass the result through errorf, which redacts. Returns a
// string so the original error can't be wrapped and exposed through
// errors.As.
func safeCause(err error) string {
	var ue *url.Error
	for errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	return err.Error()
}

// errorf builds every error that carries outside text: class, then the
// message with the key redacted, made valid for a Postgres text column
// and cut to maxErrorText. Redaction comes first so that neither step
// can split the key and hide it from the pattern.
func (c *Client) errorf(class error, format string, args ...any) error {
	return fmt.Errorf("%w: %s", class, storableText(c.redact(fmt.Sprintf(format, args...))))
}

// storableText replaces what Postgres rejects in text (NUL and invalid
// UTF-8) and truncates on a character boundary.
func storableText(s string) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", "\uFFFD"), "\uFFFD")
	if len(s) <= maxErrorText {
		return s
	}
	cut := maxErrorText
	for !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncatedMark
}
