// Correctness gates the measurement window. A cache that returns stale or wrong
// data is not "faster", so before any latency number is recorded every read path
// is asserted against planted ground truth over the WHOLE keyspace — exact set
// arithmetic, no sampling — and every path's bytes must be identical.
//
// Runs against the live compose stack, which scripts/run.sh has up. Skipped when
// the stack is not reachable so a bare `go test ./...` still works.
package bench

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dhiazfathra/cache-hit-ratio-crossover/internal/store"
)

const base = "http://127.0.0.1:18091"

func get(cl *http.Client, url string) ([]byte, string, error) {
	resp, err := cl.Get(url) //nolint:noctx // fixed local benchmark stack
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%s: status %s", url, resp.Status)
	}
	return b, resp.Header.Get("X-Cache"), nil
}

func liveClient(t *testing.T) *http.Client {
	t.Helper()
	probe := &http.Client{Timeout: 2 * time.Second}
	if _, err := probe.Get(base + "/healthz"); err != nil { //nolint:noctx // liveness probe
		t.Skip("compose stack not up; run `make bench` or `docker compose up -d`")
	}
	return &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{MaxIdleConnsPerHost: 64, MaxConnsPerHost: 64},
	}
}

// TestEveryKeyMatchesPlantedTruthOnEveryPath walks the entire keyspace. For each
// id it asserts, byte for byte against the locally recomputed truth:
//
//	/read              the uncached path
//	/cached      miss  the cache-aside fill
//	/cached      hit   what the cache serves back
//	/coalesced   miss  the single-flight fill
//	/coalesced   hit   what that cache serves back
//
// and it asserts the second request on each cached path really was a hit, so a
// cache that silently never stores anything cannot pass as correct.
func TestEveryKeyMatchesPlantedTruthOnEveryPath(t *testing.T) {
	cl := liveClient(t)
	const workers = 48
	var covered, served atomic.Int64
	ids := make(chan int, 1024)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	fail := func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		if firstErr == nil {
			firstErr = fmt.Errorf(format, a...)
		}
	}
	start := time.Now()
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range ids {
				want := store.TruthJSON(id)
				for _, path := range []string{"/read", "/cached", "/coalesced"} {
					passes := 2
					if path == "/read" {
						passes = 1
					}
					for pass := 0; pass < passes; pass++ {
						got, state, err := get(cl, fmt.Sprintf("%s%s?id=%d", base, path, id))
						if err != nil {
							fail("id %d %s pass %d: %v", id, path, pass, err)
							return
						}
						if !bytes.Equal(got, want) {
							fail("id %d %s pass %d: got %s want %s", id, path, pass, got, want)
							return
						}
						// A second immediate request on a cached path should be
						// served from the cache. Individual misses are tolerated
						// (a worker can stall past the TTL under 48-way load);
						// the aggregate is asserted after the walk, so a cache
						// that stores nothing cannot pass as correct.
						if pass == 1 && state == "hit" {
							served.Add(1)
						}
					}
				}
				covered.Add(1)
			}
		}()
	}
	for id := 1; id <= store.Products; id++ {
		ids <- id
	}
	close(ids)
	wg.Wait()
	if firstErr != nil {
		t.Fatal(firstErr)
	}
	// Exact set arithmetic: the whole keyspace, not a sample of it.
	if got := covered.Load(); got != int64(store.Products) {
		t.Fatalf("verified %d ids, keyspace is %d", got, store.Products)
	}
	// Two cached paths x one re-read per id; nearly all of them must have been
	// served out of Redis, or the cache is a no-op and the arms are not distinct.
	if want, got := int64(2*store.Products), served.Load(); got < want*99/100 {
		t.Fatalf("only %d of %d re-reads were cache hits", got, want)
	}
	t.Logf("verified all %d ids on 3 paths (5 responses each) in %s",
		store.Products, time.Since(start).Round(time.Millisecond))
}

// Keys outside the planted set must be refused rather than cached as empty.
func TestOutOfRangeKeysRejected(t *testing.T) {
	cl := liveClient(t)
	for _, id := range []string{"0", "-1", fmt.Sprint(store.Products + 1), "abc", ""} {
		for _, path := range []string{"/read", "/cached", "/coalesced"} {
			resp, err := cl.Get(fmt.Sprintf("%s%s?id=%s", base, path, id)) //nolint:noctx // local stack
			if err != nil {
				t.Fatalf("%s?id=%s: %v", path, id, err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("%s?id=%s: status %s, want 400", path, id, resp.Status)
			}
		}
	}
}
