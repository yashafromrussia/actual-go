package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/yashafromrussia/actual-go"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	client := actual.New(
		os.Getenv("ACTUAL_SERVER_URL"),
		actual.WithPassword(os.Getenv("ACTUAL_PASSWORD")),
		actual.WithEncryptionPassword(os.Getenv("ACTUAL_ENCRYPTION_PASSWORD")),
	)
	defer client.Close()

	if err := client.Open(ctx, os.Getenv("ACTUAL_SYNC_ID")); err != nil {
		return fmt.Errorf("open budget: %w", err)
	}

	accounts, err := client.Accounts(ctx)
	if err != nil {
		return fmt.Errorf("list accounts: %w", err)
	}
	for _, a := range accounts {
		fmt.Printf("Account: %s (%s)\n", a.Name, a.ID)
	}

	res, err := client.ImportTransactions(ctx, "Everyday Spending", []actual.TransactionInput{
		{
			Date:          time.Now().Format("2006-01-02"),
			Amount:        -550, // -$5.50
			ImportedPayee: "LOCAL COFFEE SHOP",
			Notes:         "Morning flat white",
			ImportedID:    "example-tx-001",
			Cleared:       true,
		},
	}, actual.DefaultImportOptions())
	if err != nil {
		return fmt.Errorf("import transactions: %w", err)
	}
	fmt.Printf("Import result: %s\n", res.String())

	if err := client.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	fmt.Println("Synced to Actual server successfully.")
	return nil
}
