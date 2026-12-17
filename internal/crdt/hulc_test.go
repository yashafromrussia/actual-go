package crdt

import (
	"testing"
	"time"
)

func TestHULCMonotonicAndParse(t *testing.T) {
	c := NewHULC("0123456789ABCDEF")
	t0 := time.Date(2026, 12, 18, 6, 30, 0, 123_456_789, time.UTC)

	ts1, err := c.Next(t0)
	if err != nil {
		t.Fatalf("Next(t0) failed: %v", err)
	}
	want1 := "2026-12-18T06:30:00.123Z-0000-0123456789ABCDEF"
	if ts1 != want1 {
		t.Fatalf("got %q, want %q", ts1, want1)
	}
	if len(ts1) != 46 {
		t.Fatalf("expected 46-char HULC timestamp, got %d", len(ts1))
	}

	// Same millisecond increments counter
	ts2, err := c.Next(t0)
	if err != nil {
		t.Fatalf("Next(t0) 2nd call failed: %v", err)
	}
	want2 := "2026-12-18T06:30:00.123Z-0001-0123456789ABCDEF"
	if ts2 != want2 {
		t.Fatalf("got %q, want %q", ts2, want2)
	}

	// Backward clock still advances counter monotonically
	ts3, err := c.Next(t0.Add(-5 * time.Second))
	if err != nil {
		t.Fatalf("Next(t0-5s) failed: %v", err)
	}
	want3 := "2026-12-18T06:30:00.123Z-0002-0123456789ABCDEF"
	if ts3 != want3 {
		t.Fatalf("got %q, want %q", ts3, want3)
	}

	// Advancing clock resets counter
	ts4, err := c.Next(t0.Add(time.Millisecond))
	if err != nil {
		t.Fatalf("Next(t0+1ms) failed: %v", err)
	}
	want4 := "2026-12-18T06:30:00.124Z-0000-0123456789ABCDEF"
	if ts4 != want4 {
		t.Fatalf("got %q, want %q", ts4, want4)
	}

	// Parse round-trip
	parsed, err := ParseHULC(ts3)
	if err != nil {
		t.Fatalf("ParseHULC(%q) failed: %v", ts3, err)
	}
	if parsed.String() != ts3 {
		t.Fatalf("parsed round-trip mismatch: got %q, want %q", parsed.String(), ts3)
	}
}
