package eval

import "math"

const (
	// The normal quantile of a two-sided 95% interval.
	zInterval = 1.96
	// The normal quantile of 80% power.
	zPower = 0.8416
)

// The cases, not the trials, are the sample.
type Paired struct {
	N int
	// Second run minus first.
	Mean                float64
	SE                  float64
	Low, High           float64
	MDD                 float64
	Better, Worse, Same int
}

func (p Paired) Detected() bool { return p.N >= 2 && (p.Low > 0 || p.High < 0) }

const rateTolerance = 1e-9

// With fewer than two cases there is no standard error, so the interval is left at the mean.
func PairedDifferences(first, second []float64) Paired {
	n := min(len(first), len(second))
	p := Paired{N: n}
	if n == 0 {
		return p
	}
	diffs := make([]float64, n)
	var sum float64
	for i := range diffs {
		diffs[i] = second[i] - first[i]
		sum += diffs[i]
		switch {
		case diffs[i] > rateTolerance:
			p.Better++
		case diffs[i] < -rateTolerance:
			p.Worse++
		default:
			p.Same++
		}
	}
	p.Mean = sum / float64(n)
	p.Low, p.High = p.Mean, p.Mean
	if n < 2 {
		return p
	}
	var squares float64
	for _, d := range diffs {
		squares += (d - p.Mean) * (d - p.Mean)
	}
	p.SE = math.Sqrt(squares/float64(n-1)) / math.Sqrt(float64(n))
	p.Low, p.High = p.Mean-zInterval*p.SE, p.Mean+zInterval*p.SE
	p.MDD = (zInterval + zPower) * p.SE
	return p
}
