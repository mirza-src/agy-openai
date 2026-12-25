package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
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
	Error          string
	Usage          Usage
}

// StreamEvent represents an incremental event emitted during a run.
type StreamEvent struct {
	Delta string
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

// CLIRunner executes the local `agy` binary.
type CLIRunner struct {
	Bin string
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

// Run executes `agy` and streams NDJSON events until the terminal result event.
func (r *CLIRunner) Run(ctx context.Context, opts RunOptions, onEvent func(StreamEvent)) (Result, error) {
	bin := r.Bin
	if bin == "" {
		bin = "agy"
	}

	cmd := exec.CommandContext(ctx, bin, BuildArgs(opts)...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return Result{}, fmt.Errorf("stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return Result{}, fmt.Errorf("start %s: %w", bin, err)
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)

	var final *Result
	var rawLines []string
	var streamed strings.Builder

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		rawLines = append(rawLines, line)

		var envelope struct {
			Event      string `json:"event"`
			Delta      string `json:"delta"`
			Text       string `json:"text"`
			StepUpdate *struct {
				TextDelta string `json:"text_delta"`
				Delta     string `json:"delta"`
				Text      string `json:"text"`
			} `json:"step_update"`
			Result json.RawMessage `json:"result"`
			// Flat fallback fields
			ConversationID string `json:"conversation_id"`
			Status         string `json:"status"`
			Response       string `json:"response"`
			Error          string `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &envelope); err != nil {
			continue
		}

		switch envelope.Event {
		case "result":
			var res rawResult
			if len(envelope.Result) > 0 && json.Unmarshal(envelope.Result, &res) == nil {
				r := res.toResult()
				final = &r
			}
		case "step_update":
			delta := envelope.Delta
			if delta == "" {
				delta = envelope.Text
			}
			if delta == "" && envelope.StepUpdate != nil {
				switch {
				case envelope.StepUpdate.TextDelta != "":
					delta = envelope.StepUpdate.TextDelta
				case envelope.StepUpdate.Delta != "":
					delta = envelope.StepUpdate.Delta
				default:
					delta = envelope.StepUpdate.Text
				}
			}
			if delta != "" && onEvent != nil {
				streamed.WriteString(delta)
				onEvent(StreamEvent{Delta: delta})
			}
		default:
			if envelope.Status != "" && envelope.ConversationID != "" {
				final = &Result{
					ConversationID: envelope.ConversationID,
					Status:         envelope.Status,
					Response:       envelope.Response,
					Error:          envelope.Error,
				}
			}
		}
	}

	if scanErr := scanner.Err(); scanErr != nil {
		_ = cmd.Wait()
		return Result{}, fmt.Errorf("read %s stdout: %w", bin, scanErr)
	}

	waitErr := cmd.Wait()
	if waitErr != nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" && len(rawLines) > 0 {
			msg = strings.Join(rawLines, "\n")
		}
		if msg == "" {
			msg = waitErr.Error()
		}
		return Result{}, errors.New(msg)
	}

	if final == nil {
		msg := strings.TrimSpace(stderrBuf.String())
		if msg == "" {
			msg = "agy completed without a result event"
		}
		return Result{}, errors.New(msg)
	}

	if final.Status != "SUCCESS" {
		errMsg := final.Error
		if errMsg == "" {
			errMsg = final.Response
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("agy status=%s", final.Status)
		}
		return *final, errors.New(errMsg)
	}

	// If no incremental deltas were emitted, emit the full response once.
	if streamed.Len() == 0 && final.Response != "" && onEvent != nil {
		onEvent(StreamEvent{Delta: final.Response})
	}

	return *final, nil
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
