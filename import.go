package actual

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ImportTransactions imports a batch of transactions into the specified account
// (matched by UUID or exact name), performing:
//  1. Exact deduplication by ImportedID (stored as financial_id).
//  2. Optional 7-day same-amount fuzzy matching (preferring same payee).
//  3. Optional updates to existing matched transactions (e.g. pending -> cleared).
//  4. Payee resolution / creation (including transfer payees).
//  5. Actual Budget rules execution (pre -> default -> post) when opts.ApplyRules is true.
//
// Call Commit(ctx) after ImportTransactions to push all changes to the Actual server.
func (c *Client) ImportTransactions(
	ctx context.Context,
	accountIDOrName string,
	inputs []TransactionInput,
	opts *ImportOptions,
) (*ImportResult, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	if opts == nil {
		opts = DefaultImportOptions()
	}

	acct, err := c.Account(ctx, accountIDOrName)
	if err != nil {
		return nil, err
	}

	// Parse rules upfront when ApplyRules is enabled so strict mode fails before mutating anything.
	var ruleset *RuleSet
	if opts.ApplyRules {
		ruleset, err = c.Rules(ctx, opts.StrictRules)
		if err != nil {
			return nil, err
		}
	}

	result := &ImportResult{}
	matchedIDs := make(map[string]bool)

	for _, in := range inputs {
		dateInt, err := DateToInt(in.Date)
		if err != nil {
			return nil, err
		}

		importedPayee := strings.TrimSpace(in.ImportedPayee)
		payeeName := strings.TrimSpace(in.PayeeName)
		if payeeName == "" {
			payeeName = importedPayee
		}

		// Check for an existing match by ImportedID or 7-day fuzzy window.
		existing, err := c.matchTransaction(ctx, acct.ID, in.Date, payeeName, in.Amount, in.ImportedID, opts.FuzzyMatch, matchedIDs)
		if err != nil {
			return nil, err
		}

		if existing != nil {
			matchedIDs[existing.ID] = true
			if !opts.UpdateExisting {
				result.Skipped++
				continue
			}
			updates := map[string]any{}
			if existing.Cleared != in.Cleared {
				existing.Cleared = in.Cleared
				updates["cleared"] = boolToInt(in.Cleared)
			}
			if in.Notes != "" && existing.Notes != in.Notes {
				existing.Notes = in.Notes
				updates["notes"] = in.Notes
			}
			if in.ImportedID != "" && existing.ImportedID != in.ImportedID {
				existing.ImportedID = in.ImportedID
				updates["financial_id"] = in.ImportedID
			}
			if existing.Date != in.Date {
				existing.Date = in.Date
				updates["date"] = dateInt
			}
			if len(updates) == 0 {
				result.Skipped++
				continue
			}
			if err := c.store.RecordMutation(ctx, "transactions", existing.ID, updates, false); err != nil {
				return nil, err
			}
			result.Updated = append(result.Updated, existing)
			continue
		}

		// Create new transaction.
		var payeeID string
		if payeeName != "" {
			p, err := c.GetOrCreatePayee(ctx, payeeName)
			if err != nil {
				return nil, err
			}
			if p != nil {
				payeeID = p.ID
			}
		}

		tx := &Transaction{
			ID:            uuid.NewString(),
			AccountID:     acct.ID,
			Date:          in.Date,
			Amount:        in.Amount,
			PayeeID:       payeeID,
			ImportedPayee: importedPayee,
			CategoryID:    in.CategoryID,
			Notes:         in.Notes,
			ImportedID:    in.ImportedID,
			Cleared:       in.Cleared,
			SortOrder:     float64(time.Now().UnixMilli()),
		}

		cols := map[string]any{
			"acct":                 tx.AccountID,
			"date":                 dateInt,
			"amount":               tx.Amount,
			"description":          nilIfEmpty(tx.PayeeID),
			"imported_description": nilIfEmpty(tx.ImportedPayee),
			"category":             nilIfEmpty(tx.CategoryID),
			"notes":                nilIfEmpty(tx.Notes),
			"financial_id":         nilIfEmpty(tx.ImportedID),
			"cleared":              boolToInt(tx.Cleared),
			"reconciled":           int64(0),
			"isParent":             int64(0),
			"isChild":              int64(0),
			"sort_order":           tx.SortOrder,
			"tombstone":            int64(0),
		}
		if err := c.store.RecordMutation(ctx, "transactions", tx.ID, cols, true); err != nil {
			return nil, err
		}

		matchedIDs[tx.ID] = true
		result.Added = append(result.Added, tx)
	}

	// Run Actual rules on newly added transactions (pre -> default -> post).
	if ruleset != nil && len(result.Added) > 0 {
		if err := c.applyRuleSet(ctx, ruleset, result.Added); err != nil {
			return nil, err
		}
	}

	return result, nil
}

func (c *Client) matchTransaction(
	ctx context.Context,
	accountID, dateStr, payeeName string,
	amount int64,
	importedID string,
	fuzzy bool,
	alreadyMatched map[string]bool,
) (*Transaction, error) {
	// 1. Exact match by financial_id (imported_id).
	if importedID != "" {
		row := c.store.DB().QueryRowContext(ctx, `
			SELECT id, acct, date, COALESCE(amount, 0),
			       COALESCE(description, ''), COALESCE(imported_description, ''),
			       COALESCE(category, ''), COALESCE(notes, ''), COALESCE(financial_id, ''),
			       COALESCE(cleared, 0), COALESCE(reconciled, 0), COALESCE(pending, 0),
			       COALESCE(transferred_id, ''), COALESCE(schedule, ''), COALESCE(parent_id, ''),
			       COALESCE(isParent, 0), COALESCE(isChild, 0), COALESCE(starting_balance_flag, 0),
			       COALESCE(sort_order, 0), COALESCE(tombstone, 0)
			FROM transactions
			WHERE acct = ? AND financial_id = ? AND COALESCE(tombstone, 0) = 0
			LIMIT 1
		`, accountID, importedID)
		tx, err := scanTransaction(row)
		if err == nil {
			return tx, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}

	if !fuzzy {
		return nil, nil
	}

	// 2. Fuzzy match: same account + exact amount within +-7 days (excluding child splits).
	targetDate, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return nil, err
	}
	startInt, _ := DateToInt(targetDate.AddDate(0, 0, -7).Format("2006-01-02"))
	endInt, _ := DateToInt(targetDate.AddDate(0, 0, 8).Format("2006-01-02"))

	rows, err := c.store.DB().QueryContext(ctx, `
		SELECT id, acct, date, COALESCE(amount, 0),
		       COALESCE(description, ''), COALESCE(imported_description, ''),
		       COALESCE(category, ''), COALESCE(notes, ''), COALESCE(financial_id, ''),
		       COALESCE(cleared, 0), COALESCE(reconciled, 0), COALESCE(pending, 0),
		       COALESCE(transferred_id, ''), COALESCE(schedule, ''), COALESCE(parent_id, ''),
		       COALESCE(isParent, 0), COALESCE(isChild, 0), COALESCE(starting_balance_flag, 0),
		       COALESCE(sort_order, 0), COALESCE(tombstone, 0)
		FROM transactions
		WHERE acct = ?
		  AND amount = ?
		  AND date >= ? AND date < ?
		  AND COALESCE(isChild, 0) = 0
		  AND COALESCE(tombstone, 0) = 0
	`, accountID, amount, startInt, endInt)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var candidates []*Transaction
	for rows.Next() {
		tx, err := scanTransaction(rows)
		if err != nil {
			return nil, err
		}
		if alreadyMatched[tx.ID] {
			continue
		}
		candidates = append(candidates, tx)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(candidates) == 0 {
		return nil, nil
	}

	// Sort by closest date to targetDate.
	sort.Slice(candidates, func(i, j int) bool {
		di, _ := time.Parse("2006-01-02", candidates[i].Date)
		dj, _ := time.Parse("2006-01-02", candidates[j].Date)
		return math.Abs(di.Sub(targetDate).Hours()) < math.Abs(dj.Sub(targetDate).Hours())
	})

	// Prefer a candidate with matching payee if one exists.
	if payeeName != "" {
		if p, err := c.Payee(ctx, payeeName); err == nil && p != nil {
			for _, cand := range candidates {
				if cand.PayeeID == p.ID {
					return cand, nil
				}
			}
		}
	}
	return candidates[0], nil
}

// setTransactionPayee updates a transaction's payee, creating or removing the paired
// transfer transaction if the payee is a transfer payee.
func (c *Client) setTransactionPayee(ctx context.Context, tx *Transaction, newPayeeID string) error {
	// If the old payee was a transfer, tombstone the old paired transfer transaction.
	if tx.PayeeID != "" && tx.TransferredID != "" {
		oldPayee, err := c.Payee(ctx, tx.PayeeID)
		if err == nil && oldPayee != nil && oldPayee.TransferAcct != "" {
			if err := c.store.RecordMutation(ctx, "transactions", tx.TransferredID, map[string]any{
				"tombstone": int64(1),
			}, false); err != nil {
				return err
			}
			tx.TransferredID = ""
			if err := c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{
				"transferred_id": nil,
			}, false); err != nil {
				return err
			}
		}
	}

	updates := map[string]any{"description": nilIfEmpty(newPayeeID)}
	tx.PayeeID = newPayeeID

	if newPayeeID != "" {
		newPayee, err := c.Payee(ctx, newPayeeID)
		if err == nil && newPayee != nil && newPayee.TransferAcct != "" {
			// Look up the transfer payee representing tx.AccountID.
			var sourceTransferPayeeID string
			_ = c.store.DB().QueryRowContext(ctx,
				`SELECT id FROM payees WHERE transfer_acct = ? AND COALESCE(tombstone, 0) = 0 LIMIT 1`,
				tx.AccountID,
			).Scan(&sourceTransferPayeeID)

			transferID := uuid.NewString()
			dateInt, _ := DateToInt(tx.Date)
			if err := c.store.RecordMutation(ctx, "transactions", transferID, map[string]any{
				"acct":           newPayee.TransferAcct,
				"date":           dateInt,
				"amount":         -tx.Amount,
				"description":    nilIfEmpty(sourceTransferPayeeID),
				"notes":          nilIfEmpty(tx.Notes),
				"cleared":        boolToInt(tx.Cleared),
				"reconciled":     int64(0),
				"isParent":       int64(0),
				"isChild":        int64(0),
				"transferred_id": tx.ID,
				"sort_order":     float64(time.Now().UnixMilli()),
				"tombstone":      int64(0),
			}, true); err != nil {
				return err
			}

			tx.TransferredID = transferID
			updates["transferred_id"] = transferID

			// Clear category for on-budget transfers.
			if targetAcct, err := c.Account(ctx, newPayee.TransferAcct); err == nil && !targetAcct.OffBudget {
				tx.CategoryID = ""
				updates["category"] = nil
			}
		}
	}

	return c.store.RecordMutation(ctx, "transactions", tx.ID, updates, false)
}

func boolToInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// String returns a human-readable summary of ImportResult.
func (r *ImportResult) String() string {
	return fmt.Sprintf("added=%d updated=%d skipped=%d", len(r.Added), len(r.Updated), r.Skipped)
}
