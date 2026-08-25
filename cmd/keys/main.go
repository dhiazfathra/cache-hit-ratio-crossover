// Writes the per-skew key streams k6 replays, so both arms of a comparison are
// driven by the byte-identical sequence of keys and the sampler stays in Go
// where it is unit tested.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dhiazfathra/cache-hit-ratio-crossover/internal/keys"
	"github.com/dhiazfathra/cache-hit-ratio-crossover/internal/store"
)

func main() {
	dir := os.Args[1]
	count, err := strconv.Atoi(os.Args[2])
	if err != nil {
		panic(err)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		panic(err)
	}
	for _, arg := range os.Args[3:] {
		s, err := strconv.ParseFloat(arg, 64)
		if err != nil {
			panic(err)
		}
		seq := keys.Sequence(store.Products, s, count, store.Seed)
		b, err := json.Marshal(seq)
		if err != nil {
			panic(err)
		}
		p := filepath.Join(dir, "s"+strings.ReplaceAll(arg, ".", "")+".json")
		if err := os.WriteFile(p, b, 0o644); err != nil { //nolint:gosec // benchmark fixture
			panic(err)
		}
		fmt.Printf("%s: %d keys, skew %s\n", p, len(seq), arg)
	}
}
