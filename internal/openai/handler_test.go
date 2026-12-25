package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mirza-src/agy-openai/internal/agy"
	"github.com/mirza-src/agy-openai/internal/config"
	"github.com/mirza-src/agy-openai/internal/session"
)

type mockRunner struct {
	calls           []agy.RunOptions
	result          agy.Result
	err             error
	deltas          []string
	reasoningDeltas []string
	delay           time.Duration
}

func (m *mockRunner) Run(_ context.Context, opts agy.RunOptions, onEvent func(agy.StreamEvent)) (agy.Result, error) {
	m.calls = append(m.calls, opts)
	if m.delay > 0 {
		time.Sleep(m.delay)
	}
	if m.err != nil {
		return agy.Result{}, m.err
	}
	if onEvent != nil {
		for _, rd := range m.reasoningDeltas {
			onEvent(agy.StreamEvent{ReasoningDelta: rd})
		}
		if len(m.deltas) > 0 {
			for _, d := range m.deltas {
				onEvent(agy.StreamEvent{Delta: d})
			}
		} else if m.result.Response != "" {
			onEvent(agy.StreamEvent{Delta: m.result.Response})
		}
	}
	return m.result, nil
}

func (m *mockRunner) Models(_ context.Context) ([]string, error) {
	return []string{"auto", "gemini-4-neon"}, nil
}

func (m *mockRunner) Usage(_ context.Context) ([]agy.QuotaWindow, string, error) {
	return []agy.QuotaWindow{
		{Group: "Gemini Models", Label: "Weekly Limit Remaining", RemainingPercent: 95, ResetAt: "2026-12-28T18:46:35Z"},
	}, "Gemini Models\tWeekly Limit Remaining\t95%\t2026-12-28T18:46:35Z", nil
}

func TestChatCompletionsSessionPersistence(t *testing.T) {
	stateDir := t.TempDir()
	cwd := t.TempDir()
	runner := &mockRunner{
		result: agy.Result{
			ConversationID: "conv-123",
			Status:         "SUCCESS",
			Response:       "Hello from agy!",
		},
	}
	h := NewHandler(config.Config{DefaultCwd: cwd, Mode: "auto"}, session.NewStore(stateDir), runner)

	// Turn 1: fresh session
	body := `{"model":"auto","user":"chat-1","messages":[{"role":"user","content":"Hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var resp ChatCompletionResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Choices[0].Message.Content != "Hello from agy!" {
		t.Fatalf("unexpected content: %q", resp.Choices[0].Message.Content)
	}
	if runner.calls[0].ConversationID != "" {
		t.Fatalf("expected empty conversation_id on first turn, got %q", runner.calls[0].ConversationID)
	}

	// Turn 2: should reuse conv-123
	req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)

	if runner.calls[1].ConversationID != "conv-123" {
		t.Fatalf("expected conv-123 on follow-up turn, got %q", runner.calls[1].ConversationID)
	}
}

func TestChatCompletionsSessionResets(t *testing.T) {
	stateDir := t.TempDir()
	cwd := t.TempDir()
	runner := &mockRunner{
		result: agy.Result{
			ConversationID: "conv-1",
			Status:         "SUCCESS",
			Response:       "ok",
		},
	}
	h := NewHandler(config.Config{DefaultCwd: cwd, Mode: "auto"}, session.NewStore(stateDir), runner)

	post := func(msg string, headers map[string]string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"model":    "auto",
			"user":     "u1",
			"messages": []map[string]string{{"role": "user", "content": msg}},
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewReader(body))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Seed session
	post("first", nil)
	if len(runner.calls) != 1 || runner.calls[0].ConversationID != "" {
		t.Fatalf("unexpected call 0: %+v", runner.calls)
	}

	// /new resets directly without calling runner
	rec := post("/new", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Started a new Antigravity session.") {
		t.Fatalf("unexpected /new response: %d %s", rec.Code, rec.Body.String())
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected /new not to invoke runner, got %d calls", len(runner.calls))
	}

	// Follow-up starts fresh
	post("after new", nil)
	if runner.calls[1].ConversationID != "" {
		t.Fatalf("expected empty conversation_id after /new, got %q", runner.calls[1].ConversationID)
	}

	// /reset also resets directly
	rec = post("/reset", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Started a new Antigravity session.") {
		t.Fatalf("unexpected /reset response: %d %s", rec.Code, rec.Body.String())
	}

	// /new <prompt> resets and sends the stripped prompt
	post("/new start fresh task", nil)
	if runner.calls[2].ConversationID != "" || runner.calls[2].Prompt != "start fresh task" {
		t.Fatalf("unexpected /new <prompt> call: %+v", runner.calls[2])
	}

	// X-Agy-New: true resets and invokes runner with empty conversation_id
	post("header reset", map[string]string{"X-Agy-New": "true"})
	if runner.calls[3].ConversationID != "" {
		t.Fatalf("expected empty conversation_id with X-Agy-New, got %q", runner.calls[3].ConversationID)
	}
}

func TestChatCompletionsHeadersAndCwdSwitching(t *testing.T) {
	stateDir := t.TempDir()
	cwd1 := t.TempDir()
	cwd2 := t.TempDir()
	runner := &mockRunner{
		result: agy.Result{
			ConversationID: "conv-a",
			Status:         "SUCCESS",
			Response:       "ok",
		},
	}
	h := NewHandler(config.Config{DefaultCwd: cwd1, Mode: "auto"}, session.NewStore(stateDir), runner)

	doReq := func(headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","user":"ws-user","messages":[{"role":"user","content":"ping"}]}`))
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Invalid cwd returns 400
	bad := doReq(map[string]string{"X-Agy-Cwd": "/nonexistent-dir-agy-openai-test"})
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid cwd, got %d", bad.Code)
	}

	// Establish session in cwd1
	if rec := doReq(map[string]string{"X-Agy-Cwd": cwd1}); rec.Code != http.StatusOK {
		t.Fatalf("cwd1 failed: %d %s", rec.Code, rec.Body.String())
	}

	// Switching to cwd2 clears conversation_id
	if rec := doReq(map[string]string{"X-Agy-Cwd": cwd2}); rec.Code != http.StatusOK {
		t.Fatalf("cwd2 failed: %d %s", rec.Code, rec.Body.String())
	}
	if runner.calls[1].Cwd != cwd2 || runner.calls[1].ConversationID != "" {
		t.Fatalf("expected cwd switch to clear conversation_id: %+v", runner.calls[1])
	}

	// Explicit X-Agy-Conversation, X-Agy-Continue, X-Agy-Mode, X-Agy-Effort
	if rec := doReq(map[string]string{
		"X-Agy-Cwd":          cwd1,
		"X-Agy-Conversation": "explicit-conv",
		"X-Agy-Continue":     "true",
		"X-Agy-Mode":         "plan",
		"X-Agy-Effort":       "high",
	}); rec.Code != http.StatusOK {
		t.Fatalf("explicit headers failed: %d %s", rec.Code, rec.Body.String())
	}
	got := runner.calls[2]
	if got.ConversationID != "explicit-conv" || !got.ContinueLast || got.Mode != "plan" || got.Effort != "high" {
		t.Fatalf("unexpected header options: %+v", got)
	}

	// OpenAI reasoning_effort field maps to Effort when header is unset; "none" is ignored.
	reqRE := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gemini-helium","reasoning_effort":"medium","messages":[{"role":"user","content":"hi"}]}`))
	recRE := httptest.NewRecorder()
	h.ServeHTTP(recRE, reqRE)
	if recRE.Code != http.StatusOK || runner.calls[3].Effort != "medium" {
		t.Fatalf("expected reasoning_effort=medium, got status=%d effort=%q", recRE.Code, runner.calls[3].Effort)
	}

	reqNone := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"gemini-helium","reasoning_effort":"none","messages":[{"role":"user","content":"hi"}]}`))
	recNone := httptest.NewRecorder()
	h.ServeHTTP(recNone, reqNone)
	if recNone.Code != http.StatusOK || runner.calls[4].Effort != "" {
		t.Fatalf("expected reasoning_effort=none to clear effort, got status=%d effort=%q", recNone.Code, runner.calls[4].Effort)
	}
}

func TestChatCompletionsStreamingAndErrors(t *testing.T) {
	stateDir := t.TempDir()
	cwd := t.TempDir()
	runner := &mockRunner{
		reasoningDeltas: []string{"→ run_command: pwd\n"},
		deltas:          []string{"Hello ", "world"},
		result: agy.Result{
			ConversationID: "conv-stream",
			Status:         "SUCCESS",
			Response:       "Hello world",
			Reasoning:      "→ run_command: pwd\n",
			Usage:          agy.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		},
	}
	h := NewHandler(config.Config{DefaultCwd: cwd}, session.NewStore(stateDir), runner)

	body := `{"model":"auto","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":[{"type":"text","text":"Stream it"}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	out := rec.Body.String()
	if !strings.Contains(out, `"reasoning_content":"→ run_command: pwd\n"`) {
		t.Fatalf("missing streamed reasoning_content in %s", out)
	}
	if !strings.Contains(out, `"content":"Hello "`) || !strings.Contains(out, `"content":"world"`) {
		t.Fatalf("missing streamed deltas in %s", out)
	}
	if !strings.Contains(out, `"total_tokens":15`) {
		t.Fatalf("missing usage in stream output: %s", out)
	}
	if !strings.Contains(out, "data: [DONE]") {
		t.Fatalf("missing [DONE] marker in %s", out)
	}

	// Streaming error emits error SSE event and [DONE]
	errRunner := &mockRunner{err: errors.New("runner failed")}
	hErr := NewHandler(config.Config{DefaultCwd: cwd}, session.NewStore(stateDir), errRunner)
	reqErr := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"fail"}]}`))
	recErr := httptest.NewRecorder()
	hErr.ServeHTTP(recErr, reqErr)
	if !strings.Contains(recErr.Body.String(), `"message":"runner failed"`) || !strings.Contains(recErr.Body.String(), "data: [DONE]") {
		t.Fatalf("unexpected streaming error response: %s", recErr.Body.String())
	}
}

func TestChatCompletionsStreamingKeepalive(t *testing.T) {
	prev := sseKeepaliveInterval
	sseKeepaliveInterval = 10 * time.Millisecond
	defer func() { sseKeepaliveInterval = prev }()

	runner := &mockRunner{
		delay: 35 * time.Millisecond,
		result: agy.Result{
			ConversationID: "conv-keepalive",
			Status:         "SUCCESS",
			Response:       "done",
		},
	}
	h := NewHandler(config.Config{DefaultCwd: t.TempDir()}, session.NewStore(t.TempDir()), runner)

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"auto","stream":true,"messages":[{"role":"user","content":"slow"}]}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	out := rec.Body.String()
	if !strings.Contains(out, ": keepalive\n\n") {
		t.Fatalf("expected SSE keepalive comment in stream output: %s", out)
	}
	if !strings.Contains(out, `"content":"done"`) {
		t.Fatalf("missing final content in stream output: %s", out)
	}
}

func TestValidationAndMethodErrors(t *testing.T) {
	h := NewHandler(config.Config{DefaultCwd: t.TempDir()}, session.NewStore(t.TempDir()), &mockRunner{})

	cases := []struct {
		name   string
		method string
		path   string
		body   string
		want   int
	}{
		{"healthz wrong method", http.MethodPost, "/healthz", "", http.StatusMethodNotAllowed},
		{"models wrong method", http.MethodPost, "/v1/models", "", http.StatusMethodNotAllowed},
		{"chat wrong method", http.MethodGet, "/v1/chat/completions", "", http.StatusMethodNotAllowed},
		{"invalid json", http.MethodPost, "/v1/chat/completions", "{bad", http.StatusBadRequest},
		{"empty messages", http.MethodPost, "/v1/chat/completions", `{"messages":[]}`, http.StatusBadRequest},
		{"no user message", http.MethodPost, "/v1/chat/completions", `{"messages":[{"role":"system","content":"sys"}]}`, http.StatusBadRequest},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("got %d, want %d (body=%s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}

func TestAuthMiddleware(t *testing.T) {
	h := NewHandler(config.Config{APIKey: "secret"}, session.NewStore(t.TempDir()), &mockRunner{})

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", rec.Code)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req2.Header.Set("Authorization", "Bearer secret")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec2.Code)
	}
}

func TestUsageEndpointAndChatCommands(t *testing.T) {
	runner := &mockRunner{}
	h := NewHandler(config.Config{DefaultCwd: t.TempDir()}, session.NewStore(t.TempDir()), runner)

	// GET /v1/usage returns structured quota windows.
	req := httptest.NewRequest(http.MethodGet, "/v1/usage", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"remaining_percent":95`) {
		t.Fatalf("unexpected /v1/usage response: %d %s", rec.Code, rec.Body.String())
	}

	// /usage in chat completions responds directly without calling Run.
	uReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"/usage"}]}`))
	uRec := httptest.NewRecorder()
	h.ServeHTTP(uRec, uReq)
	if uRec.Code != http.StatusOK || !strings.Contains(uRec.Body.String(), "95% remaining") {
		t.Fatalf("unexpected /usage chat response: %d %s", uRec.Code, uRec.Body.String())
	}

	// /models in chat completions responds directly without calling Run.
	mReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"auto","messages":[{"role":"user","content":"/models"}]}`))
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK || !strings.Contains(mRec.Body.String(), "gemini-4-neon") {
		t.Fatalf("unexpected /models chat response: %d %s", mRec.Code, mRec.Body.String())
	}

	if len(runner.calls) != 0 {
		t.Fatalf("expected /usage and /models not to invoke Run, got %d calls", len(runner.calls))
	}
}
