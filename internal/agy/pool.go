package agy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	var final *Result
	var rawLines []string
	var streamed strings.Builder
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
				sawEOF = false
			}
		}

		if final != nil {
			break
		}
	}

	if turnCtx.Err() != nil {
		w.close()
		return Result{}, turnCtx.Err()
	}

	if scanErr := w.scanner.Err(); scanErr != nil {
		w.close()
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
			return Result{}, errors.New(msg)
		}
	}

	if final == nil {
		w.close()
		msg := strings.TrimSpace(w.stderr.String())
		if msg == "" {
			msg = "agy completed without a result event"
		}
		return Result{}, errors.New(msg)
	}

	if final.Status != "SUCCESS" {
		w.close()
		errMsg := final.Error
		if errMsg == "" {
			errMsg = final.Response
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("agy status=%s", final.Status)
		}
		return *final, errors.New(errMsg)
	}

	if final.ConversationID != "" {
		w.convID = final.ConversationID
	}
	w.lastUsed = time.Now()

	if streamed.Len() == 0 && final.Response != "" && onEvent != nil {
		onEvent(StreamEvent{Delta: final.Response})
	}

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
