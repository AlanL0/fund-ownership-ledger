package domain

import "testing"

func TestParseEffective(t *testing.T) {
	day, err := ParseEffective("2024-03-01")
	if err != nil {
		t.Fatal(err)
	}
	if day.Precision != PrecisionDay || day.Canon != "2024-03-01" {
		t.Fatalf("day: %+v", day)
	}
	if got := day.At.Format("2006-01-02T15:04:05Z"); got != "2024-03-01T00:00:00Z" {
		t.Fatalf("date means start of that UTC day, got %s", got)
	}

	sec, err := ParseEffective("2024-06-15T14:30:05Z")
	if err != nil {
		t.Fatal(err)
	}
	if sec.Precision != PrecisionSecond || sec.At.Format("2006-01-02T15:04:05Z") != "2024-06-15T14:30:05Z" {
		t.Fatalf("second: %+v", sec)
	}

	rejected := []string{
		"",
		"2024-02-31",
		"2024-3-01",
		"2024-06-15T14:30:05",
		"2024-06-15T14:30:05+00:00",
		"2024-06-15T14:30:05.000Z",
		"2024-06-15t14:30:05Z",
		"2024-06-15T14:30:05.1Z",
	}
	for _, s := range rejected {
		if _, err := ParseEffective(s); err != ErrInvalidTime {
			t.Fatalf("%q: got %v, want invalid_time", s, err)
		}
	}
}
