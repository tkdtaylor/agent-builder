package telegram

import (
	"errors"
	"net/url"
	"strings"
)

const redactedTokenPlaceholder = "[REDACTED]"

type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string {
	return e.msg
}

func (e *redactedError) Unwrap() error {
	return e.cause
}

// tokenVariants returns the distinct non-empty representations of botToken that
// can appear in HTTP URLs, error strings, or log attributes (raw token, URL path
// escaped, URL query escaped, and lowercase percent-encoded colon).
func tokenVariants(token string) []string {
	if token == "" {
		return nil
	}
	candidates := []string{
		token,
		url.PathEscape(token),
		url.QueryEscape(token),
		strings.ReplaceAll(url.QueryEscape(token), "%3A", "%3a"),
	}
	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, c := range candidates {
		if c == "" {
			continue
		}
		if _, ok := seen[c]; ok {
			continue
		}
		seen[c] = struct{}{}
		out = append(out, c)
	}
	return out
}

func containsBotToken(s, token string) bool {
	if s == "" || token == "" {
		return false
	}
	for _, v := range tokenVariants(token) {
		if strings.Contains(s, v) {
			return true
		}
	}
	return false
}

// redactBotToken scrubs botToken and its URL-encoded forms from s, replacing
// each occurrence with [REDACTED].
func redactBotToken(s, token string) string {
	if s == "" || token == "" {
		return s
	}
	out := s
	for _, v := range tokenVariants(token) {
		out = strings.ReplaceAll(out, v, redactedTokenPlaceholder)
	}
	return out
}

// sanitizeBotToken scrubs botToken (and URL-encoded variants) from err and every
// wrapped error in its Unwrap chain (including *url.Error.URL) while preserving
// sentinel matching via errors.Is (such as context.Canceled and
// context.DeadlineExceeded).
func sanitizeBotToken(err error, token string) error {
	if err == nil || token == "" {
		return err
	}

	var uErr *url.Error
	if errors.As(err, &uErr) && err == uErr {
		return &url.Error{
			Op:  uErr.Op,
			URL: redactBotToken(uErr.URL, token),
			Err: sanitizeBotToken(uErr.Err, token),
		}
	}

	child := errors.Unwrap(err)
	cleanChild := sanitizeBotToken(child, token)
	rawMsg := err.Error()
	hasToken := containsBotToken(rawMsg, token)

	if !hasToken && cleanChild == child {
		return err
	}
	if cleanChild == nil {
		return errors.New(redactBotToken(rawMsg, token))
	}
	return &redactedError{
		msg:   redactBotToken(rawMsg, token),
		cause: cleanChild,
	}
}
