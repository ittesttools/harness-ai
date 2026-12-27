package adapter

import (
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// engineMessage contiene solo dettagli scritti da harness e dati strutturati.
type engineMessage struct {
	code    Error
	detail  string
	ResetAt time.Time
}

func (e *engineMessage) Error() string {
	if e.detail == "" {
		return e.code.Error()
	}
	return e.code.Error() + " — " + e.detail
}
func (e *engineMessage) Unwrap() error { return e.code }
func PublicError(err error) error {
	var report *engineMessage
	if errors.As(err, &report) {
		return report
	}
	return Classify(err)
}

// Claude nomina la finestra: "You've hit your session limit", "… weekly limit".
var hitLimit = regexp.MustCompile(`hit your (?:[\w.-]+ ){0,3}limit`)

func diagnostic(data string) Error {
	s := strings.ToLower(data)
	if hitLimit.MatchString(s) {
		return Quota
	}
	for _, x := range []struct {
		code  Error
		words []string
	}{
		{Quota, []string{"quota exhausted", "quota exceeded", "exceeded your current quota", "rate limit exceeded", "rate limit reached", "usage limit reached", "out of credits", "insufficient credits", "too many requests", "http 429", "try again at "}},
		{Auth, []string{"authentication failed", "authentication required", "not logged in", "please log in", "please sign in", "invalid api key", "invalid access token", "http 401", "http 403"}},
		{Timeout, []string{"request timed out", "deadline exceeded", "request timeout"}},
		{Unavailable, []string{"service unavailable", "connection refused", "server overloaded", "http 503"}},
	} {
		for _, word := range x.words {
			if strings.Contains(s, word) {
				return x.code
			}
		}
	}
	return Failure
}
func codeFor(code string) Error {
	switch strings.ToLower(strings.TrimSpace(code)) {
	case "429", "quota_exhausted", "insufficient_quota", "quota_exceeded", "resource_exhausted", "rate_limit", "rate_limit_exceeded", "rate_limit_error", "usage_limit_reached", "too_many_requests":
		return Quota
	case "401", "403", "unauthorized", "unauthenticated", "permission_denied", "authentication_error", "auth_required", "invalid_api_key", "invalid_auth", "login_required":
		return Auth
	case "408", "504", "deadline_exceeded", "timeout", "request_timeout":
		return Timeout
	case "502", "503", "unavailable", "overloaded_error", "service_unavailable":
		return Unavailable
	case "canceled", "cancelled":
		return Cancelled
	}
	return Failure
}
func structuredError(raw json.RawMessage, code, message string) error {
	var info struct {
		Code                  json.RawMessage
		Type, Status, Message string
	}
	var plain string
	if json.Unmarshal(raw, &info) == nil {
		if info.Message != "" {
			message = info.Message
		}
		for _, candidate := range []string{strings.Trim(string(info.Code), "\""), info.Status, info.Type} {
			if codeFor(candidate) != Failure {
				code = candidate
				break
			}
		}
	} else if json.Unmarshal(raw, &plain) == nil && plain != "" {
		if codeFor(plain) != Failure {
			code = plain
		} else {
			message = plain
		}
	}
	kind := codeFor(code)
	if kind == Failure {
		kind = diagnostic(message)
	}
	return messageError(kind, message)
}
func messageError(kind Error, message string) error {
	m := &engineMessage{code: kind}
	if kind == Quota {
		m.ResetAt = textReset(message, time.Now())
	}
	return m
}
