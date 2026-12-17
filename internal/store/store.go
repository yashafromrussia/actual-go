// Package store manages the local Actual Budget SQLite database, metadata.json,
// CRDT message application, and outgoing mutation tracking.
package store

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"

	"github.com/yashafromrussia/actual-go/internal/crdt"
)

const (
	dbFileName       = "db.sqlite"
	metadataFileName = "metadata.json"
)

var jsExecQueryRe = regexp.MustCompile("(?s)db\\.(?:execQuery|runQuery)\\(\\s*(?:`([^`]*)`|'([^']*)')")

// Store wraps the local Actual SQLite database and metadata directory.
type Store struct {
	dir     string
	db      *sql.DB
	clock   *crdt.HULC
	mu      sync.Mutex
	outbox  []*crdt.Message
	schemas map[string]map[string]bool // table -> set of valid column names
}

// ExtractZip extracts an Actual budget zip archive (db.sqlite + metadata.json)
// into dir, guarding against Zip Slip path traversal.
func ExtractZip(zipBytes []byte, dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create data dir: %w", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		return fmt.Errorf("open budget zip: %w", err)
	}

	cleanDir := filepath.Clean(dir) + string(os.PathSeparator)
	for _, f := range zr.File {
		dest := filepath.Join(dir, f.Name) //nolint:gosec // validated against cleanDir prefix below
		if !strings.HasPrefix(filepath.Clean(dest), cleanDir) {
			return fmt.Errorf("zip entry %q escapes target directory", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(dest, 0o700); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return err
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// Open opens an existing Actual budget directory containing db.sqlite and metadata.json.
func Open(ctx context.Context, dir string) (*Store, error) {
	dbPath := filepath.Join(dir, dbFileName)
	if _, err := os.Stat(dbPath); err != nil {
		return nil, fmt.Errorf("budget database not found at %s: %w", dbPath, err)
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("open sqlite db: %w", err)
	}
	db.SetMaxOpenConns(1) // SQLite works best with a single writer connection

	s := &Store{
		dir:     dir,
		db:      db,
		schemas: make(map[string]map[string]bool),
	}
	if err := s.loadSchema(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	clock, err := s.LoadOrInitClock(ctx)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	s.clock = clock
	return s, nil
}

// Close closes the underlying SQLite database connection.
func (s *Store) Close() error {
	if s.db == nil {
		return nil
	}
	return s.db.Close()
}

// DB returns the underlying *sql.DB handle.
func (s *Store) DB() *sql.DB {
	return s.db
}

// Dir returns the local directory containing db.sqlite and metadata.json.
func (s *Store) Dir() string {
	return s.dir
}

// Clock returns the HULC clock associated with this budget.
func (s *Store) Clock() *crdt.HULC {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clock
}

// SetClock updates the in-memory clock and persists it to messages_clock.
func (s *Store) SetClock(ctx context.Context, clock *crdt.HULC) error {
	s.mu.Lock()
	s.clock = clock
	s.mu.Unlock()
	return s.saveClock(ctx, clock)
}

// Metadata reads metadata.json from the budget directory.
func (s *Store) Metadata() (map[string]any, error) {
	return ReadMetadata(s.dir)
}

// ReadMetadata reads metadata.json from dir.
func ReadMetadata(dir string) (map[string]any, error) {
	raw, err := os.ReadFile(filepath.Join(dir, metadataFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]any{}, nil
		}
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("parse metadata.json: %w", err)
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

// UpdateMetadata merges patch into metadata.json and writes it back.
func (s *Store) UpdateMetadata(patch map[string]any) error {
	return UpdateMetadata(s.dir, patch)
}

// UpdateMetadata merges patch into dir/metadata.json.
func UpdateMetadata(dir string, patch map[string]any) error {
	m, err := ReadMetadata(dir)
	if err != nil {
		return err
	}
	for k, v := range patch {
		m[k] = v
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, metadataFileName), raw, 0o600)
}

// loadSchema reflects all tables and columns in db.sqlite so dynamic CRDT upserts
// only touch valid identifiers.
func (s *Store) loadSchema(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table'`)
	if err != nil {
		return fmt.Errorf("list sqlite tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return err
		}
		tables = append(tables, name)
	}
	_ = rows.Close()

	schemas := make(map[string]map[string]bool, len(tables))
	for _, tbl := range tables {
		colRows, err := s.db.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info("%s")`, strings.ReplaceAll(tbl, `"`, `""`)))
		if err != nil {
			return fmt.Errorf("pragma table_info(%s): %w", tbl, err)
		}
		cols := make(map[string]bool)
		for colRows.Next() {
			var (
				cid     int
				name    string
				ctype   string
				notnull int
				dflt    sql.NullString
				pk      int
			)
			if err := colRows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
				_ = colRows.Close()
				return err
			}
			cols[name] = true
		}
		_ = colRows.Close()
		schemas[tbl] = cols
	}
	s.mu.Lock()
	s.schemas = schemas
	s.mu.Unlock()
	return nil
}

// RunMigrations executes any unapplied SQL/JS migrations from the Actual server.
func (s *Store) RunMigrations(ctx context.Context, files []string, fetch func(ctx context.Context, path string) ([]byte, error)) error {
	if !s.hasTable("__migrations__") {
		return nil
	}
	ranAny := false
	for _, file := range files {
		if !strings.HasPrefix(file, "migrations/") {
			continue
		}
		base := strings.TrimPrefix(file, "migrations/")
		idPart, _, _ := strings.Cut(base, "_")
		if idPart == "" {
			continue
		}
		var existing string
		err := s.db.QueryRowContext(ctx, `SELECT id FROM __migrations__ WHERE id = ?`, idPart).Scan(&existing)
		if err == nil {
			continue // already applied
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("check migration %s: %w", idPart, err)
		}

		raw, err := fetch(ctx, file)
		if err != nil {
			return fmt.Errorf("fetch migration %s: %w", file, err)
		}
		sqlScript := string(raw)
		if strings.HasSuffix(file, ".js") {
			sqlScript = extractJSMigrationSQL(sqlScript)
		}
		if strings.TrimSpace(sqlScript) != "" {
			if _, err := s.db.ExecContext(ctx, sqlScript); err != nil {
				return fmt.Errorf("apply migration %s: %w", file, err)
			}
		}
		if _, err := s.db.ExecContext(ctx, `INSERT INTO __migrations__ (id) VALUES (?)`, idPart); err != nil {
			return fmt.Errorf("record migration %s: %w", idPart, err)
		}
		ranAny = true
	}
	if ranAny {
		return s.loadSchema(ctx)
	}
	return nil
}

func extractJSMigrationSQL(jsContent string) string {
	matches := jsExecQueryRe.FindAllStringSubmatch(jsContent, -1)
	var stmts []string
	for _, m := range matches {
		q := m[1]
		if q == "" && len(m) > 2 {
			q = m[2]
		}
		trimmed := strings.TrimSpace(q)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(trimmed), "select") {
			continue
		}
		if strings.Contains(trimmed, "?") {
			continue
		}
		for strings.Contains(trimmed, "${uuidv4()}") {
			trimmed = strings.Replace(trimmed, "${uuidv4()}", uuid.NewString(), 1)
		}
		if !strings.HasSuffix(trimmed, ";") {
			trimmed += ";"
		}
		stmts = append(stmts, trimmed)
	}
	return strings.Join(stmts, "\n")
}

func (s *Store) hasTable(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.schemas[name]
	return ok
}

func (s *Store) hasColumn(table, col string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	cols, ok := s.schemas[table]
	if !ok {
		return false
	}
	return cols[col]
}

// LoadOrInitClock reads the HULC clock from messages_clock, initializing one if absent.
func (s *Store) LoadOrInitClock(ctx context.Context) (*crdt.HULC, error) {
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT clock FROM messages_clock LIMIT 1`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		c := crdt.NewHULC("")
		if err := s.saveClock(ctx, c); err != nil {
			return nil, err
		}
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read messages_clock: %w", err)
	}
	var obj struct {
		Timestamp string `json:"timestamp"`
	}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil, fmt.Errorf("parse messages_clock json: %w", err)
	}
	return crdt.ParseHULC(obj.Timestamp)
}

func (s *Store) saveClock(ctx context.Context, c *crdt.HULC) error {
	var raw string
	obj := map[string]any{"timestamp": c.String(), "merkle": map[string]any{}}
	err := s.db.QueryRowContext(ctx, `SELECT clock FROM messages_clock WHERE id = 1`).Scan(&raw)
	if err == nil {
		var existing map[string]any
		if json.Unmarshal([]byte(raw), &existing) == nil && existing != nil {
			existing["timestamp"] = c.String()
			obj = existing
		}
	}
	encoded, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO messages_clock (id, clock) VALUES (1, ?) ON CONFLICT(id) DO UPDATE SET clock = excluded.clock`,
		string(encoded),
	)
	return err
}

// ApplyMessages applies remote CRDT messages returned by POST /sync/sync to db.sqlite
// and metadata.json (for "prefs" messages).
func (s *Store) ApplyMessages(ctx context.Context, msgs []*crdt.Message) error {
	if len(msgs) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	prefsPatch := map[string]any{}
	var curTable, curRow string
	curCols := map[string]any{}

	flush := func() error {
		if curTable == "" || curRow == "" || len(curCols) == 0 {
			return nil
		}
		if err := upsertRow(ctx, tx, curTable, curRow, curCols); err != nil {
			return err
		}
		curTable, curRow = "", ""
		curCols = map[string]any{}
		return nil
	}

	for _, msg := range msgs {
		val, err := msg.DecodeValue()
		if err != nil {
			return fmt.Errorf("decode CRDT message (%s.%s.%s): %w", msg.Dataset, msg.Row, msg.Column, err)
		}
		if msg.Dataset == "prefs" {
			prefsPatch[msg.Row] = val
			continue
		}
		if !s.hasColumn(msg.Dataset, msg.Column) {
			// Skip unknown tables/columns gracefully for forward compatibility with newer server schemas.
			continue
		}
		if curTable != "" && (curTable != msg.Dataset || curRow != msg.Row) {
			if err := flush(); err != nil {
				return err
			}
		}
		curTable = msg.Dataset
		curRow = msg.Row
		curCols[msg.Column] = val
	}
	if err := flush(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if len(prefsPatch) > 0 {
		if err := s.UpdateMetadata(prefsPatch); err != nil {
			return err
		}
	}
	return nil
}

// RecordMutation writes a row upsert to db.sqlite AND queues corresponding CRDT
// messages in the outbox to be pushed on Commit.
func (s *Store) RecordMutation(ctx context.Context, table, rowID string, cols map[string]any, skipNil bool) error {
	if len(cols) == 0 {
		return nil
	}
	filtered := make(map[string]any, len(cols))
	var msgs []*crdt.Message
	for col, val := range cols {
		if !s.hasColumn(table, col) {
			continue
		}
		if val == nil && skipNil {
			continue
		}
		filtered[col] = val
		encoded, err := crdt.EncodeValue(val)
		if err != nil {
			return fmt.Errorf("encode %s.%s: %w", table, col, err)
		}
		msgs = append(msgs, &crdt.Message{
			Dataset: table,
			Row:     rowID,
			Column:  col,
			Value:   encoded,
		})
	}
	if len(filtered) == 0 {
		return nil
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if err := upsertRow(ctx, tx, table, rowID, filtered); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	s.mu.Lock()
	s.outbox = append(s.outbox, msgs...)
	s.mu.Unlock()
	return nil
}

// PendingMessages returns a snapshot of queued local CRDT messages waiting to be committed.
func (s *Store) PendingMessages() []*crdt.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*crdt.Message, len(s.outbox))
	copy(out, s.outbox)
	return out
}

// ClearPendingMessages empties the outbox after a successful Commit.
func (s *Store) ClearPendingMessages() {
	s.mu.Lock()
	s.outbox = nil
	s.mu.Unlock()
}

func upsertRow(ctx context.Context, tx *sql.Tx, table, rowID string, cols map[string]any) error {
	colNames := make([]string, 0, len(cols)+1)
	placeholders := make([]string, 0, len(cols)+1)
	updates := make([]string, 0, len(cols))
	args := make([]any, 0, len(cols)+1)

	colNames = append(colNames, `"id"`)
	placeholders = append(placeholders, "?")
	args = append(args, rowID)

	for col, val := range cols {
		quoted := `"` + strings.ReplaceAll(col, `"`, `""`) + `"`
		colNames = append(colNames, quoted)
		placeholders = append(placeholders, "?")
		updates = append(updates, fmt.Sprintf("%s = excluded.%s", quoted, quoted))
		args = append(args, val)
	}

	quotedTable := `"` + strings.ReplaceAll(table, `"`, `""`) + `"`
	query := fmt.Sprintf(
		`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT("id") DO UPDATE SET %s`,
		quotedTable,
		strings.Join(colNames, ", "),
		strings.Join(placeholders, ", "),
		strings.Join(updates, ", "),
	)
	_, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("upsert %s[%s]: %w", table, rowID, err)
	}
	return nil
}
