package sse

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"strings"

	"github.com/cplieger/go/core/textsafe"
	"github.com/cplieger/go/httpserver/v3"
)

// Subject is one application-defined unit of state the digest compares: a
// Kind the application chooses and an opaque Ref within it.
type Subject struct {
	Kind string
	Ref  string
}

// Held is a Subject with the version the client presents for it.
type Held struct {
	Subject
	Version string
}

// Status is a resolver's answer about whether it still serves a subject:
// StatusCurrent, StatusGone or StatusForbidden.
type Status string

// StatusCurrent means the subject exists and Version is its current version;
// StatusGone means it no longer exists; StatusForbidden means it exists and
// the principal may not read it. In a multi-principal deployment the resolver
// decides whether the principal may learn the distinction and answers gone for
// both when it may not.
const (
	StatusCurrent   Status = ""
	StatusGone      Status = "gone"
	StatusForbidden Status = "forbidden"
)

// State is a resolver's answer for one requested subject.
type State struct {
	Subject
	Version string
	Status  Status
}

// Resolver answers the current State of every held subject, exactly one per
// requested (Kind, Ref) and none the request did not carry. It runs on the
// request goroutine with the request's context and no library-level
// concurrency bound; the application bounds it in time and in flight. The
// principal comes from ctx however the application's middleware stored it.
type Resolver func(ctx context.Context, held []Held) ([]State, error)

// DigestOption configures one DigestHandler. Like a Hub Option, it refuses a
// value it cannot honour with an error wrapping ErrConfig.
type DigestOption func(*digestConfig) error

type digestConfig struct {
	maxBody     int64
	maxSubjects int
}

const (
	defaultDigestMaxSubjects = 256
	defaultDigestMaxBody     = 512 << 10
	maxKindBytes             = 32
	maxRefBytes              = 512
	maxVersionBytes          = 64
)

// WithDigestMaxSubjects caps the subjects one request may carry (default 256);
// a larger request is 400. A non-positive n is ErrConfig.
func WithDigestMaxSubjects(n int) DigestOption {
	return func(c *digestConfig) error {
		if n <= 0 {
			return fmt.Errorf("%w: digest max subjects must be positive", ErrConfig)
		}
		c.maxSubjects = n
		return nil
	}
}

// WithDigestMaxBody caps the request body in bytes (default 512 KiB, sized so
// a full default batch of worst-case escaped refs and versions cannot 413).
// A non-positive n is ErrConfig.
func WithDigestMaxBody(n int64) DigestOption {
	return func(c *digestConfig) error {
		if n <= 0 {
			return fmt.Errorf("%w: digest max body must be positive", ErrConfig)
		}
		c.maxBody = n
		return nil
	}
}

type digestSubject struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Version string `json:"version"`
}

// digestRequest is the wire shape; an empty or absent epoch both mean the
// client vouches for nothing, and a nil Subjects means the field was absent.
type digestRequest struct {
	Subjects *[]digestSubject `json:"subjects"`
	Epoch    string           `json:"epoch"`
}

type digestChanged struct {
	Kind    string `json:"kind"`
	Ref     string `json:"ref"`
	Version string `json:"version"`
}

type digestRemoved struct {
	Kind   string `json:"kind"`
	Ref    string `json:"ref"`
	Reason Status `json:"reason"`
}

type digestResponse struct {
	Epoch       string          `json:"epoch"`
	Changed     []digestChanged `json:"changed"`
	Removed     []digestRemoved `json:"removed"`
	Floor       uint64          `json:"floor,string"`
	Head        uint64          `json:"head,string"`
	Checked     int             `json:"checked"`
	MustRefetch bool            `json:"must_refetch"`
}

// DigestHandler answers POST application/json digest requests, which of the
// held subjects changed or were removed, at the audience of grant(r), the
// grant the caller's Serve passes. It checks neither authentication nor
// origin: mount it inside that middleware. An empty subject list answers
// checked 0 at that position whatever its epoch; otherwise an epoch not the
// audience's, a resolve error or an answer not matching the request by key or
// Status answers must_refetch, every well-formed request 200. A nil grant or
// resolve, or a refused option, returns an error wrapping ErrConfig.
func (h *Hub) DigestHandler(grant func(r *http.Request) Scope, resolve Resolver, opts ...DigestOption) (http.Handler, error) {
	if grant == nil {
		return nil, fmt.Errorf("%w: DigestHandler needs a grant function", ErrConfig)
	}
	if resolve == nil {
		return nil, fmt.Errorf("%w: DigestHandler needs a Resolver", ErrConfig)
	}
	cfg, err := buildDigestConfig(opts)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			h.log().Debug("sse.digest.method_refused")
			w.Header().Set("Allow", http.MethodPost)
			h.cfg.errs(w, r, http.StatusMethodNotAllowed, "digest_method", "POST required")
			return
		}
		if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
			h.log().Debug("sse.digest.content_type_refused", "length", len(r.Header.Get("Content-Type")))
			h.cfg.errs(w, r, http.StatusUnsupportedMediaType, "digest_content_type", "Content-Type must be application/json")
			return
		}
		var req digestRequest
		if err := httpserver.DecodeJSONInto(w, r, &req, cfg.maxBody); err != nil {
			if _, tooLarge := errors.AsType[*http.MaxBytesError](err); tooLarge {
				h.log().Debug("sse.digest.body_too_large", "max_body", cfg.maxBody)
				h.cfg.errs(w, r, http.StatusRequestEntityTooLarge, "digest_too_large", fmt.Sprintf("body exceeds %d bytes", cfg.maxBody))
				return
			}
			h.log().Debug("sse.digest.body_malformed")
			h.cfg.errs(w, r, http.StatusBadRequest, "digest_invalid", "malformed JSON body")
			return
		}
		if msg := validateDigestRequest(&req, cfg.maxSubjects); msg != "" {
			h.log().Debug("sse.digest.request_invalid", "rule", msg)
			h.cfg.errs(w, r, http.StatusBadRequest, "digest_invalid", msg)
			return
		}
		h.answerDigest(w, r, &req, grant(r), resolve)
	}), nil
}

// buildDigestConfig applies opts over the defaults, skipping a nil option and
// returning the first refusal.
func buildDigestConfig(opts []DigestOption) (digestConfig, error) {
	cfg := digestConfig{maxBody: defaultDigestMaxBody, maxSubjects: defaultDigestMaxSubjects}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(&cfg); err != nil {
			return digestConfig{}, err
		}
	}
	return cfg, nil
}

func (h *Hub) answerDigest(w http.ResponseWriter, r *http.Request, req *digestRequest, grant Scope, resolve Resolver) {
	subjects := *req.Subjects
	if len(subjects) == 0 {
		writeDigest(w, h.Position(grant), nil, nil, 0, false)
		return
	}
	if epoch := h.Position(grant).Epoch; req.Epoch != epoch {
		h.log().Debug("sse.digest.epoch_mismatched", "detail", "The digest request is of another epoch, so the answer tells the client to fetch everything again.", "epoch", epoch)
		writeDigest(w, h.Position(grant), nil, nil, 0, true)
		return
	}
	held := make([]Held, len(subjects))
	for i, s := range subjects {
		held[i] = Held{Kind: s.Kind, Ref: s.Ref, Version: s.Version}
	}
	states, err := resolve(r.Context(), held)
	if err != nil {
		h.log().Warn("sse.digest.resolver_failed", "detail", "The Resolver returned an error, so the answer tells the client to fetch everything again.", "subjects", len(held))
		writeDigest(w, h.Position(grant), nil, nil, 0, true)
		return
	}
	changed, removed, mismatch := matchByKey(held, states)
	if mismatch != "" {
		h.log().Error("sse.digest.resolver_mismatched", "detail", "The Resolver did not answer exactly the subjects of the request, each once and with a known status, so the answer tells the client to fetch everything again.",
			"class", mismatch, "request_subjects", len(held), "resolver_states", len(states))
		writeDigest(w, h.Position(grant), nil, nil, 0, true)
		return
	}
	// The audience may have retired while the resolver ran: its versions were
	// compared under the request's epoch, not the one the answer would carry.
	pos := h.Position(grant)
	if pos.Epoch != req.Epoch {
		writeDigest(w, pos, nil, nil, 0, true)
		return
	}
	writeDigest(w, pos, changed, removed, len(held), false)
}

// writeDigest renders the response; Position is read by the caller after the
// resolver returned, so head is at or after every version compared.
func writeDigest(w http.ResponseWriter, pos Position, changed []digestChanged, removed []digestRemoved, checked int, mustRefetch bool) {
	if changed == nil {
		changed = []digestChanged{}
	}
	if removed == nil {
		removed = []digestRemoved{}
	}
	httpserver.WriteJSON(w, digestResponse{
		Epoch:       pos.Epoch,
		Floor:       pos.Floor,
		Head:        pos.Head,
		Checked:     checked,
		MustRefetch: mustRefetch,
		Changed:     changed,
		Removed:     removed,
	})
}

// matchByKey pairs the resolver's output with the request by (Kind, Ref) and
// names the class of the first defect, "" when there is none: a key the
// request did not carry, a key answered twice, a requested key with no answer,
// or a Status outside the three this package defines, which the wire has no
// removal reason for.
func matchByKey(held []Held, states []State) ([]digestChanged, []digestRemoved, string) {
	byKey := make(map[Subject]*State, len(held))
	for i := range held {
		byKey[held[i].Subject] = nil
	}
	for i := range states {
		s := &states[i]
		prev, requested := byKey[s.Subject]
		switch {
		case !requested:
			return nil, nil, "unrequested"
		case prev != nil:
			return nil, nil, "duplicate"
		}
		byKey[s.Subject] = s
	}
	var changed []digestChanged
	var removed []digestRemoved
	for _, hd := range held {
		s := byKey[hd.Subject]
		switch {
		case s == nil:
			return nil, nil, "missing"
		case s.Status != StatusCurrent && s.Status != StatusGone && s.Status != StatusForbidden:
			return nil, nil, "status"
		case s.Status != StatusCurrent:
			removed = append(removed, digestRemoved{Kind: hd.Kind, Ref: hd.Ref, Reason: s.Status})
		case s.Version != hd.Version:
			changed = append(changed, digestChanged{Kind: hd.Kind, Ref: hd.Ref, Version: s.Version})
		}
	}
	return changed, removed, ""
}

// validateDigestRequest applies the body rules in field order and returns the
// first violated rule as the envelope message, or "" when the request is valid.
func validateDigestRequest(req *digestRequest, maxSubjects int) string {
	if req.Epoch != "" && !isEpoch(req.Epoch) {
		return "epoch must be 16 lowercase hex characters"
	}
	if req.Subjects == nil {
		return "subjects is required"
	}
	subjects := *req.Subjects
	if len(subjects) > maxSubjects {
		return fmt.Sprintf("subjects holds %d entries, max %d", len(subjects), maxSubjects)
	}
	seen := make(map[Subject]struct{}, len(subjects))
	for i, s := range subjects {
		if msg := validateSubject(s); msg != "" {
			return fmt.Sprintf("subjects[%d].%s", i, msg)
		}
		key := Subject{Kind: s.Kind, Ref: s.Ref}
		if _, dup := seen[key]; dup {
			return fmt.Sprintf("subjects[%d] duplicates an earlier (kind, ref)", i)
		}
		seen[key] = struct{}{}
	}
	return ""
}

func validateSubject(s digestSubject) string {
	switch {
	case s.Kind == "" || len(s.Kind) > maxKindBytes:
		return fmt.Sprintf("kind must be 1 to %d bytes", maxKindBytes)
	case !isKind(s.Kind):
		return "kind must match [a-z][a-z0-9_]*"
	case len(s.Ref) > maxRefBytes:
		return fmt.Sprintf("ref must be at most %d bytes", maxRefBytes)
	case strings.ContainsFunc(s.Ref, textsafe.IsUnsafeSingleLine):
		return "ref must not contain control, line separator or bidi characters"
	case s.Version == "" || len(s.Version) > maxVersionBytes:
		return fmt.Sprintf("version must be 1 to %d bytes", maxVersionBytes)
	case !isPrintableASCII(s.Version):
		return "version must be printable ASCII"
	}
	return ""
}

func isKind(s string) bool {
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
		case i > 0 && (c >= '0' && c <= '9' || c == '_'):
		default:
			return false
		}
	}
	return true
}

func isPrintableASCII(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}
