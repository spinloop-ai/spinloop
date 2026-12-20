package metrics

import (
	"math"
	"regexp"
	"strconv"
)

// promptProgressDialects decode an engine's prompt-processing log line into
// the engine-neutral fraction complete: how far through the prompt the
// engine is, 0 to 1. Each entry answers only for its own dialect's line
// shape, and the first that yields a usable fraction wins — so a new
// engine joins by adding a dialect here, and nothing downstream of the
// parse ever names one. llama.cpp's print_timing line is the first:
//
//	1.08.472.381 I slot print_timing: id  0 | task 1 | prompt processing, n_tokens =   2048, progress = 0.03, t =  41.95 s / 48.82 tokens per second
//
// The marker and the figure are both required: the fraction is the
// engine's own answer, and a `progress` label on any other kind of line
// is not it.
var promptProgressDialects = []struct {
	name string
	re   *regexp.Regexp
}{
	{"llama.cpp", regexp.MustCompile(`\bprompt processing\b.*\bprogress\s*=\s*([0-9]+(?:\.[0-9]+)?)`)},
}

// ParsePromptProgress extracts the fraction of a prompt an engine has
// processed, from one captured output line, reporting whether the line
// carried one. llama.cpp's print_timing lines carry it today; an engine
// that prints no such line simply never yields a progress — the absent
// stat, not a zero. A figure outside the range 0 to 1 is no fraction at
// all, and yields nothing.
func ParsePromptProgress(line string) (float64, bool) {
	for _, d := range promptProgressDialects {
		m := d.re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		v, err := strconv.ParseFloat(m[1], 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
			continue
		}
		return v, true
	}
	return 0, false
}
