package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	defaultMaxWarmWorkers = 8
	defaultWorkerIdleTTL  = 15 * time.Minute
)

type workerSpec struct {
	cwd     string
	model   string
	effort  string
	mode    string
	sandbox bool
}

type streamInput struct {
	Event   string            `json:"event"`
	Message streamInputPrompt `json:"message"`
}

type streamInputPrompt struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type warmWorker struct {
	bin      string
	spec     workerSpec
	convID   string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	scanner  *bufio.Scanner
	stderr   *syncBuffer
	lastUsed time.Time
	dead     bool
	closeErr error
	once     sync.Once
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// BuildStreamArgs constructs CLI args for a persistent `--input-format stream-json` process.
func BuildStreamArgs(opts RunOptions) []string {
	args := []string{
		"--input-format", "stream-json",
		"--output-format", "stream-json",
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

func startWarmWorker(bin string, opts RunOptions, spec workerSpec) (*warmWorker, error) {
	cmd := exec.Command(bin, BuildStreamArgs(opts)...)
	if opts.Cwd != "" {
		cmd.Dir = opts.Cwd
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("stdout pipe: %w", err)
	}
	stderr := &syncBuffer{}
	cmd.Stderr = stderr

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("start %s: %w", bin, err)
	}

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 16*1024*1024)

	return &warmWorker{
		bin:      bin,
		spec:     spec,
		convID:   opts.ConversationID,
		cmd:      cmd,
		stdin:    stdin,
		scanner:  scanner,
		stderr:   stderr,
		lastUsed: time.Now(),
	}, nil
}

func (w *warmWorker) close() {
	w.once.Do(func() {
		w.dead = true
		_ = w.stdin.Close()
		if w.cmd.Process != nil {
			_ = w.cmd.Process.Kill()
		}
		w.closeErr = w.cmd.Wait()
	})
}

func (w *warmWorker) runTurn(ctx context.Context, prompt string, timeout time.Duration, onEvent func(StreamEvent)) (Result, error) {
	turnCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		turnCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	stopWatch := make(chan struct{})
	defer close(stopWatch)
	go func() {
		select {
		case <-turnCtx.Done():
			w.close()
		case <-stopWatch:
		}
	}()

	payload, err := json.Marshal(streamInput{
		Event: "user",
		Message: streamInputPrompt{
			Role:    "user",
			Content: prompt,
		},
	})
	if err != nil {
		w.close()
		return Result{}, fmt.Errorf("marshal stream input: %w", err)
	}
	payload = append(payload, '\n')
	if _, err := w.stdin.Write(payload); err != nil {
		w.dead = true
		if turnCtx.Err() != nil {
			w.close()
			return Result{}, turnCtx.Err()
		}
		return Result{}, fmt.Errorf("write %s stdin: %w", w.bin, err)
	}

	start := time.Now()
	log.Printf("agy turn start: conv=%s model=%s effort=%s mode=%s prompt_len=%d",
		w.convID, w.spec.model, w.spec.effort, w.spec.mode, len(prompt))

	var final *Result
	var rawLines []string
	var stepSummary []string
	var streamed strings.Builder
	var reasoning strings.Builder
	sawEOF := true

	for w.scanner.Scan() {
		line := strings.TrimSpace(w.scanner.Text())
		if line == "" {
			continue
		}
		rawLines = append(rawLines, line)

		var envelope struct {
			Event      string `json:"event"`
			Delta      string `json:"delta"`
			Text       string `json:"text"`
			StepUpdate *struct {
				StepType        string  `json:"step_type"`
				State           string  `json:"state"`
				TextDelta       string  `json:"text_delta"`
				Delta           string  `json:"delta"`
				Text            string  `json:"text"`
				ThinkingDelta   string  `json:"thinking_delta"`
				ReasoningDelta  string  `json:"reasoning_delta"`
				ToolName        string  `json:"tool_name"`
				DurationSeconds float64 `json:"duration_seconds"`
				ToolInfo        *struct {
					Name       string         `json:"name"`
					Parameters map[string]any `json:"parameters"`
				} `json:"tool_info"`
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
		case "init":
			if envelope.ConversationID != "" {
				w.convID = envelope.ConversationID
			}
		case "result":
			var res rawResult
			if len(envelope.Result) > 0 && json.Unmarshal(envelope.Result, &res) == nil {
				r := res.toResult()
				final = &r
				sawEOF = false
			}
		case "step_update":
			if envelope.StepUpdate != nil {
				su := envelope.StepUpdate
				if su.StepType != "" {
					stepSummary = append(stepSummary, su.StepType+":"+su.State)
				}
				if rDelta := firstNonEmptyStr(su.ThinkingDelta, su.ReasoningDelta); rDelta != "" {
					reasoning.WriteString(rDelta)
					if onEvent != nil {
						onEvent(StreamEvent{ReasoningDelta: rDelta})
					}
				}
				if su.StepType == "tool" {
					if line := formatToolStep(su.State, su.ToolName, su.DurationSeconds, su.ToolInfo); line != "" {
						reasoning.WriteString(line)
						if onEvent != nil {
							onEvent(StreamEvent{ReasoningDelta: line})
						}
					}
				}
			}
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
			if delta != "" {
				streamed.WriteString(delta)
				if onEvent != nil {
					onEvent(StreamEvent{Delta: delta})
				}
			}
		default:
			if envelope.Status != "" && envelope.ConversationID != "" {
				final = &Result{
					ConversationID: envelope.ConversationID,
					Status:         envelope.Status,
					Response:       envelope.Response,
					Error:          envelope.Error,
				}
				sawEOF = false
			}
		}

		if final != nil {
			break
		}
	}

	dur := time.Since(start).Round(time.Millisecond)

	if turnCtx.Err() != nil {
		w.close()
		log.Printf("agy turn aborted: conv=%s dur=%s err=%v", w.convID, dur, turnCtx.Err())
		return Result{}, turnCtx.Err()
	}

	if scanErr := w.scanner.Err(); scanErr != nil {
		w.close()
		log.Printf("agy turn scan error: conv=%s dur=%s err=%v", w.convID, dur, scanErr)
		return Result{}, fmt.Errorf("read %s stdout: %w", w.bin, scanErr)
	}

	if sawEOF {
		w.close()
		if w.closeErr != nil {
			msg := strings.TrimSpace(w.stderr.String())
			if msg == "" && len(rawLines) > 0 {
				msg = strings.Join(rawLines, "\n")
			}
			if msg == "" {
				msg = w.closeErr.Error()
			}
			log.Printf("agy turn eof error: conv=%s dur=%s err=%q", w.convID, dur, truncateStr(msg, 300))
			return Result{}, errors.New(msg)
		}
	}

	if final == nil {
		w.close()
		msg := strings.TrimSpace(w.stderr.String())
		if msg == "" {
			msg = "agy completed without a result event"
		}
		log.Printf("agy turn missing result: conv=%s dur=%s lines=%d err=%q", w.convID, dur, len(rawLines), truncateStr(msg, 300))
		return Result{}, errors.New(msg)
	}

	if final.ConversationID != "" {
		w.convID = final.ConversationID
	}
	final.Reasoning = reasoning.String()

	if final.Status != "SUCCESS" {
		w.close()
		errMsg := final.Error
		if errMsg == "" {
			errMsg = final.Response
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("agy status=%s", final.Status)
		}
		log.Printf("agy turn failed: conv=%s status=%s dur=%s in=%d out=%d err=%q",
			w.convID, final.Status, dur, final.Usage.PromptTokens, final.Usage.CompletionTokens, truncateStr(errMsg, 300))
		return *final, errors.New(errMsg)
	}

	if streamed.Len() == 0 && strings.TrimSpace(final.Response) == "" {
		lastLine := ""
		if len(rawLines) > 0 {
			lastLine = truncateStr(rawLines[len(rawLines)-1], 300)
		}
		log.Printf("agy turn empty SUCCESS: conv=%s dur=%s in=%d out=%d steps=%v reasoning_len=%d last_event=%q stderr=%q",
			w.convID, dur, final.Usage.PromptTokens, final.Usage.CompletionTokens, stepSummary, reasoning.Len(), lastLine, truncateStr(strings.TrimSpace(w.stderr.String()), 200))
		return *final, errors.New("agy returned empty response (status=SUCCESS)")
	}

	w.lastUsed = time.Now()

	if streamed.Len() == 0 && final.Response != "" && onEvent != nil {
		onEvent(StreamEvent{Delta: final.Response})
	}

	contentLen := streamed.Len()
	if contentLen == 0 {
		contentLen = len(final.Response)
	}
	log.Printf("agy turn done: conv=%s dur=%s in=%d out=%d content_len=%d reasoning_len=%d steps=%d",
		w.convID, dur, final.Usage.PromptTokens, final.Usage.CompletionTokens, contentLen, reasoning.Len(), len(stepSummary))

	return *final, nil
}

type workerPool struct {
	mu         sync.Mutex
	workers    map[string]*warmWorker
	maxWorkers int
	idleTTL    time.Duration
}

func newWorkerPool(maxWorkers int, idleTTL time.Duration) *workerPool {
	if maxWorkers <= 0 {
		maxWorkers = defaultMaxWarmWorkers
	}
	if idleTTL <= 0 {
		idleTTL = defaultWorkerIdleTTL
	}
	return &workerPool{
		workers:    make(map[string]*warmWorker),
		maxWorkers: maxWorkers,
		idleTTL:    idleTTL,
	}
}

func (p *workerPool) take(convID string, spec workerSpec) *warmWorker {
	if convID == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	p.evictExpiredLocked(time.Now())

	w, ok := p.workers[convID]
	if !ok {
		return nil
	}
	delete(p.workers, convID)
	if w.dead || w.spec != spec {
		go w.close()
		return nil
	}
	return w
}

func (p *workerPool) put(convID string, w *warmWorker) {
	if convID == "" || w == nil || w.dead {
		if w != nil {
			go w.close()
		}
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	p.evictExpiredLocked(now)

	if prev, exists := p.workers[convID]; exists && prev != w {
		go prev.close()
	}
	w.lastUsed = now
	p.workers[convID] = w

	for len(p.workers) > p.maxWorkers {
		var oldestID string
		var oldest *warmWorker
		for id, cand := range p.workers {
			if oldest == nil || cand.lastUsed.Before(oldest.lastUsed) {
				oldestID = id
				oldest = cand
			}
		}
		if oldest == nil {
			break
		}
		delete(p.workers, oldestID)
		go oldest.close()
	}
}

func (p *workerPool) evictExpiredLocked(now time.Time) {
	for id, w := range p.workers {
		if w.dead || now.Sub(w.lastUsed) > p.idleTTL {
			delete(p.workers, id)
			go w.close()
		}
	}
}

func (p *workerPool) closeAll() {
	p.mu.Lock()
	toClose := make([]*warmWorker, 0, len(p.workers))
	for id, w := range p.workers {
		delete(p.workers, id)
		toClose = append(toClose, w)
	}
	p.mu.Unlock()

	for _, w := range toClose {
		w.close()
	}
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	if max <= 3 {
		return s[:max]
	}
	return s[:max-3] + "..."
}

func formatToolStep(state, toolName string, durationSec float64, info *struct {
	Name       string         `json:"name"`
	Parameters map[string]any `json:"parameters"`
}) string {
	name := toolName
	if name == "" && info != nil {
		name = info.Name
	}
	if name == "" {
		return ""
	}
	switch state {
	case "ACTIVE":
		summary := ""
		if info != nil && len(info.Parameters) > 0 {
			for _, k := range []string{"CommandLine", "Path", "AbsolutePath", "Query", "Url", "SearchPath", "TargetFile", "command", "path", "query", "url"} {
				if v, ok := info.Parameters[k]; ok {
					if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
						summary = truncateStr(strings.TrimSpace(s), 80)
						break
					}
				}
			}
		}
		if summary != "" {
			return fmt.Sprintf("→ %s: %s\n", name, summary)
		}
		return fmt.Sprintf("→ %s\n", name)
	case "DONE":
		if durationSec > 0 {
			return fmt.Sprintf("✓ %s (%.1fs)\n", name, durationSec)
		}
		return fmt.Sprintf("✓ %s\n", name)
	default:
		return ""
	}
}
