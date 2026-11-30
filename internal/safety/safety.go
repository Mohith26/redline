// Package safety implements URL mode's guard rails (spec Section 6.5 and
// hard constraint 3.4): proof of ownership before any traffic, traffic-only
// levers, and hard caps on rate, duration, and sustained error rate.
//
// URL mode is never used by the default build or bench. Callers:
//
//  1. token := NewChallengeToken(); show the user ChallengeInstructions(host, token).
//  2. proof, err := VerifyOwnership(ctx, host, token, Verifier{}); refuse on err.
//  3. lim, err := ResolveLimits(maxRPSFlag, iOwnThisFlag); refuse on err.
//  4. Reject any lever where !TrafficLever(id); reject plans where
//     lim.CheckPlan(rate, duration) fails.
//  5. Feed every 1 s tick into a Guard; stop traffic as soon as it returns
//     an error.
package safety

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

// Spec 6.5 caps.
const (
	DefaultMaxRPS      = 50.0
	AbsoluteMaxRPS     = 500.0
	MaxDuration        = 15 * time.Minute
	AbortErrorRate     = 0.5
	AbortErrorWindow   = 30 * time.Second
	ChallengeDNSPrefix = "_redline-challenge."
	ChallengePath      = "/.well-known/redline-challenge.txt"
)

// NewChallengeToken returns a fresh random token for one investigation.
func NewChallengeToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "redline-" + hex.EncodeToString(b), nil
}

// ChallengeInstructions tells the user how to prove ownership of host.
func ChallengeInstructions(host, token string) string {
	h := hostOnly(host)
	return fmt.Sprintf("Prove you own %s with either:\n  DNS TXT record  %s%s  =  %s\n  or a file at    https://%s%s containing exactly: %s\n",
		h, ChallengeDNSPrefix, h, token, host, ChallengePath, token)
}

// Resolver looks up TXT records (net.Resolver satisfies it).
type Resolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// Verifier holds the lookups VerifyOwnership uses. Zero value: the system
// resolver and an HTTPS client that does not follow redirects.
type Verifier struct {
	Resolver Resolver
	Client   *http.Client
	// Scheme for the well-known fetch; "https" unless a test overrides it.
	Scheme string
}

// Proof records how ownership was shown.
type Proof struct {
	Host   string `json:"host"`
	Method string `json:"method"` // "dns_txt" or "well_known"
	Where  string `json:"where"`
}

// ErrNotProven is returned when neither challenge matches.
var ErrNotProven = errors.New("ownership not proven")

// VerifyOwnership checks the DNS TXT record, then the well-known file, for
// the exact token. host may include a port (the DNS check uses the name
// only). Any other content, a redirect, or a fetch error is a refusal.
func VerifyOwnership(ctx context.Context, host, token string, v Verifier) (Proof, error) {
	if host == "" || len(token) < 16 {
		return Proof{}, fmt.Errorf("%w: need a host and a token of at least 16 characters", ErrNotProven)
	}
	var reasons []string
	res := v.Resolver
	if res == nil {
		res = net.DefaultResolver
	}
	name := ChallengeDNSPrefix + hostOnly(host)
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	txts, err := res.LookupTXT(dctx, name)
	cancel()
	if err == nil {
		for _, t := range txts {
			if tokenEqual(strings.TrimSpace(t), token) {
				return Proof{Host: host, Method: "dns_txt", Where: name}, nil
			}
		}
		reasons = append(reasons, fmt.Sprintf("TXT %s does not contain the token", name))
	} else {
		reasons = append(reasons, fmt.Sprintf("TXT %s: %v", name, err))
	}

	schemes := []string{v.Scheme}
	if v.Scheme == "" {
		schemes = []string{"https"}
		// A loopback host is on the caller's own machine; plain http is
		// accepted there as a second try (local development servers rarely
		// have TLS). Any other host needs https.
		if IsLoopbackHost(host) {
			schemes = append(schemes, "http")
		}
	}
	client := v.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for _, scheme := range schemes {
		u := scheme + "://" + host + ChallengePath
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err == nil {
			var resp *http.Response
			resp, err = c.Do(req)
			if err == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				switch {
				case resp.StatusCode != http.StatusOK:
					reasons = append(reasons, fmt.Sprintf("%s: status %d", u, resp.StatusCode))
				case tokenEqual(strings.TrimSpace(string(body)), token):
					return Proof{Host: host, Method: "well_known", Where: u}, nil
				default:
					reasons = append(reasons, u+": content does not match the token")
				}
			}
		}
		if err != nil {
			reasons = append(reasons, fmt.Sprintf("%s: %v", u, err))
		}
	}
	return Proof{}, fmt.Errorf("%w for %s: %s", ErrNotProven, host, strings.Join(reasons, "; "))
}

// IsLoopbackHost reports whether host (optionally with a port) names the
// local machine: localhost or a loopback IP.
func IsLoopbackHost(host string) bool {
	h := strings.ToLower(hostOnly(host))
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func tokenEqual(a, b string) bool {
	return len(a) == len(b) && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func hostOnly(h string) string {
	if host, _, err := net.SplitHostPort(h); err == nil {
		return host
	}
	return h
}

// Limits are the effective URL-mode caps for one investigation.
type Limits struct {
	MaxRPS           float64       `json:"max_rps"`
	MaxDuration      time.Duration `json:"max_duration"`
	AbortErrorRate   float64       `json:"abort_error_rate"`
	AbortErrorWindow time.Duration `json:"abort_error_window"`
}

// ResolveLimits applies the flag rules: 50 RPS by default; a higher cap up
// to 500 only with --i-own-this --max-rps N. maxRPS <= 0 means "not set".
func ResolveLimits(maxRPS float64, iOwnThis bool) (Limits, error) {
	l := Limits{MaxRPS: DefaultMaxRPS, MaxDuration: MaxDuration, AbortErrorRate: AbortErrorRate, AbortErrorWindow: AbortErrorWindow}
	switch {
	case maxRPS <= 0:
		return l, nil
	case maxRPS > AbsoluteMaxRPS:
		return l, fmt.Errorf("--max-rps %.0f exceeds the URL-mode ceiling of %.0f", maxRPS, AbsoluteMaxRPS)
	case maxRPS > DefaultMaxRPS && !iOwnThis:
		return l, fmt.Errorf("--max-rps above %.0f requires --i-own-this", DefaultMaxRPS)
	}
	l.MaxRPS = maxRPS
	return l, nil
}

// CheckPlan refuses a rate or total duration above the caps.
func (l Limits) CheckPlan(rate float64, total time.Duration) error {
	if rate > l.MaxRPS {
		return fmt.Errorf("planned rate %.1f RPS exceeds the URL-mode cap of %.0f RPS", rate, l.MaxRPS)
	}
	if total > l.MaxDuration {
		return fmt.Errorf("planned duration %s exceeds the URL-mode cap of %s", total, l.MaxDuration)
	}
	return nil
}

// TrafficLever reports whether a lever is allowed in URL mode: only load
// (L1), mix shift (L10), and client retry policy (L11).
func TrafficLever(id string) bool {
	switch strings.ToLower(id) {
	case "l1", "load", "l10", "mix_shift", "l11", "client_retry":
		return true
	}
	return false
}

// Guard enforces the runtime caps. Feed it one Observe call per second.
type Guard struct {
	Limits  Limits
	start   time.Time
	badRun  time.Duration
	tripped error
}

// NewGuard starts a guard at time start.
func NewGuard(l Limits, start time.Time) *Guard { return &Guard{Limits: l, start: start} }

// ErrAbort wraps every guard trip.
var ErrAbort = errors.New("url-mode safety abort")

// Observe records one second ending at now with offeredRPS sent and the
// given request and error counts. It returns an error (and keeps returning
// it) once a cap is broken: observed rate above 1.5 x MaxRPS + 10 (the
// configured rate is clamped to MaxRPS separately; this slack only absorbs
// Poisson variation in a one-second count), total
// time past MaxDuration, or error rate above AbortErrorRate for
// AbortErrorWindow consecutive seconds.
func (g *Guard) Observe(now time.Time, offeredRPS float64, requests, errs int) error {
	if g.tripped != nil {
		return g.tripped
	}
	switch {
	case now.Sub(g.start) > g.Limits.MaxDuration:
		g.tripped = fmt.Errorf("%w: run exceeded %s", ErrAbort, g.Limits.MaxDuration)
	case offeredRPS > g.Limits.MaxRPS*1.5+10:
		g.tripped = fmt.Errorf("%w: offered %.1f RPS above the %.0f RPS cap", ErrAbort, offeredRPS, g.Limits.MaxRPS)
	default:
		if requests > 0 && float64(errs)/float64(requests) > g.Limits.AbortErrorRate {
			g.badRun += time.Second
		} else {
			g.badRun = 0
		}
		if g.badRun >= g.Limits.AbortErrorWindow {
			g.tripped = fmt.Errorf("%w: error rate above %.0f%% for %s", ErrAbort, g.Limits.AbortErrorRate*100, g.Limits.AbortErrorWindow)
		}
	}
	return g.tripped
}

// ClampRate returns rate limited to the cap.
func (l Limits) ClampRate(rate float64) float64 {
	if rate > l.MaxRPS {
		return l.MaxRPS
	}
	return rate
}
