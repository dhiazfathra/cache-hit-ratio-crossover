// Package keys draws the request key stream.
//
// Keys are drawn from the inverse CDF of the continuous power law x^-s on
// [1, N], floored to an integer id. At s=0 that is exactly uniform; as s grows
// the mass concentrates on the low ids. This is a Zipf-LIKE distribution, not
// the exact discrete zeta distribution: the continuous form has a closed-form
// inverse CDF, so a key costs one Pow and no 100k-entry lookup table, and the
// quantity this experiment reports is the MEASURED hit ratio rather than the
// analytic one, so the difference between the two families is immaterial.
//
// What the keyspace does NOT represent is stated in the README: there is no
// temporal drift (the popularity ranking is fixed for the whole run), no
// correlation between neighbouring ids, and no burstiness beyond what an
// independent draw per arrival produces.
package keys

import (
	"math"
	"math/rand/v2"
)

// Sampler maps a uniform deviate to a key id in [1, N].
type Sampler struct {
	n    int
	s    float64
	norm float64
}

// NewSampler builds a sampler over ids [1, n] with power-law exponent s >= 0.
func NewSampler(n int, s float64) *Sampler {
	return &Sampler{n: n, s: s, norm: math.Pow(float64(n), 1-s)}
}

// At maps u in [0,1) to a key id in [1, n].
func (z *Sampler) At(u float64) int {
	var x float64
	if math.Abs(1-z.s) < 1e-12 {
		// s == 1 is the removable singularity of the general form.
		x = math.Pow(float64(z.n), u)
	} else {
		x = math.Pow(1-u+u*z.norm, 1/(1-z.s))
	}
	id := int(x)
	if id < 1 {
		id = 1
	}
	if id > z.n {
		id = z.n
	}
	return id
}

// Sequence returns count ids drawn from the sampler with a fixed seed, so the
// arms of a comparison are driven by the byte-identical key stream.
func Sequence(n int, s float64, count int, seed uint64) []int {
	z := NewSampler(n, s)
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	out := make([]int, count)
	for i := range out {
		out[i] = z.At(r.Float64())
	}
	return out
}
