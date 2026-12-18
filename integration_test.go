//go:build integration

package actual_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/yashafromrussia/actual-go"
	"github.com/yashafromrussia/actual-go/internal/api"
	"github.com/yashafromrussia/actual-go/internal/crdt"
	"github.com/yashafromrussia/actual-go/internal/crypto"
	"github.com/yashafromrussia/actual-go/internal/store"
)

func TestIntegrationRealActualServerE2EEAndRules(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	serverURL := os.Getenv("ACTUAL_TEST_SERVER_URL")
	if serverURL == "" {
		serverURL = "http://localhost:5006"
	}
	serverPassword := "integration-test-server-pw"
	encPassword := "integration-test-e2e-pw"

	apiClient := api.NewClient(serverURL, nil, nil)

	// Wait for actual-server to be reachable.
	var infoErr error
	for range 20 {
		if _, infoErr = apiClient.Info(ctx); infoErr == nil {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	if infoErr != nil {
		t.Fatalf("actual-server not reachable at %s: %v", serverURL, infoErr)
	}

	// Bootstrap fresh server or log in if already bootstrapped.
	needsBootstrap, err := apiClient.NeedsBootstrap(ctx)
	if err != nil {
		t.Fatalf("NeedsBootstrap: %v", err)
	}
	if needsBootstrap {
		if _, err := apiClient.Bootstrap(ctx, serverPassword); err != nil {
			t.Fatalf("Bootstrap: %v", err)
		}
	} else {
		if _, err := apiClient.Login(ctx, serverPassword); err != nil {
			t.Fatalf("Login: %v", err)
		}
	}

	// Build a real Actual budget using the server's default-db.sqlite + migrations.
	index, err := apiClient.DataFileIndex(ctx)
	if err != nil {
		t.Fatalf("DataFileIndex: %v", err)
	}
	if len(index) == 0 {
		t.Fatal("empty data-file-index.txt")
	}
	defaultDB, err := apiClient.DataFile(ctx, index[0])
	if err != nil {
		t.Fatalf("fetch default-db.sqlite: %v", err)
	}

	seedDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(seedDir, "db.sqlite"), defaultDB, 0o600); err != nil {
		t.Fatalf("write default db.sqlite: %v", err)
	}
	fileID := uuid.NewString()
	budgetName := "CI E2EE Test Budget"
	metaBytes, _ := json.Marshal(map[string]any{
		"id":          "My-Finances-" + fileID[:7],
		"budgetName":  budgetName,
		"cloudFileId": fileID,
		"resetClock":  true,
	})
	if err := os.WriteFile(filepath.Join(seedDir, "metadata.json"), metaBytes, 0o600); err != nil {
		t.Fatalf("write metadata.json: %v", err)
	}

	st, err := store.Open(ctx, seedDir)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.RunMigrations(ctx, index[1:], apiClient.DataFile); err != nil {
		t.Fatalf("RunMigrations: %v", err)
	}

	// Seed account, category, payee, and two rules (pre-stage + default-stage).
	accountID := uuid.NewString()
	catGroupID := uuid.NewString()
	categoryID := uuid.NewString()
	payeeID := uuid.NewString()

	preConds := `[{"field":"imported_description","op":"contains","value":"cafe","type":"imported_payee"}]`
	preActs := `[{"field":"description","op":"set","value":"` + payeeID + `","type":"id"}]`
	defConds := `[{"field":"description","op":"is","value":"` + payeeID + `","type":"id"},{"field":"amount","op":"lte","value":2000,"type":"number","options":{"outflow":true}}]`
	defActs := `[{"field":"category","op":"set","value":"` + categoryID + `","type":"id"},{"op":"append-notes","value":" #coffee","type":"string"}]`

	seedStmts := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO accounts (id, name, offbudget, closed, tombstone) VALUES (?, 'Up Everyday', 0, 0, 0)`, []any{accountID}},
		{`INSERT INTO category_groups (id, name, is_income, hidden, tombstone) VALUES (?, 'Food', 0, 0, 0)`, []any{catGroupID}},
		{`INSERT INTO categories (id, name, cat_group, is_income, hidden, tombstone) VALUES (?, 'Coffee', ?, 0, 0, 0)`, []any{categoryID, catGroupID}},
		{`INSERT INTO payees (id, name, tombstone) VALUES (?, 'Local Cafe', 0)`, []any{payeeID}},
		{`INSERT INTO payee_mapping (id, targetId) VALUES (?, ?)`, []any{payeeID, payeeID}},
		{`INSERT INTO rules (id, stage, conditions_op, conditions, actions, tombstone) VALUES (?, 'pre', 'and', ?, ?, 0)`, []any{uuid.NewString(), preConds, preActs}},
		{`INSERT INTO rules (id, stage, conditions_op, conditions, actions, tombstone) VALUES (?, NULL, 'and', ?, ?, 0)`, []any{uuid.NewString(), defConds, defActs}},
	}
	for _, stmt := range seedStmts {
		if _, err := st.DB().ExecContext(ctx, stmt.query, stmt.args...); err != nil {
			t.Fatalf("seed statement %q: %v", stmt.query, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("close seed store: %v", err)
	}

	// Upload initial plaintext budget so server registers the fileId.
	plainZip := zipBudgetDir(t, seedDir)
	if _, err := apiClient.UploadUserFile(ctx, fileID, budgetName, plainZip, nil); err != nil {
		t.Fatalf("initial UploadUserFile: %v", err)
	}

	// Enable real E2EE on the budget: create key, reset file, upload encrypted zip.
	keyID := uuid.NewString()
	saltBytes := make([]byte, 32)
	_, _ = rand.Read(saltBytes)
	salt := base64.StdEncoding.EncodeToString(saltBytes)

	masterKey, err := crypto.DeriveKey(encPassword, salt)
	if err != nil {
		t.Fatalf("DeriveKey: %v", err)
	}
	testMsg := (&crdt.Message{Dataset: "test", Row: "row", Column: "col", Value: "S:ok"}).Marshal()
	testPayload, err := crypto.Encrypt(keyID, masterKey, testMsg)
	if err != nil {
		t.Fatalf("Encrypt test message: %v", err)
	}
	if err := apiClient.UserCreateKey(ctx, fileID, keyID, salt, testPayload); err != nil {
		t.Fatalf("UserCreateKey: %v", err)
	}

	// Update metadata.json with encryptKeyId, re-zip, encrypt, reset & upload.
	if err := store.UpdateMetadata(seedDir, map[string]any{"encryptKeyId": keyID}); err != nil {
		t.Fatalf("UpdateMetadata encryptKeyId: %v", err)
	}
	encZipPayload, err := crypto.Encrypt(keyID, masterKey, zipBudgetDir(t, seedDir))
	if err != nil {
		t.Fatalf("Encrypt budget zip: %v", err)
	}
	encZipBytes, err := base64.StdEncoding.DecodeString(encZipPayload.Value)
	if err != nil {
		t.Fatalf("decode encrypted zip: %v", err)
	}
	if err := apiClient.ResetUserFile(ctx, fileID); err != nil {
		t.Fatalf("ResetUserFile: %v", err)
	}
	groupID, err := apiClient.UploadUserFile(ctx, fileID, budgetName, encZipBytes, &encZipPayload.Meta)
	if err != nil {
		t.Fatalf("encrypted UploadUserFile: %v", err)
	}
	if groupID == "" {
		t.Fatal("expected non-empty groupId from UploadUserFile")
	}

	// --- Client 1: Open encrypted budget, import transaction with rules, Commit ---
	c1 := actual.New(
		serverURL,
		actual.WithPassword(serverPassword),
		actual.WithEncryptionPassword(encPassword),
	)
	defer c1.Close()

	if err := c1.Open(ctx, groupID); err != nil {
		t.Fatalf("Client 1 Open: %v", err)
	}
	createdAcct, err := c1.CreateAccount(ctx, "Up Buffer", false)
	if err != nil {
		t.Fatalf("Client 1 CreateAccount: %v", err)
	}
	res1, err := c1.ImportTransactions(ctx, "Up Everyday", []actual.TransactionInput{
		{
			Date:          "2026-12-18",
			Amount:        -550,
			ImportedPayee: "MELBOURNE CAFE PTY LTD",
			Notes:         "Flat white",
			ImportedID:    "up-tx-integration-1",
			Cleared:       false,
		},
	}, actual.DefaultImportOptions())
	if err != nil {
		t.Fatalf("Client 1 ImportTransactions: %v", err)
	}
	if len(res1.Added) != 1 {
		t.Fatalf("expected 1 added transaction, got %s", res1.String())
	}
	if res1.Added[0].PayeeID != payeeID || res1.Added[0].CategoryID != categoryID || res1.Added[0].Notes != "Flat white #coffee" {
		t.Fatalf("Client 1 rules did not apply as expected: %+v", res1.Added[0])
	}
	if err := c1.Commit(ctx); err != nil {
		t.Fatalf("Client 1 Commit: %v", err)
	}

	// --- Client 2: Fresh client (no local cache) pulls encrypted CRDT sync messages ---
	c2 := actual.New(
		serverURL,
		actual.WithPassword(serverPassword),
		actual.WithEncryptionPassword(encPassword),
	)
	defer c2.Close()

	if err := c2.Open(ctx, groupID); err != nil {
		t.Fatalf("Client 2 Open: %v", err)
	}
	syncedAcct, err := c2.Account(ctx, "Up Buffer")
	if err != nil || syncedAcct.ID != createdAcct.ID {
		t.Fatalf("Client 2 missing created account 'Up Buffer': %v (%+v)", err, syncedAcct)
	}
	txns, err := c2.Transactions(ctx, &actual.TransactionFilter{AccountID: "Up Everyday"})
	if err != nil {
		t.Fatalf("Client 2 Transactions: %v", err)
	}
	if len(txns) != 1 {
		t.Fatalf("expected 1 synced transaction in Client 2, got %d", len(txns))
	}
	got := txns[0]
	if got.Amount != -550 || got.PayeeID != payeeID || got.CategoryID != categoryID || got.Notes != "Flat white #coffee" || got.ImportedID != "up-tx-integration-1" || got.Cleared {
		t.Fatalf("unexpected synced transaction in Client 2: %+v", got)
	}

	// Re-import same ImportedID as settled (Cleared=true) and commit.
	res2, err := c2.ImportTransactions(ctx, "Up Everyday", []actual.TransactionInput{
		{
			Date:          "2026-12-18",
			Amount:        -550,
			ImportedPayee: "MELBOURNE CAFE PTY LTD",
			Notes:         "Flat white #coffee",
			ImportedID:    "up-tx-integration-1",
			Cleared:       true,
		},
	}, actual.DefaultImportOptions())
	if err != nil {
		t.Fatalf("Client 2 ImportTransactions update: %v", err)
	}
	if len(res2.Added) != 0 || len(res2.Updated) != 1 {
		t.Fatalf("expected 0 added and 1 updated, got %s", res2.String())
	}
	if err := c2.Commit(ctx); err != nil {
		t.Fatalf("Client 2 Commit: %v", err)
	}

	// --- Client 3: Fresh client verifies Cleared=true converged on actual-server ---
	c3 := actual.New(
		serverURL,
		actual.WithPassword(serverPassword),
		actual.WithEncryptionPassword(encPassword),
	)
	defer c3.Close()

	if err := c3.Open(ctx, groupID); err != nil {
		t.Fatalf("Client 3 Open: %v", err)
	}
	txns3, err := c3.Transactions(ctx, &actual.TransactionFilter{AccountID: "Up Everyday"})
	if err != nil {
		t.Fatalf("Client 3 Transactions: %v", err)
	}
	if len(txns3) != 1 || !txns3[0].Cleared {
		t.Fatalf("expected 1 cleared transaction in Client 3, got %+v", txns3)
	}
}

func zipBudgetDir(t *testing.T, dir string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"db.sqlite", "metadata.json"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		f, err := zw.Create(name)
		if err != nil {
			t.Fatalf("zip create %s: %v", name, err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatalf("zip write %s: %v", name, err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}
