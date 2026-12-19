package metrics

import "testing"

func TestParsePromptProgress(t *testing.T) {
	cases := []struct {
		name  string
		line  string
		want  float64
		found bool
	}{
		{
			name:  "llama.cpp prompt-processing line reads its fraction",
			line:  "1.08.472.381 I slot print_timing: id  0 | task 1 | prompt processing, n_tokens =   2048, progress = 0.03, t =  41.95 s / 48.82 tokens per second",
			want:  0.03,
			found: true,
		},
		{
			name:  "a later line reads its own fraction",
			line:  "8.16.321.213 I slot print_timing: id  0 | task 1 | prompt processing, n_tokens =  14012, progress = 0.22, t = 477.60 s / 29.34 tokens per second",
			want:  0.22,
			found: true,
		},
		{
			name:  "zero is the start of a prompt, not the absence",
			line:  "slot print_timing: id  0 | task 1 | prompt processing, n_tokens = 0, progress = 0.00, t = 0.00 s / 0.00 tokens per second",
			want:  0,
			found: true,
		},
		{
			name:  "one is the end of a prompt",
			line:  "slot print_timing: id  0 | task 1 | prompt processing, n_tokens = 68267, progress = 1.00, t = 1300.00 s / 52.51 tokens per second",
			want:  1,
			found: true,
		},
		{
			name: "a generation timing line carries no progress",
			line: "slot print_timing: id  0 | task 326 | n_gen =   9438, tg =   3.87 t/s, tg_3s =   5.29 t/s",
		},
		{
			name: "a progress label without the prompt-processing marker is not the figure",
			line: "slot print_timing: id  0 | task 3 | progress = 0.50",
		},
		{
			name: "a progress above one is no fraction",
			line: "slot print_timing: id  0 | task 1 | prompt processing, progress = 1.50",
		},
		{
			name: "an unrelated line carries no progress",
			line: "registering model 'Qwen3.6-27B'",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ok := ParsePromptProgress(c.line)
			if ok != c.found {
				t.Fatalf("found = %v, want %v for %q", ok, c.found, c.line)
			}
			if ok && got != c.want {
				t.Errorf("progress = %v, want %v", got, c.want)
			}
		})
	}
}
