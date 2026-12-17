package actual

import (
	"errors"

	"github.com/yashafromrussia/actual-go/internal/api"
	"github.com/yashafromrussia/actual-go/internal/crypto"
)

var (
	// ErrUnauthorized is returned when authentication with the Actual server fails.
	ErrUnauthorized = api.ErrUnauthorized

	// ErrDecryptionFailed is returned when decrypting an E2EE budget file or sync message fails.
	ErrDecryptionFailed = crypto.ErrDecryptionFailed

	// ErrEncryptionPasswordRequired is returned when opening an E2EE budget without WithEncryptionPassword.
	ErrEncryptionPasswordRequired = errors.New("budget is encrypted: encryption password is required")

	// ErrBudgetNotFound is returned when no matching budget file exists on the server.
	ErrBudgetNotFound = errors.New("budget file not found")

	// ErrAmbiguousBudget is returned when multiple budget files match the provided identifier.
	ErrAmbiguousBudget = errors.New("multiple budget files match identifier")

	// ErrAccountNotFound is returned when an account ID or name cannot be found in the budget.
	ErrAccountNotFound = errors.New("account not found")

	// ErrNotOpen is returned when calling budget operations before Open.
	ErrNotOpen = errors.New("no budget is open: call Open first")

	// ErrUnsupportedRule is returned in strict mode when a rule uses an unsupported operator or action.
	ErrUnsupportedRule = errors.New("unsupported rule")
)
