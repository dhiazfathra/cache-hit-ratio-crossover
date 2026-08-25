// Plants the fixed dataset. Idempotent: it drops and recreates.
package main

import (
	"context"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dhiazfathra/cache-hit-ratio-crossover/internal/store"
)

func main() {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatalf("pool: %v", err)
	}
	defer pool.Close()
	start := time.Now()
	if err := store.Migrate(ctx, pool); err != nil {
		log.Fatalf("migrate: %v", err)
	}
	log.Printf("seeded %d products x (%d reviews + %d stock) seed=%d in %s",
		store.Products, store.ReviewsPerProd, store.StockPerProd, store.Seed, time.Since(start).Round(time.Millisecond))
}
