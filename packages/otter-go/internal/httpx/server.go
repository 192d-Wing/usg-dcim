package httpx

import (
	"net/http"
	"time"
)

// RequestTimeout is how long the API services work on one request. After
// it the request's context ends, and every database call with it.
const RequestTimeout = 30 * time.Second

// NewServer bounds how long a client can hold a connection.
//
// ReadTimeout covers the body and must stay above RequestTimeout plus
// ReadHeaderTimeout: when it passes, net/http also cancels a request that
// is still being handled. An upload that needs longer could not be saved
// anyway, because RequestTimeout runs while the body arrives.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: SC-5 (Denial-of-Service Protection) — unfinished requests and idle connections are closed
func NewServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       40 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
}
