package actual

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/unicode/norm"
)

// ConditionOp represents an Actual Budget rule condition operator.
type ConditionOp string

// Supported Actual Budget rule condition operators.
const (
	OpIs             ConditionOp = "is"
	OpIsNot          ConditionOp = "isNot"
	OpIsApprox       ConditionOp = "isapprox"
	OpGT             ConditionOp = "gt"
	OpGTE            ConditionOp = "gte"
	OpLT             ConditionOp = "lt"
	OpLTE            ConditionOp = "lte"
	OpContains       ConditionOp = "contains"
	OpDoesNotContain ConditionOp = "doesNotContain"
	OpOneOf          ConditionOp = "oneOf"
	OpNotOneOf       ConditionOp = "notOneOf"
	OpIsBetween      ConditionOp = "isbetween"
	OpMatches        ConditionOp = "matches"
	OpHasTags        ConditionOp = "hasTags"
	OpOnBudget       ConditionOp = "onBudget"
	OpOffBudget      ConditionOp = "offBudget"
)

// ActionOp represents an Actual Budget rule action operator.
type ActionOp string

// Supported Actual Budget rule action operators.
const (
	ActionSet               ActionOp = "set"
	ActionSetSplitAmount    ActionOp = "set-split-amount"
	ActionLinkSchedule      ActionOp = "link-schedule"
	ActionPrependNotes      ActionOp = "prepend-notes"
	ActionAppendNotes       ActionOp = "append-notes"
	ActionDeleteTransaction ActionOp = "delete-transaction"
)

// Rule represents an Actual Budget rule stored in the rules table.
type Rule struct {
	ID         string
	Stage      string // "pre", "", or "post"
	Operation  string // "and" or "or"
	Conditions []RuleCondition
	Actions    []RuleAction
}

// RuleCondition is a single predicate in a Rule.
type RuleCondition struct {
	Field   string          `json:"field"`
	Op      ConditionOp     `json:"op"`
	Value   json.RawMessage `json:"value"`
	Type    string          `json:"type,omitempty"`
	Options map[string]any  `json:"options,omitempty"`
}

// RuleAction is a single mutation in a Rule.
type RuleAction struct {
	Field   string          `json:"field,omitempty"`
	Op      ActionOp        `json:"op"`
	Value   json.RawMessage `json:"value"`
	Type    string          `json:"type,omitempty"`
	Options map[string]any  `json:"options,omitempty"`
}

// RuleSet is an ordered collection of Actual Budget rules.
type RuleSet struct {
	Rules []Rule
}

var tagPattern = regexp.MustCompile(`#[\p{L}\p{N}_-]+`)

// normalizeString matches Actual's NFD lowercase string normalization.
func normalizeString(s string) string {
	return norm.NFD.String(strings.ToLower(s))
}

func normalizeField(field string) string {
	switch field {
	case "payee":
		return "description"
	case "account":
		return "acct"
	case "imported_payee":
		return "imported_description"
	default:
		return field
	}
}

// Rules loads all non-deleted rules from the open budget.
// When strict is false, rules with malformed JSON are logged and skipped.
func (c *Client) Rules(ctx context.Context, strict bool) (*RuleSet, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	rows, err := c.store.DB().QueryContext(ctx, `
		SELECT id, COALESCE(stage, ''), COALESCE(conditions_op, 'and'), COALESCE(conditions, ''), COALESCE(actions, '')
		FROM rules
		WHERE COALESCE(tombstone, 0) = 0
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	rs := &RuleSet{}
	for rows.Next() {
		var (
			id, stage, op, condJSON, actJSON string
		)
		if err := rows.Scan(&id, &stage, &op, &condJSON, &actJSON); err != nil {
			return nil, err
		}
		if strings.TrimSpace(condJSON) == "" || strings.TrimSpace(actJSON) == "" {
			continue
		}
		var conds []RuleCondition
		if err := json.Unmarshal([]byte(condJSON), &conds); err != nil {
			if strict {
				return nil, fmt.Errorf("%w: rule %s conditions: %v", ErrUnsupportedRule, id, err)
			}
			c.logger.Warn("skipping rule with unparseable conditions", "ruleId", id, "error", err)
			continue
		}
		var acts []RuleAction
		if err := json.Unmarshal([]byte(actJSON), &acts); err != nil {
			if strict {
				return nil, fmt.Errorf("%w: rule %s actions: %v", ErrUnsupportedRule, id, err)
			}
			c.logger.Warn("skipping rule with unparseable actions", "ruleId", id, "error", err)
			continue
		}
		if len(conds) == 0 || len(acts) == 0 {
			continue
		}

		// Normalize aliases
		op = strings.ToLower(op)
		switch op {
		case "all", "":
			op = "and"
		case "any":
			op = "or"
		}
		for i := range conds {
			conds[i].Field = normalizeField(conds[i].Field)
			switch conds[i].Field {
			case "amount_inflow":
				conds[i].Field = "amount"
				if conds[i].Options == nil {
					conds[i].Options = map[string]any{"inflow": true}
				}
			case "amount_outflow":
				conds[i].Field = "amount"
				if conds[i].Options == nil {
					conds[i].Options = map[string]any{"outflow": true}
				}
			}
		}
		for i := range acts {
			acts[i].Field = normalizeField(acts[i].Field)
			if acts[i].Op == "" {
				acts[i].Op = ActionSet
			}
		}

		rs.Rules = append(rs.Rules, Rule{
			ID:         id,
			Stage:      stage,
			Operation:  op,
			Conditions: conds,
			Actions:    acts,
		})
	}
	return rs, rows.Err()
}

// RunRules executes all stored budget rules (in Actual's stage order: pre -> default -> post)
// on the given transactions, persisting any resulting field updates into the local store
// and CRDT outbox.
func (c *Client) RunRules(ctx context.Context, txns []*Transaction, strict bool) error {
	if c.store == nil {
		return ErrNotOpen
	}
	if len(txns) == 0 {
		return nil
	}
	rs, err := c.Rules(ctx, strict)
	if err != nil {
		return err
	}
	return c.applyRuleSet(ctx, rs, txns)
}

func (c *Client) applyRuleSet(ctx context.Context, rs *RuleSet, txns []*Transaction) error {
	if rs == nil || len(rs.Rules) == 0 || len(txns) == 0 {
		return nil
	}
	// Cache account offbudget status for onBudget/offBudget conditions.
	acctOffBudget := map[string]bool{}
	if accounts, err := c.Accounts(ctx); err == nil {
		for _, a := range accounts {
			acctOffBudget[a.ID] = a.OffBudget
		}
	}

	stages := []string{"pre", "", "post"}
	for _, stage := range stages {
		for i := range rs.Rules {
			rule := &rs.Rules[i]
			if rule.Stage != stage {
				continue
			}
			for _, tx := range txns {
				if tx.Tombstone {
					continue
				}
				if !evaluateRule(rule, tx, acctOffBudget) {
					continue
				}
				if err := c.executeRuleActions(ctx, rule, tx); err != nil {
					return fmt.Errorf("execute rule %s on transaction %s: %w", rule.ID, tx.ID, err)
				}
			}
		}
	}
	return nil
}

func evaluateRule(r *Rule, tx *Transaction, acctOffBudget map[string]bool) bool {
	if len(r.Conditions) == 0 {
		return false
	}
	if r.Operation == "or" {
		for i := range r.Conditions {
			if evaluateCondition(&r.Conditions[i], tx, acctOffBudget) {
				return true
			}
		}
		return false
	}
	for i := range r.Conditions {
		if !evaluateCondition(&r.Conditions[i], tx, acctOffBudget) {
			return false
		}
	}
	return true
}

func evaluateCondition(cond *RuleCondition, tx *Transaction, acctOffBudget map[string]bool) bool {
	switch cond.Field {
	case "acct":
		return evalIDCondition(cond.Op, tx.AccountID, cond.Value, acctOffBudget)
	case "category":
		return evalIDCondition(cond.Op, tx.CategoryID, cond.Value, acctOffBudget)
	case "description":
		return evalIDCondition(cond.Op, tx.PayeeID, cond.Value, acctOffBudget)
	case "notes":
		return evalStringCondition(cond.Op, tx.Notes, cond.Value)
	case "imported_description":
		return evalStringCondition(cond.Op, tx.ImportedPayee, cond.Value)
	case "amount":
		return evalNumberCondition(cond.Op, tx.Amount, cond.Value, cond.Options)
	case "date":
		return evalDateCondition(cond.Op, tx.Date, cond.Value)
	case "cleared":
		return evalBoolCondition(cond.Op, tx.Cleared, cond.Value)
	case "reconciled":
		return evalBoolCondition(cond.Op, tx.Reconciled, cond.Value)
	default:
		return false
	}
}

func evalIDCondition(op ConditionOp, txVal string, raw json.RawMessage, acctOffBudget map[string]bool) bool {
	switch op {
	case OpOnBudget:
		off, ok := acctOffBudget[txVal]
		return ok && !off
	case OpOffBudget:
		off, ok := acctOffBudget[txVal]
		return ok && off
	case OpOneOf, OpNotOneOf:
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			return false
		}
		found := false
		for _, item := range list {
			if item == txVal {
				found = true
				break
			}
		}
		if op == OpOneOf {
			return found
		}
		return !found
	case OpIs, OpIsNot:
		if isJSONNull(raw) {
			isEmpty := txVal == ""
			if op == OpIs {
				return isEmpty
			}
			return !isEmpty
		}
		var target string
		if err := json.Unmarshal(raw, &target); err != nil {
			return false
		}
		if op == OpIs {
			return txVal == target
		}
		return txVal != target
	default:
		return false
	}
}

func evalStringCondition(op ConditionOp, txVal string, raw json.RawMessage) bool {
	normTx := normalizeString(txVal)
	switch op {
	case OpOneOf, OpNotOneOf:
		var list []string
		if err := json.Unmarshal(raw, &list); err != nil {
			return false
		}
		found := false
		for _, item := range list {
			if normalizeString(item) == normTx {
				found = true
				break
			}
		}
		if op == OpOneOf {
			return found
		}
		return !found
	default:
		var target string
		if !isJSONNull(raw) {
			if err := json.Unmarshal(raw, &target); err != nil {
				return false
			}
		}
		normTarget := normalizeString(target)
		switch op {
		case OpIs:
			return normTx == normTarget
		case OpIsNot:
			return normTx != normTarget
		case OpContains:
			return strings.Contains(normTx, normTarget)
		case OpDoesNotContain:
			return !strings.Contains(normTx, normTarget)
		case OpMatches:
			re, err := regexp.Compile("(?i)" + normTarget)
			if err != nil {
				return false
			}
			return re.MatchString(normTx)
		case OpHasTags:
			tags := tagPattern.FindAllString(normTarget, -1)
			for _, tag := range tags {
				if strings.Contains(normTx, tag) {
					return true
				}
			}
			return false
		default:
			return false
		}
	}
}

func evalNumberCondition(op ConditionOp, txVal int64, raw json.RawMessage, opts map[string]any) bool {
	outflow, _ := opts["outflow"].(bool)
	inflow, _ := opts["inflow"].(bool)
	if outflow && txVal > 0 {
		return false
	}
	if inflow && txVal < 0 {
		return false
	}

	// For outflow rules, compare magnitudes (positive outflow amounts) so
	// "outflow <= 2000" matches -$5.50 (-550 -> 550 <= 2000).
	cmpVal := txVal
	if outflow {
		cmpVal = -txVal
	}

	if op == OpIsBetween {
		var between struct {
			Num1 float64 `json:"num1"`
			Num2 float64 `json:"num2"`
		}
		if err := json.Unmarshal(raw, &between); err != nil {
			return false
		}
		n1, n2 := int64(math.Round(between.Num1)), int64(math.Round(between.Num2))
		if outflow {
			if n1 < 0 {
				n1 = -n1
			}
			if n2 < 0 {
				n2 = -n2
			}
		}
		if n1 > n2 {
			n1, n2 = n2, n1
		}
		return cmpVal >= n1 && cmpVal <= n2
	}

	var targetFloat float64
	if err := json.Unmarshal(raw, &targetFloat); err != nil {
		return false
	}
	target := int64(math.Round(targetFloat))
	if outflow && target < 0 {
		target = -target
	}

	switch op {
	case OpIs:
		return cmpVal == target
	case OpIsNot:
		return cmpVal != target
	case OpGT:
		return cmpVal > target
	case OpGTE:
		return cmpVal >= target
	case OpLT:
		return cmpVal < target
	case OpLTE:
		return cmpVal <= target
	case OpIsApprox:
		threshold := math.Round(math.Abs(float64(target))*0.075*100) / 100
		diff := math.Abs(float64(cmpVal - target))
		return diff <= threshold
	default:
		return false
	}
}

func evalDateCondition(op ConditionOp, txDateStr string, raw json.RawMessage) bool {
	txDate, err := time.Parse("2006-01-02", txDateStr)
	if err != nil {
		return false
	}
	var targetStr string
	if err := json.Unmarshal(raw, &targetStr); err != nil {
		// Complex recurring schedule object: skip gracefully.
		return false
	}
	targetDate, err := time.Parse("2006-01-02", targetStr)
	if err != nil {
		return false
	}
	switch op {
	case OpIs:
		return txDate.Equal(targetDate)
	case OpIsNot:
		return !txDate.Equal(targetDate)
	case OpGT:
		return txDate.After(targetDate)
	case OpGTE:
		return !txDate.Before(targetDate)
	case OpLT:
		return txDate.Before(targetDate)
	case OpLTE:
		return !txDate.After(targetDate)
	case OpIsApprox:
		diff := txDate.Sub(targetDate)
		if diff < 0 {
			diff = -diff
		}
		return diff <= 48*time.Hour
	default:
		return false
	}
}

func evalBoolCondition(op ConditionOp, txVal bool, raw json.RawMessage) bool {
	var target bool
	if err := json.Unmarshal(raw, &target); err != nil {
		var targetInt int
		if err2 := json.Unmarshal(raw, &targetInt); err2 != nil {
			return false
		}
		target = targetInt != 0
	}
	switch op {
	case OpIs:
		return txVal == target
	case OpIsNot:
		return txVal != target
	default:
		return false
	}
}

func isJSONNull(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null"
}

func (c *Client) executeRuleActions(ctx context.Context, rule *Rule, tx *Transaction) error {
	// Handle split-amount actions first, matching Actual's rule engine.
	if err := c.applySplitActions(ctx, rule, tx); err != nil {
		return err
	}

	for i := range rule.Actions {
		act := &rule.Actions[i]
		if act.Op == ActionSetSplitAmount {
			continue
		}
		target := tx
		if idx := actionSplitIndex(act); idx > 0 && idx <= len(tx.Splits) {
			target = tx.Splits[idx-1]
		}
		if err := c.applyAction(ctx, act, target); err != nil {
			return err
		}
	}
	return nil
}

func actionSplitIndex(act *RuleAction) int {
	if act.Options == nil {
		return 0
	}
	switch v := act.Options["splitIndex"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	default:
		return 0
	}
}

func (c *Client) applySplitActions(ctx context.Context, rule *Rule, tx *Transaction) error {
	var splitActs []*RuleAction
	for i := range rule.Actions {
		if rule.Actions[i].Op == ActionSetSplitAmount {
			splitActs = append(splitActs, &rule.Actions[i])
		}
	}
	if len(splitActs) == 0 || len(tx.Splits) > 0 || tx.IsChild {
		return nil
	}

	splits := make([]*Transaction, len(splitActs))
	remainder := tx.Amount

	// 1. fixed-amount
	for _, act := range splitActs {
		method, _ := act.Options["method"].(string)
		if method != "fixed-amount" {
			continue
		}
		var val float64
		if err := json.Unmarshal(act.Value, &val); err != nil {
			continue
		}
		amt := int64(math.Round(val))
		remainder -= amt
		idx := actionSplitIndex(act) - 1
		if idx >= 0 && idx < len(splits) {
			splits[idx] = newSplitChild(tx, amt)
		}
	}

	// 2. fixed-percent
	toDistribute := remainder
	for _, act := range splitActs {
		method, _ := act.Options["method"].(string)
		if method != "fixed-percent" {
			continue
		}
		var pct float64
		if err := json.Unmarshal(act.Value, &pct); err != nil {
			continue
		}
		amt := int64(math.Round(float64(toDistribute) * pct / 100.0))
		remainder -= amt
		idx := actionSplitIndex(act) - 1
		if idx >= 0 && idx < len(splits) {
			splits[idx] = newSplitChild(tx, amt)
		}
	}

	// 3. remainder
	var remActs []*RuleAction
	for _, act := range splitActs {
		method, _ := act.Options["method"].(string)
		if method == "remainder" {
			remActs = append(remActs, act)
		}
	}
	if len(remActs) == 0 && remainder != 0 {
		splits = append(splits, newSplitChild(tx, remainder))
	} else if len(remActs) > 0 {
		perSplit := int64(math.Round(float64(remainder) / float64(len(remActs))))
		for _, act := range remActs {
			idx := actionSplitIndex(act) - 1
			if idx >= 0 && idx < len(splits) {
				splits[idx] = newSplitChild(tx, perSplit)
				remainder -= perSplit
			}
		}
		lastIdx := actionSplitIndex(remActs[len(remActs)-1]) - 1
		if lastIdx >= 0 && lastIdx < len(splits) && splits[lastIdx] != nil {
			splits[lastIdx].Amount += remainder
		}
	}

	// Persist parent flags and child split rows
	tx.IsParent = true
	tx.IsChild = false
	if err := c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{
		"isParent": int64(1),
		"isChild":  int64(0),
	}, false); err != nil {
		return err
	}

	dateInt, _ := DateToInt(tx.Date)
	var persisted []*Transaction
	for idx, sp := range splits {
		if sp == nil {
			continue
		}
		sp.SortOrder = float64(-idx - 2)
		cols := map[string]any{
			"acct":        sp.AccountID,
			"date":        dateInt,
			"amount":      sp.Amount,
			"isParent":    int64(0),
			"isChild":     int64(1),
			"parent_id":   tx.ID,
			"cleared":     boolToInt(sp.Cleared),
			"sort_order":  sp.SortOrder,
			"tombstone":   int64(0),
			"description": nilIfEmpty(sp.PayeeID),
			"notes":       nilIfEmpty(sp.Notes),
		}
		if err := c.store.RecordMutation(ctx, "transactions", sp.ID, cols, true); err != nil {
			return err
		}
		persisted = append(persisted, sp)
	}
	tx.Splits = persisted
	return nil
}

func newSplitChild(parent *Transaction, amount int64) *Transaction {
	return &Transaction{
		ID:        uuid.NewString(),
		AccountID: parent.AccountID,
		Date:      parent.Date,
		Amount:    amount,
		PayeeID:   parent.PayeeID,
		Cleared:   parent.Cleared,
		ParentID:  parent.ID,
		IsChild:   true,
	}
}

func (c *Client) applyAction(ctx context.Context, act *RuleAction, tx *Transaction) error {
	switch act.Op {
	case ActionSet:
		return c.applySetAction(ctx, act, tx)
	case ActionAppendNotes:
		var suffix string
		if err := json.Unmarshal(act.Value, &suffix); err != nil || suffix == "" {
			return nil
		}
		if !strings.HasSuffix(tx.Notes, suffix) {
			tx.Notes += suffix
			return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"notes": tx.Notes}, false)
		}
		return nil
	case ActionPrependNotes:
		var prefix string
		if err := json.Unmarshal(act.Value, &prefix); err != nil || prefix == "" {
			return nil
		}
		if !strings.HasPrefix(tx.Notes, prefix) {
			tx.Notes = prefix + tx.Notes
			return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"notes": tx.Notes}, false)
		}
		return nil
	case ActionLinkSchedule:
		var schedID string
		if err := json.Unmarshal(act.Value, &schedID); err != nil {
			return nil
		}
		tx.ScheduleID = schedID
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"schedule": nilIfEmpty(schedID)}, false)
	case ActionDeleteTransaction:
		tx.Tombstone = true
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"tombstone": int64(1)}, false)
	default:
		return nil
	}
}

func (c *Client) applySetAction(ctx context.Context, act *RuleAction, tx *Transaction) error {
	switch act.Field {
	case "category":
		var catID string
		if !isJSONNull(act.Value) {
			_ = json.Unmarshal(act.Value, &catID)
		}
		tx.CategoryID = catID
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"category": nilIfEmpty(catID)}, false)
	case "description":
		var payeeID string
		if !isJSONNull(act.Value) {
			_ = json.Unmarshal(act.Value, &payeeID)
		}
		return c.setTransactionPayee(ctx, tx, payeeID)
	case "notes":
		var notes string
		if !isJSONNull(act.Value) {
			_ = json.Unmarshal(act.Value, &notes)
		}
		tx.Notes = notes
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"notes": nilIfEmpty(notes)}, false)
	case "acct":
		var acctID string
		if err := json.Unmarshal(act.Value, &acctID); err != nil || acctID == "" {
			return nil
		}
		tx.AccountID = acctID
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"acct": acctID}, false)
	case "date":
		var dateStr string
		if err := json.Unmarshal(act.Value, &dateStr); err != nil {
			return nil
		}
		dateInt, err := DateToInt(dateStr)
		if err != nil {
			return nil
		}
		tx.Date = dateStr
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"date": dateInt}, false)
	case "amount":
		var amtFloat float64
		if err := json.Unmarshal(act.Value, &amtFloat); err != nil {
			return nil
		}
		tx.Amount = int64(math.Round(amtFloat))
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"amount": tx.Amount}, false)
	case "cleared":
		var cleared bool
		if err := json.Unmarshal(act.Value, &cleared); err != nil {
			var ci int
			if err2 := json.Unmarshal(act.Value, &ci); err2 != nil {
				return nil
			}
			cleared = ci != 0
		}
		tx.Cleared = cleared
		return c.store.RecordMutation(ctx, "transactions", tx.ID, map[string]any{"cleared": boolToInt(cleared)}, false)
	default:
		return nil
	}
}
