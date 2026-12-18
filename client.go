// Package actual provides a native Go client for self-hosted Actual Budget servers,
// supporting CRDT synchronization, end-to-end encryption (AES-256-GCM / PBKDF2-SHA512),
// local SQLite persistence (pure Go, no CGO), transaction importing with deduplication,
// and Actual's rules engine.
package actual

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"

	"github.com/yashafromrussia/actual-go/internal/api"
	"github.com/yashafromrussia/actual-go/internal/crdt"
	"github.com/yashafromrussia/actual-go/internal/crypto"
	"github.com/yashafromrussia/actual-go/internal/store"
)

// Client is a high-level client for interacting with an Actual Budget server and budget file.
type Client struct {
	cfg        config
	api        *api.Client
	logger     *slog.Logger
	file       *api.RemoteFile
	masterKey  []byte
	store      *store.Store
	tempDir    string
	isLoggedIn bool
}

// New creates a new Actual Budget Client targeting serverURL.
// Call Open(ctx, budgetIdentifier) to authenticate, download/sync a budget, and begin querying or mutating data.
func New(serverURL string, opts ...Option) *Client {
	cfg := config{}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	logger := cfg.logger
	if logger == nil {
		logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	apiClient := api.NewClient(serverURL, cfg.httpClient, cfg.extraHeaders)
	if cfg.token != "" {
		apiClient.SetToken(cfg.token)
	}
	return &Client{
		cfg:    cfg,
		api:    apiClient,
		logger: logger,
	}
}

// ensureAuth logs in with password if no token is set yet, then validates the session.
func (c *Client) ensureAuth(ctx context.Context) error {
	if c.isLoggedIn {
		return nil
	}
	if c.api.Token() == "" {
		if c.cfg.password == "" {
			return fmt.Errorf("%w: either WithPassword or WithToken must be provided", ErrUnauthorized)
		}
		if _, err := c.api.Login(ctx, c.cfg.password); err != nil {
			return err
		}
	}
	if _, err := c.api.Validate(ctx); err != nil {
		return err
	}
	c.isLoggedIn = true
	return nil
}

// ServerInfo returns build and version metadata from the Actual server.
func (c *Client) ServerInfo(ctx context.Context) (*ServerInfo, error) {
	info, err := c.api.Info(ctx)
	if err != nil {
		return nil, err
	}
	return &ServerInfo{
		Name:        info.Build.Name,
		Description: info.Build.Description,
		Version:     info.Build.Version,
	}, nil
}

// ListBudgets returns all non-deleted budget files available on the Actual server.
func (c *Client) ListBudgets(ctx context.Context) ([]BudgetFile, error) {
	if err := c.ensureAuth(ctx); err != nil {
		return nil, err
	}
	files, err := c.api.ListUserFiles(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]BudgetFile, 0, len(files))
	for _, f := range files {
		if f.Deleted != 0 {
			continue
		}
		out = append(out, BudgetFile{
			FileID:       f.FileID,
			GroupID:      f.GroupID,
			Name:         f.Name,
			Encrypted:    f.EncryptKeyID != "",
			EncryptKeyID: f.EncryptKeyID,
		})
	}
	return out, nil
}

// Open authenticates with the Actual server, locates the budget by Sync ID (GroupID),
// FileID, or unique Name, decrypts it if E2E encryption is enabled, runs any pending
// migrations, and syncs the latest CRDT messages from the server.
func (c *Client) Open(ctx context.Context, budgetIdentifier string) error {
	if err := c.ensureAuth(ctx); err != nil {
		return err
	}

	files, err := c.api.ListUserFiles(ctx)
	if err != nil {
		return fmt.Errorf("list user files: %w", err)
	}
	var matched []*api.RemoteFile
	for i := range files {
		f := &files[i]
		if f.Deleted != 0 {
			continue
		}
		if f.FileID == budgetIdentifier || f.GroupID == budgetIdentifier || f.Name == budgetIdentifier {
			matched = append(matched, f)
		}
	}
	if len(matched) == 0 {
		return fmt.Errorf("%w: %q", ErrBudgetNotFound, budgetIdentifier)
	}
	if len(matched) > 1 {
		return fmt.Errorf("%w: %q", ErrAmbiguousBudget, budgetIdentifier)
	}
	c.file = matched[0]

	// Resolve E2E encryption key if budget is encrypted.
	if c.file.EncryptKeyID != "" {
		if c.cfg.encryptionPassword == "" {
			return ErrEncryptionPasswordRequired
		}
		keyInfo, err := c.api.UserGetKey(ctx, c.file.FileID)
		if err != nil {
			return fmt.Errorf("fetch encryption key metadata: %w", err)
		}
		if keyInfo.Salt == "" {
			return fmt.Errorf("%w: server returned empty encryption salt", ErrDecryptionFailed)
		}
		masterKey, err := crypto.DeriveKey(c.cfg.encryptionPassword, keyInfo.Salt)
		if err != nil {
			return fmt.Errorf("derive master key: %w", err)
		}
		c.masterKey = masterKey
	}

	// Determine local data directory.
	dataDir := c.cfg.dataDir
	if dataDir == "" {
		tmp, err := os.MkdirTemp("", "actual-go-*")
		if err != nil {
			return fmt.Errorf("create temp dir: %w", err)
		}
		c.tempDir = tmp
		dataDir = tmp
	}

	// Reuse existing cached budget if groupId matches; otherwise download fresh zip.
	needDownload := true
	dbPath := filepath.Join(dataDir, "db.sqlite")
	metaPath := filepath.Join(dataDir, "metadata.json")
	if _, err1 := os.Stat(dbPath); err1 == nil {
		if _, err2 := os.Stat(metaPath); err2 == nil {
			meta, err := store.ReadMetadata(dataDir)
			if err == nil && meta["groupId"] == c.file.GroupID {
				needDownload = false
			} else {
				c.logger.Info("remote budget groupId changed, re-downloading", "fileId", c.file.FileID)
				_ = os.Remove(dbPath)
				_ = os.Remove(metaPath)
			}
		}
	}

	if needDownload {
		raw, err := c.api.DownloadUserFile(ctx, c.file.FileID)
		if err != nil {
			return fmt.Errorf("download budget file: %w", err)
		}
		if c.file.EncryptKeyID != "" {
			fileInfo, err := c.api.GetUserFileInfo(ctx, c.file.FileID)
			if err != nil {
				return fmt.Errorf("get user file info: %w", err)
			}
			if fileInfo.EncryptMeta == nil {
				return fmt.Errorf("%w: missing encryptMeta on remote file", ErrDecryptionFailed)
			}
			raw, err = crypto.DecryptWithMeta(c.masterKey, raw, *fileInfo.EncryptMeta)
			if err != nil {
				return fmt.Errorf("decrypt budget file: %w", err)
			}
		}
		if err := store.ExtractZip(raw, dataDir); err != nil {
			return fmt.Errorf("extract budget zip: %w", err)
		}
		if err := store.UpdateMetadata(dataDir, map[string]any{"groupId": c.file.GroupID}); err != nil {
			return fmt.Errorf("update metadata.json: %w", err)
		}
	}

	st, err := store.Open(ctx, dataDir)
	if err != nil {
		return err
	}
	c.store = st

	// Run any unapplied server migrations.
	if !c.cfg.skipMigrations {
		if index, err := c.api.DataFileIndex(ctx); err == nil && len(index) > 1 {
			if err := c.store.RunMigrations(ctx, index[1:], c.api.DataFile); err != nil {
				c.logger.Warn("failed to run migrations", "error", err)
			}
		}
	}

	// Pull all pending CRDT sync messages since the budget's stored clock.
	if _, err := c.Sync(ctx); err != nil {
		return fmt.Errorf("initial sync: %w", err)
	}
	return nil
}

// Close closes the local SQLite database and removes the temporary directory if one was created.
func (c *Client) Close() error {
	var firstErr error
	if c.store != nil {
		if err := c.store.Close(); err != nil {
			firstErr = err
		}
		c.store = nil
	}
	if c.tempDir != "" {
		if err := os.RemoveAll(c.tempDir); err != nil && firstErr == nil {
			firstErr = err
		}
		c.tempDir = ""
	}
	return firstErr
}

// Sync pulls new CRDT messages from the Actual server since the local HULC clock
// and applies them to the local SQLite database. Returns the number of applied messages.
func (c *Client) Sync(ctx context.Context) (int, error) {
	if c.store == nil || c.file == nil {
		return 0, ErrNotOpen
	}
	clock := c.store.Clock()
	req := &crdt.SyncRequest{
		FileID:  c.file.FileID,
		GroupID: c.file.GroupID,
		KeyID:   c.file.EncryptKeyID,
		Since:   clock.String(),
	}
	resp, err := c.api.Sync(ctx, req)
	if err != nil {
		return 0, err
	}
	if len(resp.Messages) == 0 {
		return 0, nil
	}

	decoded := make([]*crdt.Message, 0, len(resp.Messages))
	for i := range resp.Messages {
		msg, err := resp.Messages[i].Decode(c.masterKey)
		if err != nil {
			return 0, fmt.Errorf("decode sync message %d: %w", i, err)
		}
		decoded = append(decoded, msg)
	}
	if err := c.store.ApplyMessages(ctx, decoded); err != nil {
		return 0, err
	}

	lastTS := resp.Messages[len(resp.Messages)-1].Timestamp
	if lastTS != "" {
		if nextClock, err := crdt.ParseHULC(lastTS); err == nil {
			if err := c.store.SetClock(ctx, nextClock); err != nil {
				return len(decoded), fmt.Errorf("persist updated clock: %w", err)
			}
		}
	}
	return len(decoded), nil
}

// Commit pushes all pending local CRDT mutations to the Actual server.
// Only after Commit succeeds will changes become visible in Actual's web/desktop clients.
func (c *Client) Commit(ctx context.Context) error {
	if c.store == nil || c.file == nil {
		return ErrNotOpen
	}
	pending := c.store.PendingMessages()
	if len(pending) == 0 {
		return nil
	}
	if c.file.GroupID == "" {
		return errors.New("cannot commit: budget file has no groupId")
	}

	clock := c.store.Clock()
	req := &crdt.SyncRequest{
		FileID:  c.file.FileID,
		GroupID: c.file.GroupID,
		KeyID:   c.file.EncryptKeyID,
		Since:   crdt.NullTimestamp(clock.ClientID()),
	}
	for _, msg := range pending {
		ts, err := clock.Next()
		if err != nil {
			return err
		}
		env, err := crdt.WrapMessage(msg, ts, c.masterKey)
		if err != nil {
			return err
		}
		req.Messages = append(req.Messages, env)
	}

	if _, err := c.api.Sync(ctx, req); err != nil {
		return fmt.Errorf("push CRDT sync messages: %w", err)
	}
	c.store.ClearPendingMessages()
	return c.store.SetClock(ctx, clock)
}

// Accounts returns all non-deleted accounts in the open budget.
func (c *Client) Accounts(ctx context.Context) ([]Account, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	rows, err := c.store.DB().QueryContext(ctx, `
		SELECT id, COALESCE(name, ''), COALESCE(offbudget, 0), COALESCE(closed, 0), COALESCE(sort_order, 0)
		FROM accounts
		WHERE COALESCE(tombstone, 0) = 0
		ORDER BY COALESCE(sort_order, 0), name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Account
	for rows.Next() {
		var a Account
		var offbudget, closed int
		if err := rows.Scan(&a.ID, &a.Name, &offbudget, &closed, &a.SortOrder); err != nil {
			return nil, err
		}
		a.OffBudget = offbudget != 0
		a.Closed = closed != 0
		out = append(out, a)
	}
	return out, rows.Err()
}

// Account looks up a non-deleted account by UUID or exact name.
func (c *Client) Account(ctx context.Context, idOrName string) (*Account, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	var a Account
	var offbudget, closed int
	var query string
	if _, err := uuid.Parse(idOrName); err == nil {
		query = `SELECT id, COALESCE(name, ''), COALESCE(offbudget, 0), COALESCE(closed, 0), COALESCE(sort_order, 0) FROM accounts WHERE id = ? AND COALESCE(tombstone, 0) = 0`
	} else {
		query = `SELECT id, COALESCE(name, ''), COALESCE(offbudget, 0), COALESCE(closed, 0), COALESCE(sort_order, 0) FROM accounts WHERE name = ? AND COALESCE(tombstone, 0) = 0`
	}
	err := c.store.DB().QueryRowContext(ctx, query, idOrName).Scan(&a.ID, &a.Name, &offbudget, &closed, &a.SortOrder)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w: %q", ErrAccountNotFound, idOrName)
	}
	if err != nil {
		return nil, err
	}
	a.OffBudget = offbudget != 0
	a.Closed = closed != 0
	return &a, nil
}

// CreateAccount creates a new account in the open budget along with its companion
// transfer payee and payee_mapping rows. Call Commit(ctx) to push to the server.
func (c *Client) CreateAccount(ctx context.Context, name string, offBudget bool) (*Account, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errors.New("account name must not be empty")
	}

	acctID := uuid.NewString()
	if err := c.store.RecordMutation(ctx, "accounts", acctID, map[string]any{
		"name":      name,
		"offbudget": boolToInt(offBudget),
		"closed":    int64(0),
		"tombstone": int64(0),
	}, true); err != nil {
		return nil, err
	}

	// Create companion transfer payee and payee_mapping, matching Actual's schema.
	transferPayeeID := uuid.NewString()
	if err := c.store.RecordMutation(ctx, "payees", transferPayeeID, map[string]any{
		"transfer_acct": acctID,
		"tombstone":     int64(0),
	}, true); err != nil {
		return nil, err
	}
	if err := c.store.RecordMutation(ctx, "payee_mapping", transferPayeeID, map[string]any{
		"targetId": transferPayeeID,
	}, true); err != nil {
		return nil, err
	}

	return &Account{
		ID:        acctID,
		Name:      name,
		OffBudget: offBudget,
	}, nil
}

// CategoryGroups returns all non-deleted category groups in the open budget.
func (c *Client) CategoryGroups(ctx context.Context) ([]CategoryGroup, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	rows, err := c.store.DB().QueryContext(ctx, `
		SELECT id, COALESCE(name, ''), COALESCE(is_income, 0), COALESCE(hidden, 0), COALESCE(sort_order, 0)
		FROM category_groups
		WHERE COALESCE(tombstone, 0) = 0
		ORDER BY COALESCE(sort_order, 0), name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []CategoryGroup
	for rows.Next() {
		var g CategoryGroup
		var isIncome, hidden int
		if err := rows.Scan(&g.ID, &g.Name, &isIncome, &hidden, &g.SortOrder); err != nil {
			return nil, err
		}
		g.IsIncome = isIncome != 0
		g.Hidden = hidden != 0
		out = append(out, g)
	}
	return out, rows.Err()
}

// Categories returns all non-deleted categories in the open budget.
func (c *Client) Categories(ctx context.Context) ([]Category, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	rows, err := c.store.DB().QueryContext(ctx, `
		SELECT id, COALESCE(name, ''), COALESCE(cat_group, ''), COALESCE(is_income, 0), COALESCE(hidden, 0), COALESCE(sort_order, 0)
		FROM categories
		WHERE COALESCE(tombstone, 0) = 0
		ORDER BY COALESCE(sort_order, 0), name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Category
	for rows.Next() {
		var cat Category
		var isIncome, hidden int
		if err := rows.Scan(&cat.ID, &cat.Name, &cat.GroupID, &isIncome, &hidden, &cat.SortOrder); err != nil {
			return nil, err
		}
		cat.IsIncome = isIncome != 0
		cat.Hidden = hidden != 0
		out = append(out, cat)
	}
	return out, rows.Err()
}

// Payees returns all non-deleted payees in the open budget.
func (c *Client) Payees(ctx context.Context) ([]Payee, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	rows, err := c.store.DB().QueryContext(ctx, `
		SELECT id, COALESCE(name, ''), COALESCE(category, ''), COALESCE(transfer_acct, '')
		FROM payees
		WHERE COALESCE(tombstone, 0) = 0
		ORDER BY name
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Payee
	for rows.Next() {
		var p Payee
		if err := rows.Scan(&p.ID, &p.Name, &p.CategoryID, &p.TransferAcct); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Payee looks up a non-deleted payee by UUID or case-insensitive name.
func (c *Client) Payee(ctx context.Context, idOrName string) (*Payee, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	var p Payee
	var query string
	if _, err := uuid.Parse(idOrName); err == nil {
		query = `SELECT id, COALESCE(name, ''), COALESCE(category, ''), COALESCE(transfer_acct, '') FROM payees WHERE id = ? AND COALESCE(tombstone, 0) = 0`
	} else {
		query = `SELECT id, COALESCE(name, ''), COALESCE(category, ''), COALESCE(transfer_acct, '') FROM payees WHERE LOWER(name) = LOWER(?) AND COALESCE(tombstone, 0) = 0`
	}
	err := c.store.DB().QueryRowContext(ctx, query, idOrName).Scan(&p.ID, &p.Name, &p.CategoryID, &p.TransferAcct)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// GetOrCreatePayee finds an existing payee by name or creates one (along with its payee_mapping entry).
func (c *Client) GetOrCreatePayee(ctx context.Context, name string) (*Payee, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, nil
	}
	existing, err := c.Payee(ctx, name)
	if err != nil {
		return nil, err
	}
	if existing != nil {
		return existing, nil
	}

	id := uuid.NewString()
	if err := c.store.RecordMutation(ctx, "payees", id, map[string]any{
		"name":      name,
		"tombstone": int64(0),
	}, true); err != nil {
		return nil, err
	}
	if err := c.store.RecordMutation(ctx, "payee_mapping", id, map[string]any{
		"targetId": id,
	}, true); err != nil {
		return nil, err
	}
	return &Payee{ID: id, Name: name}, nil
}

// Transactions returns transactions matching the optional filter, ordered by date descending.
func (c *Client) Transactions(ctx context.Context, filter *TransactionFilter) ([]*Transaction, error) {
	if c.store == nil {
		return nil, ErrNotOpen
	}
	where := []string{"date IS NOT NULL", "acct IS NOT NULL"}
	var args []any

	if filter == nil || !filter.IncludeDeleted {
		where = append(where, "COALESCE(tombstone, 0) = 0")
	}
	if filter == nil || !filter.IncludeParents {
		where = append(where, "COALESCE(isParent, 0) = 0")
	}
	if filter != nil {
		if filter.AccountID != "" {
			acct, err := c.Account(ctx, filter.AccountID)
			if err != nil {
				return nil, err
			}
			where = append(where, "acct = ?")
			args = append(args, acct.ID)
		}
		if filter.CategoryID != "" {
			where = append(where, "category = ?")
			args = append(args, filter.CategoryID)
		}
		if filter.StartDate != "" {
			d, err := DateToInt(filter.StartDate)
			if err != nil {
				return nil, err
			}
			where = append(where, "date >= ?")
			args = append(args, d)
		}
		if filter.EndDate != "" {
			d, err := DateToInt(filter.EndDate)
			if err != nil {
				return nil, err
			}
			where = append(where, "date < ?")
			args = append(args, d)
		}
	}

	query := fmt.Sprintf(`
		SELECT id, acct, date, COALESCE(amount, 0),
		       COALESCE(description, ''), COALESCE(imported_description, ''),
		       COALESCE(category, ''), COALESCE(notes, ''), COALESCE(financial_id, ''),
		       COALESCE(cleared, 0), COALESCE(reconciled, 0), COALESCE(pending, 0),
		       COALESCE(transferred_id, ''), COALESCE(schedule, ''), COALESCE(parent_id, ''),
		       COALESCE(isParent, 0), COALESCE(isChild, 0), COALESCE(starting_balance_flag, 0),
		       COALESCE(sort_order, 0), COALESCE(tombstone, 0)
		FROM transactions
		WHERE %s
		ORDER BY date DESC, COALESCE(starting_balance_flag, 0), COALESCE(sort_order, 0) DESC, id
	`, strings.Join(where, " AND "))

	rows, err := c.store.DB().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []*Transaction
	for rows.Next() {
		tx, err := scanTransaction(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tx)
	}
	return out, rows.Err()
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTransaction(s rowScanner) (*Transaction, error) {
	var (
		t                                                 Transaction
		dateInt                                           int64
		cleared, reconciled, pending                      int
		isParent, isChild, startingBalanceFlag, tombstone int
	)
	if err := s.Scan(
		&t.ID, &t.AccountID, &dateInt, &t.Amount,
		&t.PayeeID, &t.ImportedPayee,
		&t.CategoryID, &t.Notes, &t.ImportedID,
		&cleared, &reconciled, &pending,
		&t.TransferredID, &t.ScheduleID, &t.ParentID,
		&isParent, &isChild, &startingBalanceFlag,
		&t.SortOrder, &tombstone,
	); err != nil {
		return nil, err
	}
	t.Date = IntToDate(dateInt)
	t.Cleared = cleared != 0
	t.Reconciled = reconciled != 0
	t.Pending = pending != 0
	t.IsParent = isParent != 0
	t.IsChild = isChild != 0
	t.StartingBalanceFlag = startingBalanceFlag != 0
	t.Tombstone = tombstone != 0
	return &t, nil
}
