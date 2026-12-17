// Package crdt implements Actual Budget's Hybrid Unique Logical Clock (HULC)
// timestamps and protobuf wire encoding for CRDT synchronization.
package crdt

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	maxCounter      = 0xFFFF
	hulcTimeLayout  = "2006-01-02T15:04:05.000"
	clientIDLength  = 16
	nullTimeRFC3339 = "1970-01-01T00:00:00.000"
)

// ErrCounterOverflow is returned when more than 65535 messages are generated
// within the same millisecond.
var ErrCounterOverflow = errors.New("HULC timestamp counter overflow")

// HULC is a Hybrid Unique Logical Clock generator compatible with Actual Budget.
// Timestamps serialize into a 46-character lexicographically sortable string:
//
//	2015-04-24T22:23:42.123Z-1000-0123456789ABCDEF
type HULC struct {
	mu       sync.Mutex
	ts       time.Time
	hasTS    bool
	counter  uint16
	clientID string
}

// NewHULC creates a new HULC clock with the given client ID. If clientID is
// empty, a random 16-character hex ID is generated.
func NewHULC(clientID string) *HULC {
	if clientID == "" {
		clientID = RandomClientID()
	}
	return &HULC{
		clientID: clientID,
	}
}

// ParseHULC parses an Actual HULC timestamp string into a HULC clock state.
func ParseHULC(raw string) (*HULC, error) {
	timePart, rest, ok := strings.Cut(raw, "Z")
	if !ok {
		return nil, fmt.Errorf("invalid HULC timestamp %q: missing Z separator", raw)
	}
	parsedTime, err := time.Parse(hulcTimeLayout, timePart)
	if err != nil {
		return nil, fmt.Errorf("invalid HULC timestamp %q: %w", raw, err)
	}
	// rest is "-CCCC-CLIENTID"
	segments := strings.Split(rest, "-")
	if len(segments) < 3 {
		return nil, fmt.Errorf("invalid HULC timestamp %q: missing counter or client ID", raw)
	}
	counterVal, err := strconv.ParseUint(segments[len(segments)-2], 16, 16)
	if err != nil {
		return nil, fmt.Errorf("invalid HULC counter in %q: %w", raw, err)
	}
	clientID := segments[len(segments)-1]
	return &HULC{
		ts:       parsedTime.UTC(),
		hasTS:    true,
		counter:  uint16(counterVal),
		clientID: clientID,
	}, nil
}

// RandomClientID generates a random 16-character client ID matching Actual's format.
func RandomClientID() string {
	hex := strings.ReplaceAll(uuid.NewString(), "-", "")
	return hex[len(hex)-clientIDLength:]
}

// ClientID returns the clock's client identifier.
func (h *HULC) ClientID() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clientID
}

// String returns the current HULC timestamp without advancing the clock.
func (h *HULC) String() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.formatLocked()
}

func (h *HULC) formatLocked() string {
	ts := time.Unix(0, 0).UTC()
	if h.hasTS {
		ts = h.ts
	}
	return fmt.Sprintf("%sZ-%04X-%s", ts.UTC().Format(hulcTimeLayout), h.counter, h.clientID)
}

// Next advances the HULC clock using the current UTC time (or optional override)
// and returns the formatted 46-character timestamp.
func (h *HULC) Next(nowOverride ...time.Time) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()

	now := time.Now().UTC()
	if len(nowOverride) > 0 && !nowOverride[0].IsZero() {
		now = nowOverride[0].UTC()
	}
	now = now.Truncate(time.Millisecond)

	logical := now
	if h.hasTS && h.ts.After(logical) {
		logical = h.ts
	}

	var nextCounter uint32
	if h.hasTS && h.ts.Equal(logical) {
		nextCounter = uint32(h.counter) + 1
	} else {
		nextCounter = 0
	}

	if nextCounter > maxCounter {
		return "", ErrCounterOverflow
	}

	h.ts = logical
	h.hasTS = true
	h.counter = uint16(nextCounter)
	return h.formatLocked(), nil
}

// NullTimestamp returns the epoch HULC timestamp used when pushing local changes
// without requesting a historical diff.
func NullTimestamp(clientID string) string {
	if clientID == "" {
		clientID = RandomClientID()
	}
	return fmt.Sprintf("%sZ-0000-%s", nullTimeRFC3339, clientID)
}
