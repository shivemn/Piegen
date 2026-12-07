// Package logging keeps secrets out of logs. Every log line goes through a
// Redactor, a slog.Handler that rewrites it before it's written:
//
//   - attributes whose key names a secret (password, token, secret, pin,
//     signature, key material...) are replaced whole;
//   - the configured secrets (the webhook secret, the receipt and push keys,
//     passwords in connection URLs) are replaced wherever they appear, in the
//     message, in attribute values, and in error text;
//   - credentials inside URLs, secret query parameters, bearer tokens, PEM
//     private keys, and long opaque path segments (web-push endpoints are
//     capability URLs) are masked by pattern.
//
// Redaction is a safety net, not permission to log secrets: the CI step
// that scans the logs (gateway/cmd/piegen-logscan) fails the build if one
// gets through. This is a copy of gateway/internal/logging: the modules build
// separately.
package logging

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// Mask replaces whatever was redacted.
const Mask = "[redacted]"

// Redactor wraps another handler.
type Redactor struct {
	next    slog.Handler
	secrets []string // longest first, so a secret containing another is masked whole
}

// New returns a JSON logger on w that redacts the given secrets and the
// patterns above. Empty and very short values are ignored: masking "a"
// everywhere would wreck the log and protect nothing.
func New(w io.Writer, secrets ...string) *slog.Logger {
	return slog.New(NewRedactor(slog.NewJSONHandler(w, nil), secrets...))
}

// NewRedactor wraps next.
func NewRedactor(next slog.Handler, secrets ...string) *Redactor {
	var keep []string
	seen := map[string]bool{}
	for _, s := range secrets {
		s = strings.TrimSpace(s)
		if len(s) >= 6 && !seen[s] {
			seen[s] = true
			keep = append(keep, s)
		}
	}
	sort.Slice(keep, func(i, j int) bool { return len(keep[i]) > len(keep[j]) })
	return &Redactor{next: next, secrets: keep}
}

// SecretsFromURL returns the password in a connection URL, if any, so it
// can be passed to New.
func SecretsFromURL(raw string) []string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil {
		return nil
	}
	if p, ok := u.User.Password(); ok {
		return []string{p}
	}
	return nil
}

func (r *Redactor) Enabled(ctx context.Context, l slog.Level) bool { return r.next.Enabled(ctx, l) }

func (r *Redactor) Handle(ctx context.Context, rec slog.Record) error {
	out := slog.NewRecord(rec.Time, rec.Level, r.Scrub(rec.Message), rec.PC)
	rec.Attrs(func(a slog.Attr) bool {
		out.AddAttrs(r.attr(a))
		return true
	})
	return r.next.Handle(ctx, out)
}

func (r *Redactor) WithAttrs(as []slog.Attr) slog.Handler {
	clean := make([]slog.Attr, len(as))
	for i, a := range as {
		clean[i] = r.attr(a)
	}
	return &Redactor{next: r.next.WithAttrs(clean), secrets: r.secrets}
}

func (r *Redactor) WithGroup(name string) slog.Handler {
	return &Redactor{next: r.next.WithGroup(name), secrets: r.secrets}
}

func (r *Redactor) attr(a slog.Attr) slog.Attr {
	if secretKey(a.Key) {
		return slog.String(a.Key, Mask)
	}
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		return slog.String(a.Key, r.Scrub(v.String()))
	case slog.KindGroup:
		gs := v.Group()
		clean := make([]any, len(gs))
		for i, g := range gs {
			clean[i] = r.attr(g)
		}
		return slog.Group(a.Key, clean...)
	case slog.KindAny:
		// Errors, Stringers and structs: log what they print, scrubbed.
		switch x := v.Any().(type) {
		case error:
			return slog.String(a.Key, r.Scrub(x.Error()))
		case interface{ String() string }:
			return slog.String(a.Key, r.Scrub(x.String()))
		default:
			return a // numbers in an any, maps... handled by the JSON encoder
		}
	default:
		return slog.Attr{Key: a.Key, Value: v} // numbers, bools, times, durations
	}
}

// keys that hold a secret whatever their value looks like
var secretKeys = regexp.MustCompile(`(?i)(^|[_.-])(pass(word|wd)?|secret|token|pin|signature|sig|authorization|auth|cookie|api[_-]?key|private[_-]?key|seed|credentials?)($|[_.-])`)

func secretKey(k string) bool { return secretKeys.MatchString(k) }

var (
	// scheme://user:password@host -> scheme://user:[redacted]@host
	urlCreds = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@]*):([^\s@/]+)@`)
	// ?token=...&key=... and the like
	secretParam = regexp.MustCompile(`(?i)([?&](?:token|key|secret|sig|signature|password|code|auth)=)[^&\s"']+`)
	bearer      = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	pemKey      = regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z ]*PRIVATE KEY-----`)
	// A path segment of 32+ opaque characters, as in web-push endpoints
	// (https://fcm.googleapis.com/fcm/send/<token>), approval links and the like.
	opaqueSegment = regexp.MustCompile(`(https?://[^\s/"']+(?:/[^\s/"'?#]*)*?/)[A-Za-z0-9_:%-]{32,}`)
	// Piegen's own header names with a value after them
	signedHeader = regexp.MustCompile(`(?i)(piegen-signature|(?:x-)?railsim-signature)(["']?\s*[:=]\s*["']?)[^\s"',}]+`)
)

// Scrub masks the configured secrets and the known patterns in s.
func (r *Redactor) Scrub(s string) string {
	if s == "" {
		return s
	}
	for _, sec := range r.secrets {
		if strings.Contains(s, sec) {
			s = strings.ReplaceAll(s, sec, Mask)
		}
	}
	s = pemKey.ReplaceAllString(s, Mask)
	s = urlCreds.ReplaceAllString(s, "${1}:"+Mask+"@")
	s = secretParam.ReplaceAllString(s, "${1}"+Mask)
	s = bearer.ReplaceAllString(s, "${1} "+Mask)
	s = signedHeader.ReplaceAllString(s, "${1}${2}"+Mask)
	for {
		next := opaqueSegment.ReplaceAllString(s, "${1}"+Mask)
		if next == s {
			break
		}
		s = next
	}
	return s
}
