// Package domain holds the ownership rules that do not depend on storage.
package domain

import (
	"errors"
	"time"
)

const TreasuryID = "treasury"

const (
	PrecisionDay    = "day"
	PrecisionSecond = "second"
)

// Sentinel errors are the API's error codes. The text is that code.
var (
	ErrNotFound            = errors.New("not_found")
	ErrInvalidAmount       = errors.New("invalid_amount")
	ErrInvalidTime         = errors.New("invalid_time")
	ErrInvalidParty        = errors.New("invalid_party")
	ErrInvalidName         = errors.New("invalid_name")
	ErrInvalidBody         = errors.New("invalid_body")
	ErrInsufficientUnits   = errors.New("insufficient_units")
	ErrNegativeHistory     = errors.New("negative_history")
	ErrIdempotencyConflict = errors.New("idempotency_conflict")
	ErrIdempotencyKey      = errors.New("idempotency_key_required")
	ErrAlreadyReversed     = errors.New("already_reversed")
	ErrNotReversible       = errors.New("not_reversible")
)

// Effective is when ownership changes. A date is the start of that UTC day.
// A timestamp is that UTC second. Nothing finer is accepted.
type Effective struct {
	Precision string
	At        time.Time
	Canon     string
}

// ParseEffective accepts YYYY-MM-DD or YYYY-MM-DDTHH:MM:SSZ.
func ParseEffective(s string) (Effective, error) {
	if len(s) == 10 && s[4] == '-' && s[7] == '-' {
		t, err := time.Parse("2006-01-02", s)
		if err != nil || t.Format("2006-01-02") != s {
			return Effective{}, ErrInvalidTime
		}
		return Effective{Precision: PrecisionDay, At: t, Canon: s}, nil
	}
	if len(s) != 20 || s[len(s)-1] != 'Z' {
		return Effective{}, ErrInvalidTime
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil || t.UTC().Format("2006-01-02T15:04:05Z") != s {
		return Effective{}, ErrInvalidTime
	}
	return Effective{Precision: PrecisionSecond, At: t.UTC(), Canon: s}, nil
}
