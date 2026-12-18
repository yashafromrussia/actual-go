# actual-go

[![CI](https://github.com/yashafromrussia/actual-go/actions/workflows/ci.yml/badge.svg)](https://github.com/yashafromrussia/actual-go/actions/workflows/ci.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/yashafromrussia/actual-go.svg)](https://pkg.go.dev/github.com/yashafromrussia/actual-go)

A native, pure-Go (`CGO_ENABLED=0`) client library for self-hosted [Actual Budget](https://actualbudget.org/) servers.

Unlike HTTP wrapper clients that require running a separate Node.js sidecar, `actual-go` speaks Actual Budget's native sync protocol directly—handling authentication, budget zip downloads, SQLite storage, CRDT protobuf sync, end-to-end encryption, transaction deduplication, and Actual's rules engine in a single Go package.

## Features

- **Pure Go, zero CGO**: Uses `modernc.org/sqlite` and Go's standard library `crypto/pbkdf2` + `crypto/aes`—compiles to a single static binary.
- **End-to-End Encryption (E2EE)**: Full PBKDF2-HMAC-SHA512 + AES-256-GCM support for both encrypted budget files and encrypted CRDT sync envelopes.
- **CRDT Sync Protocol**: Hybrid Unique Logical Clock (HULC) timestamps and protobuf wire encoding (`proto/sync.proto`) compatible with `actual-server`.
- **Transaction Import & Deduplication**: Exact `imported_id` (`financial_id`) matching, 7-day fuzzy matching, pending-to-cleared updates, and transfer payee handling.
- **Actual Rules Engine**: Evaluates stored budget rules in stage order (`pre` → default → `post`) on imported transactions, supporting conditions (`is`, `isNot`, `isapprox`, `gt`/`gte`/`lt`/`lte`, `contains`, `doesNotContain`, `oneOf`, `notOneOf`, `isbetween`, `matches`, `hasTags`, `onBudget`, `offBudget`) and actions (`set`, `append-notes`, `prepend-notes`, `link-schedule`, `delete-transaction`, `set-split-amount`).

## Installation

```bash
go get github.com/yashafromrussia/actual-go
```

## Quick Start

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/yashafromrussia/actual-go"
)

func main() {
	ctx := context.Background()

	client := actual.New(
		"http://actual.actual.svc.cluster.local:5006",
		actual.WithPassword("your-server-password"),
		actual.WithEncryptionPassword("your-e2e-password"), // omit if budget is unencrypted
	)
	defer client.Close()

	// Identify budget by Sync ID (Settings -> Advanced -> Sync ID), File ID, or unique Name
	if err := client.Open(ctx, "your-budget-sync-id"); err != nil {
		log.Fatal(err)
	}

	res, err := client.ImportTransactions(ctx, "Everyday Spending", []actual.TransactionInput{
		{
			Date:          "2026-12-18",
			Amount:        -550, // integer cents (-$5.50)
			ImportedPayee: "LOCAL COFFEE SHOP",
			Notes:         "Morning flat white",
			ImportedID:    "bank-tx-12345",
			Cleared:       true,
		},
	}, actual.DefaultImportOptions())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Import:", res.String())

	// Push local CRDT mutations to actual-server
	if err := client.Commit(ctx); err != nil {
		log.Fatal(err)
	}
}
```

## Caching Across Runs

By default, `Open` downloads the budget into a temporary directory that is cleaned up on `Close`. For faster repeated runs (e.g., in a CronJob with a mounted volume), pass `actual.WithDataDir("/path/to/cache")`. `actual-go` will reuse the local `db.sqlite` and perform an incremental `Sync` as long as the server's `groupId` hasn't been reset.

## Feature Parity & Known Gaps

`actual-go` is focused first on **reliable headless transaction importing, querying, E2E encryption, and rules execution**. Compared to the official Node.js `@actual-app/api` and Python `actualpy` clients, the following areas are not yet implemented:

| Area | Supported in `actual-go` | Current Gaps |
| --- | --- | --- |
| **Auth** | Password, HTTP header fallback, session token | OpenID Connect (OIDC) login, multi-user admin APIs, server password reset |
| **Budget Lifecycle** | `ListBudgets`, `Open`, `Sync`, `Commit`, `Close` | Creating, renaming, deleting, exporting, or enabling E2EE on budgets via `Client` (create/configure budgets in the Actual UI first) |
| **Transactions** | `Transactions` (filtered), `ImportTransactions` (`imported_id` dedupe, 7-day fuzzy match, pending→cleared updates, transfer payees) | Standalone `AddTransactions`, `UpdateTransaction`, `DeleteTransaction`, manual split creation helpers |
| **Accounts, Categories & Payees** | Read `Accounts`, `Account`, `Categories`, `CategoryGroups`, `Payees`, `Payee`; `CreateAccount`, `GetOrCreatePayee` | Updating/closing/deleting accounts; creating/updating/deleting categories, category groups, payees, tags, or notes; `AccountBalance` helper |
| **Budgeting (Envelopes)** | — | Reading/setting monthly budget allocations, carryovers, and month summaries (`zero_budgets` / `reflect_budgets`) |
| **Rules Engine** | `Rules`, `RunRules` (`pre` → default → `post` stages, standard condition ops, `set`, `append-notes`, `prepend-notes`, `link-schedule`, `delete-transaction`, `set-split-amount`) | Recurring schedule objects in `date` conditions (skipped gracefully), Handlebars template actions, automatic payee category learning |
| **Schedules** | — | Reading, creating, updating, or evaluating recurring schedules |
| **Built-in Bank Sync & ActualQL** | — | Actual Server's built-in GoCardless/SimpleFIN endpoints (`runBankSync`) and ActualQL (`runQuery`) |
| **Sync Protocol** | HULC timestamp-based incremental `/sync/sync` with encrypted protobuf envelopes | Local MurmurHash3 Merkle trie divergence detection (sufficient for CronJobs and single-writer automation, not a full offline multi-device sync engine) |

Contributions to close any of these gaps are welcome!

## License

[MIT](LICENSE)
