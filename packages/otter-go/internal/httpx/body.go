package httpx

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
)

// MiB is the unit LimitBody's limits are given in.
const MiB = 1 << 20

// LimitBody reads the body before the handler runs and answers 413 when
// it is over limit(r), a whole number of MiB. The handlers cannot: they
// report every body error as a 400. Put it after authentication, so only
// signed-in callers get a body buffered. r.ContentLength stays as sent.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SC-5 (Denial-of-Service Protection) — request bodies are bounded
func LimitBody(limit func(*http.Request) int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			most := limit(r)
			tooLarge := func() {
				Error(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body is larger than %d MiB", most/MiB))
			}
			if r.ContentLength > most {
				tooLarge()
				return
			}
			body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, most))
			var over *http.MaxBytesError
			switch {
			case errors.As(err, &over):
				tooLarge()
				return
			case err != nil:
				Error(w, http.StatusBadRequest, "bad request body")
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			next.ServeHTTP(w, r)
		})
	}
}

// DecodeOptionalJSON decodes a body the client may leave out. An empty
// body leaves dst alone, whether or not a length was sent (a chunked body
// has none). Anything else must parse; if not, it writes 400 and returns
// false.
func DecodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		return true
	}
	body := bufio.NewReader(r.Body)
	if _, err := body.Peek(1); errors.Is(err, io.EOF) {
		return true
	}
	if err := json.NewDecoder(body).Decode(dst); err != nil {
		Error(w, http.StatusBadRequest, "bad request body")
		return false
	}
	return true
}
