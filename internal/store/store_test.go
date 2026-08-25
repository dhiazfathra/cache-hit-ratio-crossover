package store

import (
	"encoding/json"
	"testing"
)

// The planting formulas are the ground truth the parity gate asserts against,
// so they get their own check: hand-computed values for one id.
func TestTruthMatchesHandComputation(t *testing.T) {
	const id = 3
	var sum int64
	for seq := 0; seq < ReviewsPerProd; seq++ {
		sum += int64((id*7+seq)%5 + 1)
	}
	var q int64
	for w := 0; w < StockPerProd; w++ {
		q += int64((id*13 + w*7) % 500)
	}
	got := Truth(id)
	if got.SumRating != sum || got.TotalQty != q {
		t.Fatalf("sum_rating=%d want %d, total_qty=%d want %d", got.SumRating, sum, got.TotalQty, q)
	}
	if got.SKU != "SKU-0000003" || got.Name != "product-0000003" {
		t.Fatalf("sku/name = %q/%q", got.SKU, got.Name)
	}
	if len(got.Digest) != 32 {
		t.Fatalf("digest %q is not an md5 hex", got.Digest)
	}
}

// Distinct ids must produce distinct digests, or the parity gate would pass on
// a cache that served the wrong key's bytes.
func TestDigestsDiffer(t *testing.T) {
	seen := map[string]int{}
	for id := 1; id <= 2000; id++ {
		d := Truth(id).Digest
		if prev, dup := seen[d]; dup {
			t.Fatalf("id %d and %d share digest %s", prev, id, d)
		}
		seen[d] = id
	}
}

// TruthJSON is compared byte-for-byte against HTTP responses, so its field
// order must be stable and its shape must round-trip.
func TestTruthJSONRoundTrips(t *testing.T) {
	b := TruthJSON(42)
	var r Row
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if r != Truth(42) {
		t.Fatalf("round trip changed the row")
	}
	if string(b[:7]) != `{"id":4` {
		t.Fatalf("field order drifted: %s", b[:20])
	}
}
