package auth

import (
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	loginWindow = 15 * time.Minute
	// loginMaxPerSource is the attempts one address gets at one account.
	loginMaxPerSource = 10
	// loginMaxPerAccount holds across all addresses, because the source
	// address can come from a forwarded header and be forged. It is
	// higher so that one noisy source does not lock the owner out.
	loginMaxPerAccount = 50
)

// loginLimiter bounds password guesses per account in a fixed window.
// State is per process, so N replicas allow up to N times the limits.
// It only holds accounts that exist, which bounds its size: random email
// addresses can neither fill it nor push out a real account's count.
// The zero value is ready to use.
//
// COMPLIANCE MAPPING:
// - NIST 800-53: AC-7 (Unsuccessful Logon Attempts) — attempts limited per account and source
type loginLimiter struct {
	mu       sync.Mutex
	accounts map[uuid.UUID]*loginAttempts
}

type loginAttempts struct {
	start    time.Time
	total    int
	bySource map[string]int
	refused  bool // a refusal was already reported in this window
}

// begin counts an attempt before the password is checked, so parallel
// guesses cannot slip past the limit. When refused, retryAfter is how
// long the window still runs, and first is true once per window.
func (l *loginLimiter) begin(user uuid.UUID, source string, now time.Time) (ok bool, retryAfter time.Duration, first bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.accounts == nil {
		l.accounts = map[uuid.UUID]*loginAttempts{}
	}
	a := l.accounts[user]
	if a == nil || now.Sub(a.start) >= loginWindow {
		a = &loginAttempts{start: now, bySource: map[string]int{}}
		l.accounts[user] = a
	}
	if a.total >= loginMaxPerAccount || a.bySource[source] >= loginMaxPerSource {
		first = !a.refused
		a.refused = true
		return false, loginWindow - now.Sub(a.start), first
	}
	a.total++
	a.bySource[source]++
	return true, 0, false
}

// succeeded forgets the attempts from this source only, so the owner
// signing in does not give an attacker elsewhere a fresh allowance.
func (l *loginLimiter) succeeded(user uuid.UUID, source string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.accounts[user]; a != nil {
		a.total -= a.bySource[source]
		delete(a.bySource, source)
	}
}
