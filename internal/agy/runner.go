package agy

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

var effortSuffixRe = regexp.MustCompile(`(?i)-(low|medium|high|xhigh|max)$`)

// RunOptions configures a single `agy -p` invocation.
type RunOptions struct {
	Prompt         string
	Cwd            string
	ConversationID string
	ContinueLast   bool
	Model          string
	Effort         string
	Mode           string
	Sandbox        bool
	Timeout        time.Duration
}

// Usage captures token counts reported by agy when available.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Result represents the final outcome of an `agy -p` run.
type Result struct {
	ConversationID string
	Status         string
	Response       string
	Reasoning      string
	Error          string
	Usage          Usage
}

// StreamEvent represents an incremental event emitted during a run.
type StreamEvent struct {
	Delta          string
	ReasoningDelta string
}

// QuotaWindow represents a single quota limit returned by `agy usage`.
type QuotaWindow struct {
	Group            string `json:"group"`
	Label            string `json:"label"`
	RemainingPercent int    `json:"remaining_percent"`
	ResetAt          string `json:"reset_at,omitempty"`
}

// Runner abstracts `agy` CLI execution for testing.
type Runner interface {
	Run(ctx context.Context, opts RunOptions, onEvent func(StreamEvent)) (Result, error)
	Models(ctx context.Context) ([]string, error)
	Usage(ctx context.Context) ([]QuotaWindow, string, error)
}

// CLIRunner executes the local `agy` binary using persistent stream-json workers per conversation.
type CLIRunner struct {
	Bin string

	poolOnce sync.Once
	pool     *workerPool
}

func (r *CLIRunner) getPool() *workerPool {
	r.poolOnce.Do(func() {
		r.pool = newWorkerPool(defaultMaxWarmWorkers, defaultWorkerIdleTTL)
	})
	return r.pool
}

// Close terminates all pooled warm `agy` worker processes.
func (r *CLIRunner) Close() {
	if r.pool != nil {
		r.pool.closeAll()
	}
}

// BuildArgs constructs the CLI argument list for `agy -p`.
func BuildArgs(opts RunOptions) []string {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	args := []string{
		"-p", opts.Prompt,
		"--output-format", "stream-json",
		"--print-timeout", timeout.String(),
	}

	if opts.ConversationID != "" {
		args = append(args, "--conversation", opts.ConversationID)
	} else if opts.ContinueLast {
		args = append(args, "--continue")
	}

	if opts.Model != "" && opts.Model != "auto" && opts.Model != "agy" {
		args = append(args, "--model", opts.Model)
	}
	if opts.Effort != "" && !effortSuffixRe.MatchString(opts.Model) {
		args = append(args, "--effort", opts.Effort)
	}

	if opts.Sandbox || opts.Mode == "sandbox" {
		args = append(args, "--sandbox")
	} else if opts.Mode != "" {
		args = append(args, "--mode", opts.Mode)
	}

	return args
}

// Run executes a turn via a persistent `agy --input-format stream-json` worker,
// reusing warm processes across turns of the same conversation and config.
func (r *CLIRunner) Run(ctx context.Context, opts RunOptions, onEvent func(StreamEvent)) (Result, error) {
	bin := r.Bin
	if bin == "" {
		bin = "agy"
	}

	spec := workerSpec{
		cwd:     opts.Cwd,
		model:   opts.Model,
		effort:  opts.Effort,
		mode:    opts.Mode,
		sandbox: opts.Sandbox,
	}
	pool := r.getPool()

	for attempt := 0; attempt < 2; attempt++ {
		var w *warmWorker
		reused := false
		if attempt == 0 && opts.ConversationID != "" {
			if existing := pool.take(opts.ConversationID, spec); existing != nil {
				w = existing
				reused = true
			}
		}
		if w == nil {
			started, err := startWarmWorker(bin, opts, spec)
			if err != nil {
				return Result{}, err
			}
			w = started
		}

		res, err := w.runTurn(ctx, opts.Prompt, opts.Timeout, onEvent)
		if err != nil {
			w.close()
			// If a reused idle worker died before accepting input, retry once with a fresh worker.
			if reused && attempt == 0 && ctx.Err() == nil && strings.Contains(err.Error(), "stdin:") {
				continue
			}
			return res, err
		}

		convID := res.ConversationID
		if convID == "" {
			convID = w.convID
		}
		if convID != "" && !w.dead {
			pool.put(convID, w)
		} else {
			w.close()
		}
		return res, nil
	}

	return Result{}, fmt.Errorf("failed to execute %s turn", bin)
}

// Models queries `agy models` and returns deduplicated base model identifiers.
func (r *CLIRunner) Models(ctx context.Context) ([]string, error) {
	bin := r.Bin
	if bin == "" {
		bin = "agy"
	}
	cmd := exec.CommandContext(ctx, bin, "models")
	out, err := cmd.Output()
	models := []string{}
	seen := map[string]bool{}
	if err != nil {
		return models, nil
	}

	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) == 0 {
			continue
		}
		candidate := fields[0]
		if strings.HasPrefix(candidate, "-") || strings.EqualFold(candidate, "MODEL") || strings.EqualFold(candidate, "SLUG") {
			continue
		}
		if strings.HasPrefix(strings.ToLower(candidate), "gemini-pro-orchestrator") {
			continue
		}
		base := effortSuffixRe.ReplaceAllString(candidate, "")
		if base == "" {
			base = candidate
		}
		if !seen[base] {
			seen[base] = true
			models = append(models, base)
		}
	}
	return models, nil
}

// Usage queries `agy usage` and returns parsed quota windows plus raw text.
func (r *CLIRunner) Usage(ctx context.Context) ([]QuotaWindow, string, error) {
	bin := r.Bin
	if bin == "" {
		bin = "agy"
	}
	cmd := exec.CommandContext(ctx, bin, "usage")
	out, err := cmd.Output()
	if err != nil {
		return nil, "", fmt.Errorf("run %s usage: %w", bin, err)
	}
	raw := strings.TrimSpace(string(out))
	var windows []QuotaWindow
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 3 {
			continue
		}
		pctStr := strings.TrimSuffix(strings.TrimSpace(parts[2]), "%")
		var pct int
		if _, scanErr := fmt.Sscanf(pctStr, "%d", &pct); scanErr != nil {
			continue
		}
		w := QuotaWindow{
			Group:            strings.TrimSpace(parts[0]),
			Label:            strings.TrimSpace(parts[1]),
			RemainingPercent: pct,
		}
		if len(parts) >= 4 {
			w.ResetAt = strings.TrimSpace(parts[3])
		}
		windows = append(windows, w)
	}
	return windows, raw, nil
}

type rawResult struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Response       string `json:"response"`
	Error          string `json:"error"`
	Usage          struct {
		InputTokens      int `json:"input_tokens"`
		OutputTokens     int `json:"output_tokens"`
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
		TotalTokens      int `json:"total_tokens"`
	} `json:"usage"`
}

func (r rawResult) toResult() Result {
	prompt := r.Usage.PromptTokens
	if prompt == 0 {
		prompt = r.Usage.InputTokens
	}
	completion := r.Usage.CompletionTokens
	if completion == 0 {
		completion = r.Usage.OutputTokens
	}
	total := r.Usage.TotalTokens
	if total == 0 {
		total = prompt + completion
	}
	return Result{
		ConversationID: r.ConversationID,
		Status:         r.Status,
		Response:       r.Response,
		Error:          r.Error,
		Usage: Usage{
			PromptTokens:     prompt,
			CompletionTokens: completion,
			TotalTokens:      total,
		},
	}
}
