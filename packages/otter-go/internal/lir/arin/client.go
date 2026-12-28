// ARIN Reg-RWS HTTP client — submit reassign-detailed requests for
// approved LIR allocations.
//
// The Reg-RWS API takes XML payloads and an apikey URL parameter
// (no bearer header). On success, ARIN returns a NetBlock element
// with the assigned NetHandle; the worker stamps that handle on the
// allocation. On failure (4xx), ARIN returns an Error element with
// a message — the worker stores it in arin_last_error so the NIC can
// triage. The error class decides whether the worker retries; see
// ErrTransient and the classes after it.
//
// Endpoint base comes from the system_settings row
// `arin.regrws.endpoint`. Defaults to ARIN's OT&E (test) environment
// — operators flip a different setting to point at the production
// endpoint once they're ready.
//
// Reference: https://www.arin.net/resources/manage/regrws/methods/
//
// XML schema for reassign-detailed:
// https://www.arin.net/resources/manage/regrws/payloads/#net-payload-detailed
package arin

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	dbq "github.com/usg-dcim/packages/otter-go/db/generated"
)

// EndpointOTE is the ARIN OT&E (Operational Test & Evaluation)
// endpoint — sandboxed against the live registry. The default until
// an operator flips the system_settings row.
const EndpointOTE = "https://reg.ote.arin.net"

// EndpointProd is the production endpoint. Set
// system_settings.arin.regrws.endpoint to this string to go live.
const EndpointProd = "https://reg.arin.net"

// Config bundles everything the client needs at construction time.
// Operators rotate APIKey by upserting the system_settings row;
// callers re-Load before each tick to pick up rotations without a
// restart.
type Config struct {
	Endpoint string
	APIKey   string
	Enabled  bool
	// Timeout bounds a single ARIN call. ARIN's stated response time
	// is "near real time" but transient slowness happens; a 30s cap
	// keeps a stuck call from starving the worker loop.
	Timeout time.Duration
}

// Client wraps a stdlib http.Client with the ARIN-specific request
// + response shape. Safe for concurrent use.
type Client struct {
	cfg   Config
	http  *http.Client
	keyRE *regexp.Regexp // matches cfg.APIKey; see redact
}

// NewClient constructs a Client. Pass http=nil to use a default
// timeout-bounded client; pass a custom *http.Client (e.g. with an
// instrumented RoundTripper) to share transport state.
//
// Redirects are never followed, whatever h says: net/http would send
// the apikey URL to the target as Referer, repost the payload there on
// 307/308, and turn a DELETE into a GET on 301-303. A 3xx is reported
// as a configuration error so the operator fixes the endpoint setting.
func NewClient(cfg Config, h *http.Client) *Client {
	if cfg.Timeout == 0 {
		cfg.Timeout = 30 * time.Second
	}
	if h == nil {
		h = &http.Client{Timeout: cfg.Timeout}
	}
	hc := *h // copy, so the caller's client keeps following redirects
	if hc.Transport == nil {
		hc.Transport = defaultTransport
	}
	hc.Transport = noRedirect{base: hc.Transport}
	return &Client{cfg: cfg, http: &hc, keyRE: keyPattern(cfg.APIKey)}
}

// defaultTransport speaks HTTP/1.1 only. Go's HTTP/2 client resends a
// request by itself after REFUSED_STREAM or GOAWAY, up to thousands of
// times per call, and a submission must go out once. HTTP/1.1 resends
// only on a reused connection, which do never leaves behind.
var defaultTransport = http1Transport(http.DefaultTransport.(*http.Transport))

// http1Transport returns a copy of base that speaks only HTTP/1.1. The
// TLS protocol list must match Protocols: Clone copies an "h2" entry,
// and a server that picks it would be sent HTTP/1.1 it cannot read.
func http1Transport(base *http.Transport) *http.Transport {
	t := base.Clone()
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{}
	}
	t.TLSClientConfig.NextProtos = []string{"http/1.1"}
	return t
}

// noRedirect drops the Location header, without which http.Client
// returns a 3xx as is. CheckRedirect is not enough: http.Client parses
// Location first, and a bad one would hide the status behind an error
// that looks like a lost response.
type noRedirect struct{ base http.RoundTripper }

func (n noRedirect) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := n.base.RoundTrip(req)
	if resp != nil {
		resp.Header.Del("Location")
	}
	return resp, err
}

// contentTypeXML is the MIME type Reg-RWS sends and accepts. Set on
// both the request Content-Type (POST payloads) and the response
// Accept header.
const contentTypeXML = "application/xml"

// maxResponseBytes caps how much of a response is read. A Reg-RWS net
// payload is a few KB.
const maxResponseBytes = 1 << 20

// fmtArinHTTPErr is the canonical "arin http %d: %s" template (after
// the error class) used by both classifyResponse (submit) and
// classifyRemoveResponse (delete). Keeps the error shape consistent
// across directions so operator dashboards can parse a single format.
const fmtArinHTTPErr = "arin http %d: %s"

// Every client error wraps exactly one of the classes below. The
// message keeps the original cause for logging, minus the request URL
// and API key.
//
// ErrTransient marks an error the worker retries per the backoff
// schedule: the request never left, or ARIN answered 408, 429 or 5xx.
// For a removal it also covers a lost response, because repeating a
// DELETE is harmless.
var ErrTransient = errors.New("arin transient error")

// ErrConfig marks a problem that would hit every row: integration off,
// missing key, bad endpoint, 3xx, 401, 403. Retried like ErrTransient,
// so that one bad setting doesn't strand the whole queue.
var ErrConfig = errors.New("arin configuration error")

// ErrPermanent marks a rejection of this one request — bad data or a
// 4xx not covered above. A fresh attempt would fail the same way, so
// the worker holds the row until an operator fixes the cause and hits
// the manual retry endpoint.
var ErrPermanent = errors.New("arin permanent error")

// ErrUnconfirmed marks a submission ARIN may have accepted without us
// getting a usable handle. Sending it again could register the net
// twice, so the worker holds the row until a person has checked.
var ErrUnconfirmed = errors.New("arin outcome unknown: the net may be registered, check ARIN before retrying")

// failureClass names err's class for the log and reports whether the
// row must be held. An unclassified error is held: retrying is only
// safe when we know why.
func failureClass(err error) (class string, hold bool) {
	switch {
	case errors.Is(err, ErrTransient):
		return "transient", false
	case errors.Is(err, ErrConfig):
		return "config", false
	case errors.Is(err, ErrPermanent):
		return "permanent", true
	case errors.Is(err, ErrUnconfirmed):
		return "unconfirmed", true
	default:
		return "unclassified", true
	}
}

// SubmitResult is the outcome of a successful reassign-detailed call.
// NetHandle is the ARIN-assigned handle on the new sub-allocation —
// the worker stamps it on lir_allocations.arin_net_handle.
type SubmitResult struct {
	NetHandle string
	// RawXML is the response with the API key redacted, for audit /
	// debugging. Empty when the response exceeded maxResponseBytes.
	RawXML string
}

// RemoveReassignment issues a DELETE on /rest/net/{net_handle} to
// dissolve a previously-reassigned sub-allocation. Uses the same error
// classes as the submit path, except ErrUnconfirmed; phase 6's worker drives this for allocations confirmed as
// returned that had previously registered with ARIN.
//
// On success the worker stamps arin_status='removed'; the existing
// arin_net_handle column stays for the audit trail. ARIN returns
// 200 OK on a successful deassignment with a (sometimes empty)
// XML body — we don't parse it beyond status code.
func (c *Client) RemoveReassignment(ctx context.Context, parentNetHandle, netHandle string) error {
	if !c.cfg.Enabled {
		return fmt.Errorf("%w: arin integration disabled", ErrConfig)
	}
	if strings.TrimSpace(c.cfg.APIKey) == "" {
		return fmt.Errorf("%w: arin api key not configured", ErrConfig)
	}
	if strings.TrimSpace(netHandle) == "" {
		// A 'registered' row should always carry a handle. If it
		// doesn't, that's a data bug — permanent so the operator
		// sees it instead of hammering ARIN.
		return fmt.Errorf("%w: allocation has no arin_net_handle", ErrPermanent)
	}
	endpoint := strings.TrimRight(c.cfg.Endpoint, "/")
	if endpoint == "" {
		endpoint = EndpointOTE
	}
	target := fmt.Sprintf("%s/rest/net/%s?apikey=%s",
		endpoint, url.PathEscape(netHandle), url.QueryEscape(c.cfg.APIKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, target, nil)
	if err != nil {
		return c.errorf(ErrConfig, "build request: %s", safeCause(err))
	}
	status, body, err := c.do(req, ErrTransient) // repeating a DELETE is harmless
	if err != nil {
		return err
	}
	return c.classifyRemoveResponse(status, body)
}

// classifyRemoveResponse mirrors classifyResponse for the DELETE
// direction. We don't need to extract a handle from the body — a
// successful DELETE is just an HTTP status check.
//
// 404 is treated as success because DELETE on an already-removed
// handle is the canonical idempotency case (the handle is gone,
// which is the desired outcome).
func (c *Client) classifyRemoveResponse(status int, body []byte) error {
	switch {
	case status >= 200 && status < 300:
		return nil
	case status == http.StatusNotFound:
		// Idempotent: handle is already deleted upstream. Same
		// observable outcome as a fresh successful DELETE. Without
		// this branch, a retry after a local-tx-commit failure
		// (worker DELETEs but tx rollback re-enqueues the row) would
		// hit a 404 and burn the row's retry cap.
		return nil
	default:
		return c.errorf(statusClass(status), fmtArinHTTPErr, status, body)
	}
}

// statusClass sorts a non-2xx status. A 5xx, above all 502 and 504 from
// a proxy, can hide a request that ARIN accepted; it is retried anyway,
// because holding on every ARIN outage would strand the queue.
func statusClass(status int) error {
	switch {
	case status >= 300 && status < 400,
		status == http.StatusUnauthorized,
		status == http.StatusForbidden:
		return ErrConfig
	case status == http.StatusRequestTimeout, // the server never got the whole request (RFC 9110)
		status == http.StatusTooManyRequests,
		status >= 500:
		return ErrTransient
	default:
		return ErrPermanent
	}
}

// SubmitReassignDetailed POSTs the payload built from `job` to
// /rest/net/{parent_net_handle}/reassign/detailed and returns the
// assigned NetHandle on success. On failure the error's class tells the
// caller whether to retry or hold.
func (c *Client) SubmitReassignDetailed(ctx context.Context, job dbq.ClaimNextArinSubmitJobRow) (SubmitResult, error) {
	if !c.cfg.Enabled {
		return SubmitResult{}, fmt.Errorf("%w: arin integration disabled", ErrConfig)
	}
	if strings.TrimSpace(c.cfg.APIKey) == "" {
		return SubmitResult{}, fmt.Errorf("%w: arin api key not configured", ErrConfig)
	}
	endpoint := strings.TrimRight(c.cfg.Endpoint, "/")
	if endpoint == "" {
		endpoint = EndpointOTE
	}
	payload, err := buildReassignDetailedXML(job)
	if err != nil {
		// Payload-build failures are deterministic and reflect bad
		// data; surface as permanent.
		return SubmitResult{}, c.errorf(ErrPermanent, "build payload: %v", err)
	}
	target := fmt.Sprintf("%s/rest/net/%s/reassign/detailed?apikey=%s",
		endpoint, url.PathEscape(job.ParentNetHandle), url.QueryEscape(c.cfg.APIKey))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return SubmitResult{}, c.errorf(ErrConfig, "build request: %s", safeCause(err))
	}
	req.Header.Set("Content-Type", contentTypeXML)
	status, body, err := c.do(req, ErrUnconfirmed)
	if err != nil {
		return SubmitResult{}, err
	}
	return c.classifyResponse(status, body)
}

// do sends req and returns the status and the raw body. A body over
// maxResponseBytes comes back one byte longer than the cap, which is
// how the classifiers recognise it.
//
// lost is the error class for a request that ARIN may have received but
// that got no response. Only a failure to obtain a connection (DNS,
// connect, TLS) rules that out, so a partly written request counts too.
//
// The request goes on the wire at most once. defaultTransport ensures
// that by itself; for an injected client, a second connection is closed
// before anything is written to it.
func (c *Client) do(req *http.Request, lost error) (int, []byte, error) {
	if (req.URL.Scheme != "https" && req.URL.Scheme != "http") || req.URL.Host == "" {
		return 0, nil, c.errorf(ErrConfig, "endpoint must be an http(s) URL with a host")
	}
	if err := req.Context().Err(); err != nil {
		return 0, nil, c.errorf(ErrTransient, "not sent: %s", err)
	}
	// Transport calls GetConn first and GotConn once it can write. If
	// neither is seen, assume the worst.
	var dialing atomic.Bool
	var conns atomic.Int32
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	req = req.WithContext(httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GetConn: func(string) { dialing.Store(true) },
		GotConn: func(info httptrace.GotConnInfo) {
			if conns.Add(1) == 1 {
				return
			}
			// The transport is about to resend. Cancelling stops that;
			// closing covers a write that races the cancellation.
			cancel()
			if info.Conn != nil {
				_ = info.Conn.Close()
			}
		},
	}))
	req.Header.Set("Accept", contentTypeXML)
	// No connection reuse: net/http logs surplus bytes on an idle
	// connection to the standard logger, where redact never sees them.
	req.Close = true
	resp, err := c.http.Do(req)
	if err != nil {
		// The host tells the operator which endpoint failed; the rest of
		// the URL stays out.
		class, cause := lost, safeCause(err)
		switch n := conns.Load(); {
		case n > 1:
			cause = "no response, and the HTTP client was stopped from sending the request again"
		case n == 0 && dialing.Load():
			class = ErrTransient
		}
		return 0, nil, c.errorf(class, "http: host %s: %s", req.URL.Host, cause)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	return resp.StatusCode, body, nil
}

// classifyResponse maps an ARIN response into either SubmitResult or
// a classified error. Pulled out of the HTTP call so
// the table-driven tests can exercise every status code without a
// real RoundTripper.
func (c *Client) classifyResponse(status int, body []byte) (SubmitResult, error) {
	switch {
	case status >= 200 && status < 300:
		if len(body) > maxResponseBytes {
			// The handle is still usable if it came before the cut.
			handle, ok := leadingNetHandle(body)
			if !ok {
				return SubmitResult{}, c.errorf(ErrUnconfirmed,
					"arin http %d: response over %d bytes with no net handle", status, maxResponseBytes)
			}
			if !c.validNetHandle(handle) {
				return SubmitResult{}, c.errorf(ErrUnconfirmed, fmtArinHTTPErr, status, invalidNetHandle)
			}
			return SubmitResult{NetHandle: handle}, nil
		}
		// Parse the raw body: redacting first could alter the handle.
		handle, perr := parseNetHandle(body)
		if perr != nil {
			// 2xx without a parseable handle is unexpected — ARIN
			// may have returned a TicketedRequest (async), or the
			// reply was cut off.
			return SubmitResult{}, c.errorf(ErrUnconfirmed, "unparseable success body: %v", perr)
		}
		if !c.validNetHandle(handle) {
			return SubmitResult{}, c.errorf(ErrUnconfirmed, fmtArinHTTPErr, status, invalidNetHandle)
		}
		return SubmitResult{NetHandle: handle, RawXML: c.redact(string(body))}, nil
	default:
		return SubmitResult{}, c.errorf(statusClass(status), fmtArinHTTPErr, status, body)
	}
}

// invalidNetHandle deliberately leaves the handle out: it is untrusted
// text that may hold the API key.
const invalidNetHandle = "response has an invalid net handle"

// ---- XML payload ----

// netDetailed is the XML root the reassign-detailed endpoint expects.
// Subset of the documented schema — we send the minimum ARIN needs
// to register the sub-allocation: range, customer Org with address +
// POCs. Optional fields (parentNetHandle, originAS, comment) are
// emitted only when set.
type netDetailed struct {
	XMLName xml.Name `xml:"net"`
	XMLNS   string   `xml:"xmlns,attr"`

	StartAddress string `xml:"startAddress"`
	EndAddress   string `xml:"endAddress"`

	// NetBlocks must contain at least one netBlock with CIDR length
	// + type=AR (reassign). ARIN uses startAddress/endAddress + the
	// netBlock to derive the allocation range.
	NetBlocks struct {
		NetBlock netBlockXML `xml:"netBlock"`
	} `xml:"netBlocks"`

	CustomerName *string `xml:"customerName,omitempty"`

	// The customer Org block carries POC + address. ARIN matches by
	// these fields when the OrgID isn't supplied.
	CustomerOrg orgXML `xml:"customerOrg"`
}

type netBlockXML struct {
	// "A" = reallocation, "S" = simple reassign, "AR" = detailed
	// reassign. Phase 5 always sends AR.
	Type        string `xml:"type"`
	Description string `xml:"description,omitempty"`
	// CIDR length, NOT prefix bits — ARIN wants the integer.
	CidrLength int `xml:"cidrLength"`
}

type orgXML struct {
	OrgName  string `xml:"orgName"`
	Address  string `xml:"streetAddress>line"`
	City     string `xml:"city"`
	State    string `xml:"iso3166-2,omitempty"`
	PostCode string `xml:"postalCode,omitempty"`
	Country  string `xml:"iso3166-1>code2"`

	// ARIN reassign-detailed requires Admin + Tech + Abuse POC content
	// on the customerOrg. We don't have ARIN-assigned POC handles for
	// tenant rows, so we embed inline POC payloads (name + email +
	// optional phone) under <pocs>. Operators with pre-existing ARIN
	// POC handles can switch to <pocLinks><pocLinkRef> by adding a
	// handle column on Organization and emitting that instead.
	POCs pocsXML `xml:"pocs"`
}

type pocsXML struct {
	Admin pocXML `xml:"admin"`
	Tech  pocXML `xml:"tech"`
	Abuse pocXML `xml:"abuse"`
}

type pocXML struct {
	Name  string `xml:"pocName"`
	Email string `xml:"pocEmail"`
	// Phone is optional in ARIN's schema; omit the element when
	// the source row leaves it null/empty so we don't ship
	// <pocPhone></pocPhone> which some ARIN validators reject.
	Phone string `xml:"pocPhone,omitempty"`
}

// netBlockNS is the XMLNS attr Reg-RWS expects on the root element.
// ARIN rejects payloads without it.
const netBlockNS = "http://www.arin.net/regrws/core/v1"

func buildReassignDetailedXML(job dbq.ClaimNextArinSubmitJobRow) ([]byte, error) {
	// Derive start/end addresses + CIDR length from the prefix string.
	start, end, cidr, err := parsePrefixRange(job.Prefix)
	if err != nil {
		return nil, err
	}
	customerName := job.OrgName
	doc := netDetailed{
		XMLNS:        netBlockNS,
		StartAddress: start,
		EndAddress:   end,
		CustomerName: &customerName,
		CustomerOrg: orgXML{
			OrgName: job.OrgName,
			Address: job.AddressLine1,
			City:    job.City,
			Country: job.Country,
		},
	}
	doc.NetBlocks.NetBlock = netBlockXML{
		Type:       "AR",
		CidrLength: cidr,
	}
	if job.StateProvince != nil {
		doc.CustomerOrg.State = *job.StateProvince
	}
	if job.PostalCode != nil {
		doc.CustomerOrg.PostCode = *job.PostalCode
	}
	// Populate the three required POCs from the joined Organization
	// fields. ClaimNextArinSubmitJob already SELECTs them; before this
	// patch they were silently dropped, and ARIN rejected the payload
	// 4xx 'Required POC references missing' for every submission.
	doc.CustomerOrg.POCs = pocsXML{
		Admin: pocXML{Name: job.AdminPocName, Email: job.AdminPocEmail, Phone: strDeref(job.AdminPocPhone)},
		Tech:  pocXML{Name: job.TechPocName, Email: job.TechPocEmail, Phone: strDeref(job.TechPocPhone)},
		Abuse: pocXML{Name: job.AbusePocName, Email: job.AbusePocEmail, Phone: strDeref(job.AbusePocPhone)},
	}
	out, err := xml.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	// Prepend the XML declaration; xml.Marshal omits it.
	return []byte(xml.Header + string(out)), nil
}

// ---- XML response parsing ----

// netResponse is the success-shape root. ARIN returns the assigned
// NetHandle on the assigned NetBlock inside a <net> envelope.
type netResponse struct {
	XMLName   xml.Name `xml:"net"`
	NetHandle string   `xml:"handle"`
}

func parseNetHandle(body []byte) (string, error) {
	body = bytes.TrimSpace(body)
	if len(body) == 0 {
		return "", errors.New("empty response body")
	}
	var nr netResponse
	if err := xml.Unmarshal(body, &nr); err != nil {
		return "", fmt.Errorf("parse net handle: %w", err)
	}
	handle := strings.TrimSpace(nr.NetHandle)
	if handle == "" {
		return "", errors.New("response missing net handle")
	}
	return handle, nil
}

// netHandleRE is looser than ARIN's NET-... / NET6-... handles, so an
// unfamiliar form isn't refused. The length is that of
// lir_allocations.arin_net_handle, a VARCHAR(64). The first character
// rules out "..", which a removal would put in its URL path.
var netHandleRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// minRealKeyLen separates real API keys from placeholders such as "net"
// or "NET-1", which can occur in a valid handle by chance.
const minRealKeyLen = 16

// validNetHandle checks a handle before it leaves the client: the
// worker logs and stores it, and the API returns it.
func (c *Client) validNetHandle(handle string) bool {
	if !netHandleRE.MatchString(handle) {
		return false
	}
	return len(strings.TrimSpace(c.cfg.APIKey)) < minRealKeyLen || c.redact(handle) == handle
}

// leadingNetHandle finds the net handle in a response that was cut off,
// where xml.Unmarshal would fail on the missing end. Only a complete
// <handle> directly inside <net> counts, so a cut handle is never used.
func leadingNetHandle(body []byte) (string, bool) {
	dec := xml.NewDecoder(bytes.NewReader(body))
	inNet := false
	for {
		tok, err := dec.Token()
		if err != nil {
			return "", false
		}
		if _, ok := tok.(xml.EndElement); ok {
			return "", false // </net>: child ends are consumed below
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		switch {
		case !inNet:
			if el.Name.Local != "net" {
				return "", false
			}
			inNet = true
		case el.Name.Local == "handle":
			return elementText(dec, &el)
		default:
			if dec.Skip() != nil {
				return "", false
			}
		}
	}
}

// elementText reads the trimmed text of the element el has just opened.
// It reports false when the text is empty or the element is cut off.
func elementText(dec *xml.Decoder, el *xml.StartElement) (string, bool) {
	var text string
	if dec.DecodeElement(&text, el) != nil {
		return "", false
	}
	text = strings.TrimSpace(text)
	return text, text != ""
}

// parsePrefixRange turns "10.0.0.0/24" into the start address, end
// address, and CIDR length the Reg-RWS payload wants. v6 is handled
// the same way; ARIN accepts colon-separated addresses verbatim.
func parsePrefixRange(prefix string) (string, string, int, error) {
	p, err := netip.ParsePrefix(prefix)
	if err != nil {
		return "", "", 0, fmt.Errorf("not a cidr: %q", prefix)
	}
	start := p.Masked().Addr()
	end, err := broadcastAddr(p)
	if err != nil {
		return "", "", 0, err
	}
	return start.String(), end.String(), p.Bits(), nil
}

// strDeref returns the pointed-at string, or "" when the pointer is
// nil. Used to flatten *string POC-phone fields into the pocXML
// struct, which uses omitempty to suppress empty elements.
func strDeref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// broadcastAddr returns the highest address in the prefix's range —
// network OR host-mask. Used to build the ARIN payload's endAddress.
// Works for both v4 and v6 by operating on the raw address bytes.
func broadcastAddr(p netip.Prefix) (netip.Addr, error) {
	masked := p.Masked()
	addr := masked.Addr()
	b := addr.AsSlice()
	totalBits := addr.BitLen()
	hostBits := totalBits - masked.Bits()
	if hostBits < 0 {
		return netip.Addr{}, fmt.Errorf("prefix size %d > family bits %d", masked.Bits(), totalBits)
	}
	// OR the host bits into b, working from the rightmost bit upward.
	for i := 0; i < hostBits; i++ {
		byteIdx := len(b) - 1 - i/8
		bitInByte := i % 8
		b[byteIdx] |= 1 << bitInByte
	}
	end, ok := netip.AddrFromSlice(b)
	if !ok {
		return netip.Addr{}, errors.New("broadcast: rebuild addr failed")
	}
	return end, nil
}
