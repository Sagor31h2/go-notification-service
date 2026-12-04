package persistence

import (
	"context"
	"os"
	"testing"
)

func TestMigrateIsIdempotent(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	for i := range 2 {
		if err := Migrate(ctx, dsn); err != nil {
			t.Fatalf("Migrate run %d: %v", i+1, err)
		}
	}
}
