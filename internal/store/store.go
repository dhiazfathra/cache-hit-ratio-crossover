// Package store owns the planted dataset and the one read under test.
//
// The read is a product-detail shape: one row from products, joined to an
// aggregate over that product's reviews (count, rating sum, md5 of the review
// bodies in seq order) and an aggregate over its stock rows. Small result,
// non-trivial per-key work — the archetypal cache candidate.
//
// Every planted value is a closed-form function of (id, seq), so Truth can
// recompute the exact expected response in Go without reading the database.
// That is what gates the measurement: a cache that returns stale or wrong
// bytes is not "faster".
package store

import (
	"context"
	"crypto/md5" //nolint:gosec // content digest for a parity check, not a MAC
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Dataset shape. Fixed, not configurable: the keyspace size is what the
// measured hit ratio is relative to, so it is part of the experiment.
const (
	Products         = 100_000
	ReviewsPerProd   = 40
	StockPerProd     = 10
	Seed             = 20260825 // recorded; the planting is deterministic anyway
	reviewBodyFiller = "lorem-ipsum-dolor-sit-amet-consectetur-adipiscing-elit-sed-do-eiusmod-tempor"
)

// Row is the response. Field order fixes the JSON byte layout, which the
// parity gate compares exactly.
type Row struct {
	ID          int    `json:"id"`
	SKU         string `json:"sku"`
	Name        string `json:"name"`
	Price       int64  `json:"price"`
	NReviews    int    `json:"n_reviews"`
	SumRating   int64  `json:"sum_rating"`
	Digest      string `json:"digest"`
	TotalQty    int64  `json:"total_qty"`
	NWarehouses int    `json:"n_warehouses"`
}

// Planting formulas — the single authoritative definition, used by both the
// seeder and Truth.
func sku(id int) string       { return fmt.Sprintf("SKU-%07d", id) }
func name(id int) string      { return fmt.Sprintf("product-%07d", id) }
func price(id int) int64      { return int64(id*37%100000 + 1000) }
func rating(id, seq int) int  { return (id*7+seq)%5 + 1 }
func qty(id, w int) int       { return (id*13 + w*7) % 500 }
func body(id, seq int) string { return fmt.Sprintf("review-%07d-%03d-%s", id, seq, reviewBodyFiller) }

// Truth recomputes the exact expected row for id from the planting formulas.
func Truth(id int) Row {
	var sum int64
	h := md5.New() //nolint:gosec // content digest for a parity check, not a MAC
	for seq := 0; seq < ReviewsPerProd; seq++ {
		sum += int64(rating(id, seq))
		h.Write([]byte(body(id, seq)))
	}
	var q int64
	for w := 0; w < StockPerProd; w++ {
		q += int64(qty(id, w))
	}
	return Row{
		ID: id, SKU: sku(id), Name: name(id), Price: price(id),
		NReviews: ReviewsPerProd, SumRating: sum,
		Digest:   hex.EncodeToString(h.Sum(nil)),
		TotalQty: q, NWarehouses: StockPerProd,
	}
}

// TruthJSON is the exact bytes every arm must return for id.
func TruthJSON(id int) []byte {
	b, err := json.Marshal(Truth(id))
	if err != nil {
		panic(err) // a struct of scalars cannot fail to marshal
	}
	return b
}

const readSQL = `
SELECT p.id, p.sku, p.name, p.price,
       r.n, r.s, r.d, st.q, st.w
  FROM products p
  JOIN (SELECT count(*) n, sum(rating) s,
               md5(string_agg(body, '' ORDER BY seq)) d
          FROM reviews WHERE product_id = $1) r ON true
  JOIN (SELECT sum(qty) q, count(*) w
          FROM stock WHERE product_id = $1) st ON true
 WHERE p.id = $1`

// Read is the single read under test. One round trip, one row out.
func Read(ctx context.Context, pool *pgxpool.Pool, id int) (Row, error) {
	var r Row
	err := pool.QueryRow(ctx, readSQL, id).Scan(&r.ID, &r.SKU, &r.Name, &r.Price,
		&r.NReviews, &r.SumRating, &r.Digest, &r.TotalQty, &r.NWarehouses)
	return r, err
}

const ddl = `
DROP TABLE IF EXISTS reviews, stock, products;
CREATE TABLE products (id int PRIMARY KEY, sku text NOT NULL, name text NOT NULL, price bigint NOT NULL);
CREATE TABLE reviews (product_id int NOT NULL, seq int NOT NULL, rating int NOT NULL, body text NOT NULL);
CREATE TABLE stock (product_id int NOT NULL, warehouse int NOT NULL, qty int NOT NULL);
`

const indexes = `
CREATE INDEX reviews_pid_seq ON reviews (product_id, seq);
CREATE INDEX stock_pid ON stock (product_id);
`

// Migrate plants the whole dataset. Deterministic: no unseeded randomness, and
// in fact no randomness at all — every value is a function of its coordinates.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	for _, stmt := range strings.Split(ddl, ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("ddl: %w", err)
		}
	}
	rows := make([][]any, 0, Products)
	for id := 1; id <= Products; id++ {
		rows = append(rows, []any{id, sku(id), name(id), price(id)})
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"products"},
		[]string{"id", "sku", "name", "price"}, pgx.CopyFromRows(rows)); err != nil {
		return fmt.Errorf("copy products: %w", err)
	}
	if err := copyChunked(ctx, pool, "reviews", []string{"product_id", "seq", "rating", "body"},
		ReviewsPerProd, func(id, seq int) []any { return []any{id, seq, rating(id, seq), body(id, seq)} }); err != nil {
		return err
	}
	if err := copyChunked(ctx, pool, "stock", []string{"product_id", "warehouse", "qty"},
		StockPerProd, func(id, w int) []any { return []any{id, w, qty(id, w)} }); err != nil {
		return err
	}
	for _, stmt := range strings.Split(indexes, ";") {
		if strings.TrimSpace(stmt) == "" {
			continue
		}
		if _, err := pool.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("index: %w", err)
		}
	}
	_, err := pool.Exec(ctx, "ANALYZE products; ANALYZE reviews; ANALYZE stock")
	return err
}

// copyChunked streams per rows in slabs so a 4M-row table never materialises
// whole in the seeder's heap.
func copyChunked(ctx context.Context, pool *pgxpool.Pool, table string, cols []string,
	per int, mk func(id, j int) []any,
) error {
	const slab = 2000 // products per COPY
	for lo := 1; lo <= Products; lo += slab {
		hi := lo + slab - 1
		if hi > Products {
			hi = Products
		}
		batch := make([][]any, 0, (hi-lo+1)*per)
		for id := lo; id <= hi; id++ {
			for j := 0; j < per; j++ {
				batch = append(batch, mk(id, j))
			}
		}
		if _, err := pool.CopyFrom(ctx, pgx.Identifier{table}, cols, pgx.CopyFromRows(batch)); err != nil {
			return fmt.Errorf("copy %s: %w", table, err)
		}
	}
	return nil
}
