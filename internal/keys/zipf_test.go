package keys

import (
	"math"
	"testing"
)

const n = 100_000

// The sampler must stay inside the keyspace for every exponent, including the
// s==1 singularity and the endpoints of the uniform deviate.
func TestAtStaysInRange(t *testing.T) {
	for _, s := range []float64{0, 0.6, 1.0, 1.2, 2.0} {
		z := NewSampler(n, s)
		for _, u := range []float64{0, 1e-12, 0.5, 1 - 1e-12, math.Nextafter(1, 0)} {
			if id := z.At(u); id < 1 || id > n {
				t.Fatalf("s=%v u=%v: id %d out of [1,%d]", s, u, id, n)
			}
		}
	}
}

// s=0 must be uniform: the median draw sits near the middle of the keyspace.
func TestUniformAtZero(t *testing.T) {
	if got := NewSampler(n, 0).At(0.5); got < n/2-2 || got > n/2+2 {
		t.Fatalf("s=0 median id = %d, want ~%d", got, n/2)
	}
}

// Skew must be monotone: more skew, more mass on the hottest 1% of keys.
func TestSkewIsMonotone(t *testing.T) {
	prev := -1.0
	for _, s := range []float64{0, 0.6, 0.8, 1.0, 1.2, 1.5, 2.0} {
		seq := Sequence(n, s, 200_000, 20260825)
		hot := 0
		for _, id := range seq {
			if id <= n/100 {
				hot++
			}
		}
		f := float64(hot) / float64(len(seq))
		if f <= prev {
			t.Fatalf("s=%v: hot-1%% share %.4f did not increase over %.4f", s, f, prev)
		}
		prev = f
	}
}

// Same seed, same stream: the arms of a comparison must see identical keys.
func TestSequenceIsDeterministic(t *testing.T) {
	a := Sequence(n, 1.0, 5000, 20260825)
	b := Sequence(n, 1.0, 5000, 20260825)
	for i := range a {
		if a[i] != b[i] {
			t.Fatalf("index %d: %d != %d", i, a[i], b[i])
		}
	}
}
