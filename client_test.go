package actual_test

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/yashafromrussia/actual-go"
	"github.com/yashafromrussia/actual-go/internal/crdt"
	"github.com/yashafromrussia/actual-go/internal/crypto"
)

const (
	testServerPassword = "server-password"
	testEncPassword    = "e2e-budget-password"
	testSalt           = "c29tZS1yYW5kb20tc2FsdC1iYXNlNjQ="
	testFileID         = "file-uuid-1"
	testGroupID        = "group-sync-id-1"
	testKeyID          = "key-uuid-1"
	testAccountID      = "11111111-1111-4111-8111-111111111111"
	testCategoryID     = "22222222-2222-4222-8222-222222222222"
	testCoffeePayeeID  = "33333333-3333-4333-8333-333333333333"
)

type mockActualServer struct {
	server        *httptest.Server
	masterKey     []byte
	encryptedZip  []byte
	encryptMeta   crypto.EncryptMeta
	mu            sync.Mutex
	pushedEnvs    []crdt.MessageEnvelope
	initialRemote []crdt.MessageEnvelope
}

func newMockActualServer(t *testing.T) *mockActualServer {
	t.Helper()

	masterKey, err := crypto.DeriveKey(testEncPassword, testSalt)
	if err != nil {
		t.Fatalf("DeriveKey: %v", err)
	}

	zipBytes := buildTestBudgetZip(t)
	encPayload, err := crypto.Encrypt(testKeyID, masterKey, zipBytes)
	if err != nil {
		t.Fatalf("Encrypt zip: %v", err)
	}
	encZip, err := base64.StdEncoding.DecodeString(encPayload.Value)
	if err != nil {
		t.Fatalf("decode encrypted zip: %v", err)
	}

	// Prepare one remote CRDT message waiting to be pulled on initial Sync().
	clock := crdt.NewHULC("SERVER0000000001")
	ts, _ := clock.Next()
	val, _ := crdt.EncodeValue("Everyday Spending")
	env, err := crdt.WrapMessage(&crdt.Message{
		Dataset: "accounts",
		Row:     testAccountID,
		Column:  "name",
		Value:   val,
	}, ts, masterKey)
	if err != nil {
		t.Fatalf("WrapMessage: %v", err)
	}

	m := &mockActualServer{
		masterKey:     masterKey,
		encryptedZip:  encZip,
		encryptMeta:   encPayload.Meta,
		initialRemote: []crdt.MessageEnvelope{env},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/account/login", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Password string `json:"password"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.Password != testServerPassword {
			http.Error(w, `{"status":"error","reason":"invalid-password"}`, http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data":   map[string]any{"token": "tok-valid"},
		})
	})
	mux.HandleFunc("/account/validate", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-ACTUAL-TOKEN") != "tok-valid" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data":   map[string]any{"validated": true},
		})
	})
	mux.HandleFunc("/sync/list-user-files", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data": []map[string]any{
				{
					"fileId":       testFileID,
					"groupId":      testGroupID,
					"name":         "Personal Budget",
					"deleted":      0,
					"encryptKeyId": testKeyID,
				},
			},
		})
	})
	mux.HandleFunc("/sync/user-get-key", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data": map[string]any{
				"id":   testKeyID,
				"salt": testSalt,
				"test": "",
			},
		})
	})
	mux.HandleFunc("/sync/get-user-file-info", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"status": "ok",
			"data": map[string]any{
				"fileId":      testFileID,
				"groupId":     testGroupID,
				"name":        "Personal Budget",
				"deleted":     0,
				"encryptMeta": m.encryptMeta,
			},
		})
	})
	mux.HandleFunc("/sync/download-user-file", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(m.encryptedZip)
	})
	mux.HandleFunc("/data-file-index.txt", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("default-db.sqlite\n"))
	})
	mux.HandleFunc("/sync/sync", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		req, err := crdt.UnmarshalSyncRequest(raw)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()

		resp := &crdt.SyncResponse{Merkle: "{}"}
		if len(req.Messages) > 0 {
			m.pushedEnvs = append(m.pushedEnvs, req.Messages...)
		} else if len(m.initialRemote) > 0 {
			resp.Messages = m.initialRemote
			m.initialRemote = nil
		}
		w.Header().Set("Content-Type", "application/actual-sync")
		_, _ = w.Write(resp.Marshal())
	})

	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

func buildTestBudgetZip(t *testing.T) []byte {
	t.Helper()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db.sqlite")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	schema := `
		CREATE TABLE __migrations__ (id TEXT PRIMARY KEY);
		CREATE TABLE messages_clock (id INTEGER PRIMARY KEY, clock TEXT);
		CREATE TABLE accounts (
			id TEXT PRIMARY KEY, name TEXT, offbudget INTEGER DEFAULT 0,
			closed INTEGER DEFAULT 0, sort_order REAL DEFAULT 0, tombstone INTEGER DEFAULT 0
		);
		CREATE TABLE category_groups (
			id TEXT PRIMARY KEY, name TEXT, is_income INTEGER DEFAULT 0,
			hidden INTEGER DEFAULT 0, sort_order REAL DEFAULT 0, tombstone INTEGER DEFAULT 0
		);
		CREATE TABLE categories (
			id TEXT PRIMARY KEY, name TEXT, cat_group TEXT, is_income INTEGER DEFAULT 0,
			hidden INTEGER DEFAULT 0, sort_order REAL DEFAULT 0, tombstone INTEGER DEFAULT 0
		);
		CREATE TABLE payees (
			id TEXT PRIMARY KEY, name TEXT, category TEXT, transfer_acct TEXT, tombstone INTEGER DEFAULT 0
		);
		CREATE TABLE payee_mapping (
			id TEXT PRIMARY KEY, targetId TEXT
		);
		CREATE TABLE rules (
			id TEXT PRIMARY KEY, stage TEXT, conditions_op TEXT DEFAULT 'and',
			conditions TEXT, actions TEXT, tombstone INTEGER DEFAULT 0
		);
		CREATE TABLE transactions (
			id TEXT PRIMARY KEY, isParent INTEGER DEFAULT 0, isChild INTEGER DEFAULT 0,
			acct TEXT, category TEXT, amount INTEGER, description TEXT, notes TEXT,
			date INTEGER, financial_id TEXT, imported_description TEXT,
			starting_balance_flag INTEGER DEFAULT 0, transferred_id TEXT,
			sort_order REAL DEFAULT 0, tombstone INTEGER DEFAULT 0,
			cleared INTEGER DEFAULT 1, pending INTEGER DEFAULT 0,
			parent_id TEXT, schedule TEXT, reconciled INTEGER DEFAULT 0
		);
	`
	if _, err := db.Exec(schema); err != nil {
		t.Fatalf("init schema: %v", err)
	}

	// Seed an account, category, payee, and two rules (pre + default stage).
	_, err = db.Exec(`
		INSERT INTO messages_clock (id, clock) VALUES (1, '{"timestamp":"2026-01-01T00:00:00.000Z-0000-INIT000000000001","merkle":{}}');
		INSERT INTO accounts (id, name, offbudget, closed) VALUES (?, 'Old Name', 0, 0);
		INSERT INTO categories (id, name) VALUES (?, 'Coffee');
		INSERT INTO payees (id, name) VALUES (?, 'Local Cafe');
		INSERT INTO payee_mapping (id, targetId) VALUES (?, ?);
	`, testAccountID, testCategoryID, testCoffeePayeeID, testCoffeePayeeID, testCoffeePayeeID)
	if err != nil {
		t.Fatalf("seed rows: %v", err)
	}

	// Pre-stage rule: if imported_description contains "cafe", set payee to Local Cafe.
	preConds := `[{"field":"imported_description","op":"contains","value":"cafe","type":"imported_payee"}]`
	preActs := `[{"field":"description","op":"set","value":"` + testCoffeePayeeID + `","type":"id"}]`

	// Default-stage rule: if payee is Local Cafe AND amount outflow <= 2000 cents, set category to Coffee and append note.
	defConds := `[{"field":"description","op":"is","value":"` + testCoffeePayeeID + `","type":"id"},{"field":"amount","op":"lte","value":2000,"type":"number","options":{"outflow":true}}]`
	defActs := `[{"field":"category","op":"set","value":"` + testCategoryID + `","type":"id"},{"op":"append-notes","value":" #coffee","type":"string"}]`

	_, err = db.Exec(`
		INSERT INTO rules (id, stage, conditions_op, conditions, actions) VALUES
			('rule-pre', 'pre', 'and', ?, ?),
			('rule-def', NULL, 'and', ?, ?);
	`, preConds, preActs, defConds, defActs)
	if err != nil {
		t.Fatalf("seed rules: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close sqlite: %v", err)
	}

	dbBytes, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read db.sqlite: %v", err)
	}

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	f1, _ := zw.Create("db.sqlite")
	_, _ = f1.Write(dbBytes)
	f2, _ := zw.Create("metadata.json")
	_, _ = f2.Write([]byte(`{"budgetName":"Personal Budget","groupId":"` + testGroupID + `"}`))
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestEndToEndEncryptedSyncRulesAndCommit(t *testing.T) {
	ctx := context.Background()
	mock := newMockActualServer(t)

	client := actual.New(
		mock.server.URL,
		actual.WithPassword(testServerPassword),
		actual.WithEncryptionPassword(testEncPassword),
	)
	defer client.Close()

	if err := client.Open(ctx, testGroupID); err != nil {
		t.Fatalf("Open failed: %v", err)
	}

	// Verify initial Sync() applied the encrypted remote CRDT message renaming the account.
	acct, err := client.Account(ctx, "Everyday Spending")
	if err != nil {
		t.Fatalf("expected account renamed by initial sync: %v", err)
	}
	if acct.ID != testAccountID {
		t.Fatalf("got account ID %q, want %q", acct.ID, testAccountID)
	}

	// Verify CreateAccount creates an account + transfer payee cleanly.
	createdAcct, err := client.CreateAccount(ctx, "First Aid", false)
	if err != nil {
		t.Fatalf("CreateAccount failed: %v", err)
	}
	foundAcct, err := client.Account(ctx, "First Aid")
	if err != nil || foundAcct.ID != createdAcct.ID {
		t.Fatalf("expected created account to be queryable: %v (%+v)", err, foundAcct)
	}

	// Import a transaction that should trigger both pre-stage and default-stage rules.
	res, err := client.ImportTransactions(ctx, "Everyday Spending", []actual.TransactionInput{
		{
			Date:          "2026-12-18",
			Amount:        -550,
			ImportedPayee: "MELBOURNE CAFE PTY LTD",
			Notes:         "Flat white",
			ImportedID:    "up-tx-001",
			Cleared:       false,
		},
	}, actual.DefaultImportOptions())
	if err != nil {
		t.Fatalf("ImportTransactions failed: %v", err)
	}
	if len(res.Added) != 1 {
		t.Fatalf("expected 1 added transaction, got %d", len(res.Added))
	}

	tx := res.Added[0]
	if tx.PayeeID != testCoffeePayeeID {
		t.Errorf("pre-stage rule did not set payee: got %q, want %q", tx.PayeeID, testCoffeePayeeID)
	}
	if tx.CategoryID != testCategoryID {
		t.Errorf("default-stage rule did not set category: got %q, want %q", tx.CategoryID, testCategoryID)
	}
	if tx.Notes != "Flat white #coffee" {
		t.Errorf("default-stage rule did not append notes: got %q, want %q", tx.Notes, "Flat white #coffee")
	}

	// Re-importing the same ImportedID with Cleared=true should update (not duplicate).
	res2, err := client.ImportTransactions(ctx, "Everyday Spending", []actual.TransactionInput{
		{
			Date:          "2026-12-18",
			Amount:        -550,
			ImportedPayee: "MELBOURNE CAFE PTY LTD",
			Notes:         "Flat white #coffee",
			ImportedID:    "up-tx-001",
			Cleared:       true,
		},
	}, actual.DefaultImportOptions())
	if err != nil {
		t.Fatalf("2nd ImportTransactions failed: %v", err)
	}
	if len(res2.Added) != 0 || len(res2.Updated) != 1 {
		t.Fatalf("expected 0 added and 1 updated, got %s", res2.String())
	}

	// Re-importing again with identical fields should skip.
	res3, err := client.ImportTransactions(ctx, "Everyday Spending", []actual.TransactionInput{
		{
			Date:          "2026-12-18",
			Amount:        -550,
			ImportedPayee: "MELBOURNE CAFE PTY LTD",
			Notes:         "Flat white #coffee",
			ImportedID:    "up-tx-001",
			Cleared:       true,
		},
	}, actual.DefaultImportOptions())
	if err != nil {
		t.Fatalf("3rd ImportTransactions failed: %v", err)
	}
	if res3.Skipped != 1 {
		t.Fatalf("expected 1 skipped, got %s", res3.String())
	}

	// Commit should encrypt and push CRDT envelopes to /sync/sync.
	if err := client.Commit(ctx); err != nil {
		t.Fatalf("Commit failed: %v", err)
	}

	mock.mu.Lock()
	pushed := append([]crdt.MessageEnvelope(nil), mock.pushedEnvs...)
	mock.mu.Unlock()
	if len(pushed) == 0 {
		t.Fatal("expected encrypted CRDT messages pushed to server")
	}
	for i, env := range pushed {
		if !env.IsEncrypted {
			t.Fatalf("pushed message %d was not encrypted", i)
		}
		if _, err := env.Decode(mock.masterKey); err != nil {
			t.Fatalf("server could not decrypt pushed message %d: %v", i, err)
		}
	}
}

func TestEncryptionPasswordErrors(t *testing.T) {
	ctx := context.Background()
	mock := newMockActualServer(t)

	// Missing encryption password
	c1 := actual.New(mock.server.URL, actual.WithPassword(testServerPassword))
	defer c1.Close()
	if err := c1.Open(ctx, testGroupID); !errors.Is(err, actual.ErrEncryptionPasswordRequired) {
		t.Fatalf("expected ErrEncryptionPasswordRequired, got %v", err)
	}

	// Wrong encryption password
	c2 := actual.New(
		mock.server.URL,
		actual.WithPassword(testServerPassword),
		actual.WithEncryptionPassword("wrong-password"),
	)
	defer c2.Close()
	if err := c2.Open(ctx, testGroupID); !errors.Is(err, actual.ErrDecryptionFailed) {
		t.Fatalf("expected ErrDecryptionFailed, got %v", err)
	}
}
