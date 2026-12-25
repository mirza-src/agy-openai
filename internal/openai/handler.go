package openai

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/mirza-src/agy-openai/internal/agy"
	"github.com/mirza-src/agy-openai/internal/config"
	"github.com/mirza-src/agy-openai/internal/session"
)

// Handler serves OpenAI-compatible HTTP endpoints backed by `agy`.
type Handler struct {
	cfg    config.Config
	store  *session.Store
	runner agy.Runner
	mux    *http.ServeMux
}

// NewHandler constructs an HTTP handler for /healthz, /v1/models, and /v1/chat/completions.
func NewHandler(cfg config.Config, store *session.Store, runner agy.Runner) *Handler {
	h := &Handler{
		cfg:    cfg,
		store:  store,
		runner: runner,
		mux:    http.NewServeMux(),
	}
	h.mux.HandleFunc("/healthz", h.handleHealthz)
	h.mux.HandleFunc("/v1/models", h.withAuth(h.handleModels))
	h.mux.HandleFunc("/v1/usage", h.withAuth(h.handleUsage))
	h.mux.HandleFunc("/v1/chat/completions", h.withAuth(h.handleChatCompletions))
	return h
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

func (h *Handler) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.cfg.APIKey != "" {
			auth := r.Header.Get("Authorization")
			const prefix = "Bearer "
			if !strings.HasPrefix(auth, prefix) {
				writeError(w, http.StatusUnauthorized, "missing bearer token", "authentication_error")
				return
			}
			token := strings.TrimPrefix(auth, prefix)
			if subtle.ConstantTimeCompare([]byte(token), []byte(h.cfg.APIKey)) != 1 {
				writeError(w, http.StatusUnauthorized, "invalid api key", "authentication_error")
				return
			}
		}
		next(w, r)
	}
}

func (h *Handler) handleHealthz(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (h *Handler) handleModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	ids, err := h.runner.Models(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error(), "server_error")
		return
	}
	now := time.Now().Unix()
	data := make([]ModelInfo, 0, len(ids))
	for _, id := range ids {
		data = append(data, ModelInfo{
			ID:      id,
			Object:  "model",
			Created: now,
			OwnedBy: "antigravity-cli",
		})
	}
	writeJSON(w, http.StatusOK, ModelsResponse{
		Object: "list",
		Data:   data,
	})
}

func (h *Handler) handleUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}
	windows, raw, err := h.runner.Usage(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error(), "server_error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"object":  "usage",
		"windows": windows,
		"raw":     raw,
	})
}

func (h *Handler) handleChatCompletions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed", "invalid_request_error")
		return
	}

	var req ChatCompletionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON request body", "invalid_request_error")
		return
	}
	if len(req.Messages) == 0 {
		writeError(w, http.StatusBadRequest, "messages must not be empty", "invalid_request_error")
		return
	}

	rawPrompt, hasContext := extractLatestUserText(req.Messages)
	if rawPrompt == "" {
		writeError(w, http.StatusBadRequest, "no user message content found", "invalid_request_error")
		return
	}

	explicitNew := strings.EqualFold(r.Header.Get("X-Agy-New"), "true") || r.Header.Get("X-Agy-New") == "1"
	trimmed := strings.TrimSpace(rawPrompt)
	resetOnly := false
	if trimmed == "/new" || trimmed == "/reset" {
		explicitNew = true
		resetOnly = true
	} else if strings.HasPrefix(trimmed, "/new ") {
		explicitNew = true
		rawPrompt = strings.TrimSpace(strings.TrimPrefix(trimmed, "/new "))
	} else if strings.HasPrefix(trimmed, "/reset ") {
		explicitNew = true
		rawPrompt = strings.TrimSpace(strings.TrimPrefix(trimmed, "/reset "))
	}

	explicitCwd := strings.TrimSpace(r.Header.Get("X-Agy-Cwd"))
	sessionRaw := firstNonEmpty(
		r.Header.Get("X-Session-ID"),
		r.Header.Get("X-Hermes-Session-ID"),
		req.User,
		explicitCwd,
		h.cfg.DefaultCwd,
	)
	sKey := session.Key(sessionRaw)

	if resetOnly {
		_ = h.store.Delete(sKey)
		h.respondDirect(w, req, "Started a new Antigravity session.")
		return
	}

	switch trimmed {
	case "/usage":
		windows, raw, err := h.runner.Usage(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error(), "server_error")
			return
		}
		h.respondDirect(w, req, formatUsageMarkdown(windows, raw))
		return
	case "/models":
		ids, err := h.runner.Models(r.Context())
		if err != nil {
			writeError(w, http.StatusBadGateway, err.Error(), "server_error")
			return
		}
		var b strings.Builder
		b.WriteString("Available Antigravity models:\n")
		for _, id := range ids {
			b.WriteString("- `")
			b.WriteString(id)
			b.WriteString("`\n")
		}
		h.respondDirect(w, req, strings.TrimSpace(b.String()))
		return
	}

	var rec session.Record
	var hasSession bool
	if !explicitNew {
		rec, hasSession = h.store.Get(sKey)
	} else {
		_ = h.store.Delete(sKey)
	}

	targetCwd := h.cfg.DefaultCwd
	if explicitCwd != "" {
		targetCwd = explicitCwd
	} else if hasSession && rec.Cwd != "" {
		targetCwd = rec.Cwd
	}
	if targetCwd != "" {
		abs, err := filepath.Abs(targetCwd)
		if err != nil {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("invalid cwd: %v", err), "invalid_request_error")
			return
		}
		info, err := os.Stat(abs)
		if err != nil || !info.IsDir() {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("cwd does not exist or is not a directory: %s", abs), "invalid_request_error")
			return
		}
		targetCwd = abs
	}

	switchedCwd := explicitCwd != "" && hasSession && rec.Cwd != "" && targetCwd != rec.Cwd
	convID := strings.TrimSpace(r.Header.Get("X-Agy-Conversation"))
	if convID == "" && hasSession && !switchedCwd {
		convID = rec.ConversationID
	}

	// On a fresh agy conversation, include earlier turns/system context if present.
	prompt := rawPrompt
	if convID == "" && hasContext {
		prompt = formatInitialPrompt(req.Messages, rawPrompt)
	}

	defaults := h.cfg.LoadDefaults()
	model := firstNonEmpty(req.Model, defaults.Model, h.cfg.DefaultModel)
	reqEffort := strings.TrimSpace(req.ReasoningEffort)
	if strings.EqualFold(reqEffort, "none") {
		reqEffort = ""
	}
	effort := firstNonEmpty(r.Header.Get("X-Agy-Effort"), reqEffort, defaults.Effort)
	mode := firstNonEmpty(r.Header.Get("X-Agy-Mode"), defaults.Mode, h.cfg.Mode)
	sandbox := h.cfg.Sandbox || mode == "sandbox"
	continueLast := strings.EqualFold(r.Header.Get("X-Agy-Continue"), "true")

	opts := agy.RunOptions{
		Prompt:         prompt,
		Cwd:            targetCwd,
		ConversationID: convID,
		ContinueLast:   continueLast,
		Model:          model,
		Effort:         effort,
		Mode:           mode,
		Sandbox:        sandbox,
		Timeout:        h.cfg.Timeout,
	}

	respModel := model
	if respModel == "" {
		respModel = "auto"
	}

	if req.Stream {
		h.handleStreaming(w, r, sKey, targetCwd, respModel, opts, req.StreamOptions != nil && req.StreamOptions.IncludeUsage)
		return
	}

	res, err := h.runner.Run(r.Context(), opts, nil)
	if err != nil {
		writeError(w, http.StatusBadGateway, err.Error(), "server_error")
		return
	}

	if newID := firstNonEmpty(res.ConversationID, convID); newID != "" {
		_ = h.store.Save(sKey, session.Record{
			ConversationID: newID,
			Cwd:            targetCwd,
			UpdatedAt:      time.Now().Unix(),
		})
	}

	writeJSON(w, http.StatusOK, ChatCompletionResponse{
		ID:      newCompletionID(),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   respModel,
		Choices: []Choice{
			{
				Index: 0,
				Message: ResponseMessage{
					Role:             "assistant",
					Content:          res.Response,
					ReasoningContent: res.Reasoning,
				},
				FinishReason: "stop",
			},
		},
		Usage: Usage{
			PromptTokens:     res.Usage.PromptTokens,
			CompletionTokens: res.Usage.CompletionTokens,
			TotalTokens:      res.Usage.TotalTokens,
		},
	})
}

// sseKeepaliveInterval controls how often SSE keepalive comments are sent
// during long silent stretches. Overridden in tests.
var sseKeepaliveInterval = 15 * time.Second

func (h *Handler) handleStreaming(
	w http.ResponseWriter,
	r *http.Request,
	sKey string,
	targetCwd string,
	respModel string,
	opts agy.RunOptions,
	includeUsage bool,
) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported", "server_error")
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	id := newCompletionID()
	created := time.Now().Unix()

	writeSSE(w, ChatCompletionChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   respModel,
		Choices: []ChunkChoice{
			{
				Index: 0,
				Delta: ChunkDelta{Role: "assistant"},
			},
		},
	})
	flusher.Flush()

	var writeMu sync.Mutex
	stopKeepalive := make(chan struct{})
	doneKeepalive := make(chan struct{})
	if sseKeepaliveInterval > 0 {
		go func() {
			defer close(doneKeepalive)
			ticker := time.NewTicker(sseKeepaliveInterval)
			defer ticker.Stop()
			for {
				select {
				case <-stopKeepalive:
					return
				case <-r.Context().Done():
					return
				case <-ticker.C:
					writeMu.Lock()
					_, _ = fmt.Fprint(w, ": keepalive\n\n")
					flusher.Flush()
					writeMu.Unlock()
				}
			}
		}()
	} else {
		close(doneKeepalive)
	}

	res, err := h.runner.Run(r.Context(), opts, func(ev agy.StreamEvent) {
		if ev.Delta == "" && ev.ReasoningDelta == "" {
			return
		}
		writeMu.Lock()
		writeSSE(w, ChatCompletionChunk{
			ID:      id,
			Object:  "chat.completion.chunk",
			Created: created,
			Model:   respModel,
			Choices: []ChunkChoice{
				{
					Index: 0,
					Delta: ChunkDelta{
						Content:          ev.Delta,
						ReasoningContent: ev.ReasoningDelta,
					},
				},
			},
		})
		flusher.Flush()
		writeMu.Unlock()
	})
	close(stopKeepalive)
	<-doneKeepalive
	if err != nil {
		writeSSE(w, ErrorResponse{
			Error: ErrorDetail{
				Message: err.Error(),
				Type:    "server_error",
			},
		})
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}

	if newID := firstNonEmpty(res.ConversationID, opts.ConversationID); newID != "" {
		_ = h.store.Save(sKey, session.Record{
			ConversationID: newID,
			Cwd:            targetCwd,
			UpdatedAt:      time.Now().Unix(),
		})
	}

	stop := "stop"
	finalChunk := ChatCompletionChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   respModel,
		Choices: []ChunkChoice{
			{
				Index:        0,
				Delta:        ChunkDelta{},
				FinishReason: &stop,
			},
		},
	}
	if includeUsage {
		finalChunk.Usage = &Usage{
			PromptTokens:     res.Usage.PromptTokens,
			CompletionTokens: res.Usage.CompletionTokens,
			TotalTokens:      res.Usage.TotalTokens,
		}
	}
	writeSSE(w, finalChunk)
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func (h *Handler) respondDirect(w http.ResponseWriter, req ChatCompletionRequest, text string) {
	model := firstNonEmpty(req.Model, "auto")
	id := newCompletionID()
	created := time.Now().Unix()

	if !req.Stream {
		writeJSON(w, http.StatusOK, ChatCompletionResponse{
			ID:      id,
			Object:  "chat.completion",
			Created: created,
			Model:   model,
			Choices: []Choice{
				{
					Index:        0,
					Message:      ResponseMessage{Role: "assistant", Content: text},
					FinishReason: "stop",
				},
			},
		})
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported", "server_error")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	stop := "stop"
	writeSSE(w, ChatCompletionChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []ChunkChoice{{Index: 0, Delta: ChunkDelta{Role: "assistant"}}},
	})
	writeSSE(w, ChatCompletionChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []ChunkChoice{{Index: 0, Delta: ChunkDelta{Content: text}}},
	})
	writeSSE(w, ChatCompletionChunk{
		ID:      id,
		Object:  "chat.completion.chunk",
		Created: created,
		Model:   model,
		Choices: []ChunkChoice{{Index: 0, Delta: ChunkDelta{}, FinishReason: &stop}},
	})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

func extractLatestUserText(msgs []ChatMessage) (latest string, hasPriorContext bool) {
	lastUserIdx := -1
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			if t := msgs[i].TextContent(); t != "" {
				latest = t
				lastUserIdx = i
				break
			}
		}
	}
	if lastUserIdx > 0 {
		for i := 0; i < lastUserIdx; i++ {
			if msgs[i].Role != "system" && msgs[i].TextContent() != "" {
				hasPriorContext = true
				break
			}
		}
	}
	return latest, hasPriorContext
}

func formatInitialPrompt(msgs []ChatMessage, latestUser string) string {
	var b strings.Builder
	b.WriteString("Prior conversation context:\n")
	for _, m := range msgs[:len(msgs)-1] {
		if m.Role == "system" {
			continue
		}
		t := strings.TrimSpace(m.TextContent())
		if t == "" {
			continue
		}
		b.WriteString(m.Role)
		b.WriteString(": ")
		b.WriteString(t)
		b.WriteByte('\n')
	}
	b.WriteString("\nUser: ")
	b.WriteString(latestUser)
	return b.String()
}

func writeSSE(w http.ResponseWriter, v any) {
	b, _ := json.Marshal(v)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg, errType string) {
	writeJSON(w, status, ErrorResponse{
		Error: ErrorDetail{
			Message: msg,
			Type:    errType,
		},
	})
}

func formatUsageMarkdown(windows []agy.QuotaWindow, raw string) string {
	if len(windows) == 0 {
		if raw == "" {
			return "No usage data returned by `agy usage`."
		}
		return raw
	}
	var b strings.Builder
	b.WriteString("Antigravity quota:\n")
	for _, w := range windows {
		fmt.Fprintf(&b, "- **%s** — %s: %d%% remaining", w.Group, w.Label, w.RemainingPercent)
		if w.ResetAt != "" {
			fmt.Fprintf(&b, " (resets %s)", w.ResetAt)
		}
		b.WriteByte('\n')
	}
	return strings.TrimSpace(b.String())
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func newCompletionID() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return "chatcmpl-" + hex.EncodeToString(b[:])
}
