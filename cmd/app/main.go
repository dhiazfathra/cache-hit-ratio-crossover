// The service under test. Three read paths over the identical query and the
// identical response bytes:
//
//	/read       no cache at all
//	/cached     Redis cache-aside, TTL, no coalescing
//	/coalesced  Redis cache-aside, TTL, single-flight over concurrent misses
//
// The cached paths store the marshalled response verbatim, so a hit returns
// byte-identical bytes to a miss by construction rather than by convention.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"

	"github.com/dhiazfathra/cache-hit-ratio-crossover/internal/store"
)

type counters struct {
	dbQueries, hits, misses, errs atomic.Int64
}

type server struct {
	pool *pgxpool.Pool
	rdb  *redis.Client
	ttl  time.Duration
	sf   singleflight.Group
	c    counters
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		log.Fatalf("parse DATABASE_URL: %v", err)
	}
	n, err := strconv.Atoi(env("POOL_MAX_CONNS", "32"))
	if err != nil {
		log.Fatalf("POOL_MAX_CONNS: %v", err)
	}
	cfg.MaxConns = int32(n) //nolint:gosec // small configured constant
	cfg.MinConns = cfg.MaxConns
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatalf("pool: %v", err)
	}
	defer pool.Close()

	ttl, err := time.ParseDuration(env("CACHE_TTL", "5s"))
	if err != nil {
		log.Fatalf("CACHE_TTL: %v", err)
	}
	s := &server{
		pool: pool,
		rdb: redis.NewClient(&redis.Options{
			Addr:     env("REDIS_ADDR", "redis:6379"),
			PoolSize: 256,
		}),
		ttl: ttl,
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/read", s.handle(s.direct))
	mux.HandleFunc("/cached", s.handle(s.cached))
	mux.HandleFunc("/coalesced", s.handle(s.coalesced))
	mux.HandleFunc("/stats", s.stats)
	mux.HandleFunc("/reset", s.reset)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		if err := pool.Ping(context.Background()); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		if err := s.rdb.Ping(context.Background()).Err(); err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	})

	srv := &http.Server{
		Addr:              env("LISTEN", ":8080"),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("listening on %s ttl=%s", srv.Addr, ttl)
	log.Fatal(srv.ListenAndServe())
}

// load is the uncached path: one query, one marshal. Counted.
//
// delay is a synthetic origin latency in front of the query, used only by the
// stampede arms. The read in this dataset fits in Postgres' buffers and returns
// in about 0.4 ms, and a stampede is worth exactly rate x fill-latency: at
// 0.4 ms there is almost nothing to coalesce. The knob makes the mechanism
// visible at a fill cost typical of a real origin (a cross-region call, a
// heavyweight search query) and is applied IDENTICALLY to both stampede arms,
// so it is a parameter of the comparison, never a difference between the arms.
func (s *server) load(ctx context.Context, id int, delay time.Duration) ([]byte, error) {
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	row, err := store.Read(ctx, s.pool, id)
	s.c.dbQueries.Add(1)
	if err != nil {
		return nil, err
	}
	return json.Marshal(row)
}

func (s *server) direct(ctx context.Context, id int, delay time.Duration) ([]byte, string, error) {
	b, err := s.load(ctx, id, delay)
	return b, "", err
}

func (s *server) cached(ctx context.Context, id int, delay time.Duration) ([]byte, string, error) {
	key := "c:" + strconv.Itoa(id)
	if b, err := s.rdb.Get(ctx, key).Bytes(); err == nil {
		s.c.hits.Add(1)
		return b, "hit", nil
	} else if !errors.Is(err, redis.Nil) {
		return nil, "", err
	}
	s.c.misses.Add(1)
	b, err := s.load(ctx, id, delay)
	if err != nil {
		return nil, "miss", err
	}
	return b, "miss", s.rdb.Set(ctx, key, b, s.ttl).Err()
}

// coalesced differs from cached in exactly one respect: concurrent misses on
// the same key share a single fill. Same Redis, same TTL, same query, separate
// key prefix so the two arms never warm each other's entries.
func (s *server) coalesced(ctx context.Context, id int, delay time.Duration) ([]byte, string, error) {
	key := "sf:" + strconv.Itoa(id)
	if b, err := s.rdb.Get(ctx, key).Bytes(); err == nil {
		s.c.hits.Add(1)
		return b, "hit", nil
	} else if !errors.Is(err, redis.Nil) {
		return nil, "", err
	}
	s.c.misses.Add(1)
	v, err, _ := s.sf.Do(key, func() (any, error) {
		// Re-check inside the flight: the winner of a previous flight may have
		// filled the entry while this request was queued behind it.
		if b, gerr := s.rdb.Get(ctx, key).Bytes(); gerr == nil {
			return b, nil
		}
		b, lerr := s.load(ctx, id, delay)
		if lerr != nil {
			return nil, lerr
		}
		return b, s.rdb.Set(ctx, key, b, s.ttl).Err()
	})
	if err != nil {
		return nil, "miss", err
	}
	return v.([]byte), "miss", nil
}

const maxFillDelay = 2 * time.Second

func (s *server) handle(fn func(context.Context, int, time.Duration) ([]byte, string, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		id, err := strconv.Atoi(q.Get("id"))
		if err != nil || id < 1 || id > store.Products {
			http.Error(w, "bad id", http.StatusBadRequest)
			return
		}
		var delay time.Duration
		if v := q.Get("d"); v != "" {
			ms, derr := strconv.Atoi(v)
			if derr != nil || ms < 0 || time.Duration(ms)*time.Millisecond > maxFillDelay {
				http.Error(w, "bad d", http.StatusBadRequest)
				return
			}
			delay = time.Duration(ms) * time.Millisecond
		}
		b, state, err := fn(r.Context(), id, delay)
		if err != nil {
			s.c.errs.Add(1)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if state != "" {
			w.Header().Set("X-Cache", state)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	}
}

func (s *server) stats(w http.ResponseWriter, r *http.Request) {
	n, err := s.rdb.DBSize(r.Context()).Result()
	if err != nil {
		n = -1
	}
	_ = json.NewEncoder(w).Encode(map[string]int64{
		"db_queries": s.c.dbQueries.Load(),
		"hits":       s.c.hits.Load(),
		"misses":     s.c.misses.Load(),
		"errors":     s.c.errs.Load(),
		"redis_keys": n,
	})
}

// reset zeroes the counters and empties Redis, so a cell's db_queries delta is
// the cell's own and every cell starts from a cold cache.
func (s *server) reset(w http.ResponseWriter, r *http.Request) {
	s.c.dbQueries.Store(0)
	s.c.hits.Store(0)
	s.c.misses.Store(0)
	s.c.errs.Store(0)
	if err := s.rdb.FlushDB(r.Context()).Err(); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write([]byte("reset"))
}
