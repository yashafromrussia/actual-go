package actual

import (
	"fmt"
	"time"
)

// BudgetFile describes a remote budget file hosted on an Actual server.
type BudgetFile struct {
	FileID       string
	GroupID      string // Sync ID shown in Actual Settings -> Advanced -> Sync ID
	Name         string
	Encrypted    bool
	EncryptKeyID string
}

// ServerInfo describes the connected Actual server build metadata.
type ServerInfo struct {
	Name        string
	Description string
	Version     string
}

// Account represents an Actual Budget account.
type Account struct {
	ID        string
	Name      string
	OffBudget bool
	Closed    bool
	SortOrder float64
}

// CategoryGroup represents an Actual Budget category group.
type CategoryGroup struct {
	ID        string
	Name      string
	IsIncome  bool
	Hidden    bool
	SortOrder float64
}

// Category represents an Actual Budget category.
type Category struct {
	ID        string
	Name      string
	GroupID   string
	IsIncome  bool
	Hidden    bool
	SortOrder float64
}

// Payee represents an Actual Budget payee.
// Transfer payees have TransferAcct set to the target Account.ID.
type Payee struct {
	ID           string
	Name         string
	CategoryID   string
	TransferAcct string
}

// Transaction represents a transaction stored in Actual Budget.
//
// Amount is stored as integer minor units (e.g. cents: -$15.50 is -1550).
// Date is stored as YYYY-MM-DD (converted to/from Actual's integer YYYYMMDD).
type Transaction struct {
	ID                  string
	AccountID           string
	Date                string // YYYY-MM-DD
	Amount              int64  // Minor units (cents); negative for outflows, positive for inflows
	PayeeID             string
	ImportedPayee       string
	CategoryID          string
	Notes               string
	ImportedID          string // Stored in SQLite as financial_id
	Cleared             bool
	Reconciled          bool
	Pending             bool
	TransferredID       string
	ScheduleID          string
	ParentID            string
	IsParent            bool
	IsChild             bool
	StartingBalanceFlag bool
	SortOrder           float64
	Tombstone           bool

	// Splits holds child split transactions when IsParent is true.
	Splits []*Transaction
}

// TransactionInput is the input structure for ImportTransactions.
type TransactionInput struct {
	// Date in YYYY-MM-DD format (required).
	Date string
	// Amount in minor units (cents). Negative for expenses, positive for income.
	Amount int64
	// PayeeName is the human-readable payee name. If empty, ImportedPayee is used.
	PayeeName string
	// ImportedPayee is the raw bank payee description (matched by rules on imported_description).
	ImportedPayee string
	// CategoryID optionally sets the category UUID directly (before rules run).
	CategoryID string
	// Notes is an optional memo/description.
	Notes string
	// ImportedID is a stable external transaction ID (e.g. Up Bank transaction UUID)
	// used for exact deduplication on subsequent imports.
	ImportedID string
	// Cleared indicates whether the transaction has settled/cleared.
	Cleared bool
}

// TransactionFilter narrows results returned by Client.Transactions.
type TransactionFilter struct {
	AccountID      string
	CategoryID     string
	StartDate      string // Inclusive YYYY-MM-DD
	EndDate        string // Exclusive YYYY-MM-DD
	IncludeDeleted bool
	IncludeParents bool
}

// ImportOptions configures Client.ImportTransactions behavior.
type ImportOptions struct {
	// ApplyRules runs Actual's rules engine on newly imported transactions.
	// Defaults to true when ImportOptions is nil or via DefaultImportOptions().
	ApplyRules bool
	// StrictRules fails the import if any stored rule cannot be parsed.
	// When false, unsupported rules are logged and skipped.
	StrictRules bool
	// FuzzyMatch enables Actual's 7-day same-amount fuzzy deduplication when
	// ImportedID does not match an existing transaction.
	FuzzyMatch bool
	// UpdateExisting updates matched transactions (e.g. Cleared status or Notes)
	// when a transaction with the same ImportedID is re-imported.
	UpdateExisting bool
}

// DefaultImportOptions returns recommended defaults for bank sync imports:
// rules enabled, non-strict rule parsing, fuzzy matching enabled, and updating existing matches.
func DefaultImportOptions() *ImportOptions {
	return &ImportOptions{
		ApplyRules:     true,
		StrictRules:    false,
		FuzzyMatch:     true,
		UpdateExisting: true,
	}
}

// ImportResult summarizes the outcome of ImportTransactions.
type ImportResult struct {
	Added   []*Transaction
	Updated []*Transaction
	Skipped int
}

// DateToInt converts a YYYY-MM-DD date string to Actual's integer YYYYMMDD format.
func DateToInt(dateStr string) (int64, error) {
	t, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return 0, fmt.Errorf("invalid date %q (expected YYYY-MM-DD): %w", dateStr, err)
	}
	return int64(t.Year()*10000 + int(t.Month())*100 + t.Day()), nil
}

// IntToDate converts Actual's integer YYYYMMDD format to YYYY-MM-DD.
func IntToDate(v int64) string {
	if v <= 0 {
		return ""
	}
	year := v / 10000
	month := (v / 100) % 100
	day := v % 100
	return fmt.Sprintf("%04d-%02d-%02d", year, month, day)
}
