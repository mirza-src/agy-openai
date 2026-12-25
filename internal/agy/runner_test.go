package agy

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func writeFakeAgy(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestBuildArgs(t *testing.T) {
	args := BuildArgs(RunOptions{
		Prompt:         "hello",
		ConversationID: "conv-1",
		Model:          "gemini-4-neon-high",
		Effort:         "medium", // should be omitted due to -high suffix
		Mode:           "auto",
		Timeout:        5 * time.Minute,
	})

	if !slices.Contains(args, "--conversation") || !slices.Contains(args, "conv-1") {
		t.Fatalf("expected --conversation conv-1 in %v", args)
	}
	if slices.Contains(args, "--effort") {
		t.Fatalf("did not expect --effort when model has effort suffix: %v", args)
	}
	if !slices.Contains(args, "--mode") || !slices.Contains(args, "auto") {
		t.Fatalf("expected --mode auto in %v", args)
	}
}

func TestBuildArgsAutoModelAndSandbox(t *testing.T) {
	args := BuildArgs(RunOptions{
		Prompt:       "hi",
		ContinueLast: true,
		Model:        "auto",
		Effort:       "high",
		Sandbox:      true,
	})

	if slices.Contains(args, "--model") {
		t.Fatalf("did not expect --model for auto alias: %v", args)
	}
	if !slices.Contains(args, "--continue") {
		t.Fatalf("expected --continue in %v", args)
	}
	if !slices.Contains(args, "--effort") || !slices.Contains(args, "high") {
		t.Fatalf("expected --effort high in %v", args)
	}
	if !slices.Contains(args, "--sandbox") {
		t.Fatalf("expected --sandbox in %v", args)
	}
}

func TestCLIRunnerRunStreamJSON(t *testing.T) {
	bin := writeFakeAgy(t, `cat <<'EOF'
{"event":"step_update","delta":"Hello "}
{"event":"step_update","text":"world"}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"!"}}
{"event":"result","result":{"conversation_id":"conv-42","status":"SUCCESS","response":"Hello world!","usage":{"input_tokens":11,"output_tokens":7}}}
EOF`)

	var deltas []string
	res, err := (&CLIRunner{Bin: bin}).Run(context.Background(), RunOptions{
		Prompt: "say hi",
		Cwd:    t.TempDir(),
	}, func(ev StreamEvent) {
		deltas = append(deltas, ev.Delta)
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.ConversationID != "conv-42" || res.Status != "SUCCESS" || res.Response != "Hello world!" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if res.Usage != (Usage{PromptTokens: 11, CompletionTokens: 7, TotalTokens: 18}) {
		t.Fatalf("unexpected usage: %+v", res.Usage)
	}
	if strings.Join(deltas, "") != "Hello world!" {
		t.Fatalf("unexpected deltas: %v", deltas)
	}
}

func TestCLIRunnerRunFlatJSONFallback(t *testing.T) {
	bin := writeFakeAgy(t, `printf '%s\n' '{"conversation_id":"flat-1","status":"SUCCESS","response":"flat ok"}'`)

	var deltas []string
	res, err := (&CLIRunner{Bin: bin}).Run(context.Background(), RunOptions{Prompt: "hi"}, func(ev StreamEvent) {
		deltas = append(deltas, ev.Delta)
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if res.ConversationID != "flat-1" || res.Response != "flat ok" {
		t.Fatalf("unexpected result: %+v", res)
	}
	if len(deltas) != 1 || deltas[0] != "flat ok" {
		t.Fatalf("expected fallback single delta, got %v", deltas)
	}
}

func TestCLIRunnerRunErrors(t *testing.T) {
	t.Run("nonzero exit code", func(t *testing.T) {
		bin := writeFakeAgy(t, `echo "boom stderr" >&2; exit 2`)
		_, err := (&CLIRunner{Bin: bin}).Run(context.Background(), RunOptions{Prompt: "hi"}, nil)
		if err == nil || !strings.Contains(err.Error(), "boom stderr") {
			t.Fatalf("expected boom stderr error, got %v", err)
		}
	})

	t.Run("non-success status", func(t *testing.T) {
		bin := writeFakeAgy(t, `printf '%s\n' '{"event":"result","result":{"conversation_id":"conv-err","status":"FAILED","error":"quota exceeded"}}'`)
		res, err := (&CLIRunner{Bin: bin}).Run(context.Background(), RunOptions{Prompt: "hi"}, nil)
		if err == nil || !strings.Contains(err.Error(), "quota exceeded") {
			t.Fatalf("expected quota exceeded error, got %v", err)
		}
		if res.ConversationID != "conv-err" || res.Status != "FAILED" {
			t.Fatalf("unexpected partial result: %+v", res)
		}
	})

	t.Run("no result event", func(t *testing.T) {
		bin := writeFakeAgy(t, `printf '%s\n' 'not json'`)
		_, err := (&CLIRunner{Bin: bin}).Run(context.Background(), RunOptions{Prompt: "hi"}, nil)
		if err == nil || !strings.Contains(err.Error(), "without a result event") {
			t.Fatalf("expected missing result event error, got %v", err)
		}
	})

	t.Run("empty success response", func(t *testing.T) {
		bin := writeFakeAgy(t, `printf '%s\n' '{"event":"result","result":{"conversation_id":"conv-empty","status":"SUCCESS","response":""}}'`)
		_, err := (&CLIRunner{Bin: bin}).Run(context.Background(), RunOptions{Prompt: "hi"}, nil)
		if err == nil || !strings.Contains(err.Error(), "empty response") {
			t.Fatalf("expected empty response error, got %v", err)
		}
	})
}

func TestCLIRunnerToolStepReasoning(t *testing.T) {
	bin := writeFakeAgy(t, `cat <<'EOF'
{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"run_command","tool_info":{"name":"run_command","parameters":{"CommandLine":"pwd"}}}}
{"event":"step_update","step_update":{"step_type":"tool","state":"DONE","tool_name":"run_command","duration_seconds":0.2}}
{"event":"step_update","step_update":{"step_type":"agent_response","text_delta":"/home/mirza"}}
{"event":"result","result":{"conversation_id":"conv-tool","status":"SUCCESS","response":"/home/mirza"}}
EOF`)

	var deltas []string
	var reasoningDeltas []string
	res, err := (&CLIRunner{Bin: bin}).Run(context.Background(), RunOptions{Prompt: "pwd"}, func(ev StreamEvent) {
		if ev.Delta != "" {
			deltas = append(deltas, ev.Delta)
		}
		if ev.ReasoningDelta != "" {
			reasoningDeltas = append(reasoningDeltas, ev.ReasoningDelta)
		}
	})
	if err != nil {
		t.Fatalf("Run error: %v", err)
	}
	if strings.Join(deltas, "") != "/home/mirza" {
		t.Fatalf("unexpected content deltas: %v", deltas)
	}
	gotReasoning := strings.Join(reasoningDeltas, "")
	if !strings.Contains(gotReasoning, "→ run_command: pwd") || !strings.Contains(gotReasoning, "✓ run_command (0.2s)") {
		t.Fatalf("unexpected reasoning deltas: %q", gotReasoning)
	}
	if res.Reasoning != gotReasoning {
		t.Fatalf("expected Result.Reasoning %q, got %q", gotReasoning, res.Reasoning)
	}
}

func TestCLIRunnerModels(t *testing.T) {
	bin := writeFakeAgy(t, `cat <<'EOF'
MODEL                   DESCRIPTION
-----                   -----------
gemini-4-neon-high      Gemini 4 Neon High
gemini-4-neon-medium    Gemini 4 Neon Medium
gemini-4-neon-low       Gemini 4 Neon Low
gemini-pro-orchestrator Orchestrator (Carbon)
gemini-pro-orchestrator-neon Orchestrator (Neon)
claude-sonnet-4-6       Claude Sonnet 4.6
EOF`)

	models, err := (&CLIRunner{Bin: bin}).Models(context.Background())
	if err != nil {
		t.Fatalf("Models error: %v", err)
	}
	want := []string{"gemini-4-neon", "claude-sonnet-4-6"}
	if !slices.Equal(models, want) {
		t.Fatalf("got %v, want %v", models, want)
	}

	// Failing binary returns an empty slice.
	badBin := writeFakeAgy(t, `exit 1`)
	fallback, err := (&CLIRunner{Bin: badBin}).Models(context.Background())
	if err != nil {
		t.Fatalf("Models fallback error: %v", err)
	}
	if len(fallback) != 0 {
		t.Fatalf("got %v, want []", fallback)
	}
}

func TestCLIRunnerUsage(t *testing.T) {
	bin := writeFakeAgy(t, `cat <<'EOF'
Gemini Models	Weekly Limit Remaining	95%	2026-12-28T18:46:35Z
Claude and GPT models	Five Hour Limit Remaining	100%	
EOF`)

	windows, raw, err := (&CLIRunner{Bin: bin}).Usage(context.Background())
	if err != nil {
		t.Fatalf("Usage error: %v", err)
	}
	if raw == "" || len(windows) != 2 {
		t.Fatalf("expected 2 windows, got %d (raw=%q)", len(windows), raw)
	}
	if windows[0] != (QuotaWindow{
		Group:            "Gemini Models",
		Label:            "Weekly Limit Remaining",
		RemainingPercent: 95,
		ResetAt:          "2026-12-28T18:46:35Z",
	}) {
		t.Fatalf("unexpected window[0]: %+v", windows[0])
	}
	if windows[1].RemainingPercent != 100 || windows[1].ResetAt != "" {
		t.Fatalf("unexpected window[1]: %+v", windows[1])
	}
}

func TestCLIRunnerWarmWorkerReuseAndEviction(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pids")
	bin := writeFakeAgy(t, `echo "$$" >> "`+pidFile+`"
printf '%s\n' '{"event":"init","conversation_id":"warm-1"}'
while IFS= read -r line; do
  printf '%s\n' '{"event":"step_update","step_update":{"text_delta":"ok"}}'
  printf '%s\n' '{"event":"result","result":{"conversation_id":"warm-1","status":"SUCCESS","response":"ok"}}'
done`)

	runner := &CLIRunner{Bin: bin}
	defer runner.Close()

	// Turn 1 spawns a worker.
	res1, err := runner.Run(context.Background(), RunOptions{
		Prompt: "first",
		Model:  "gemini-4-hydrogen",
		Effort: "low",
	}, nil)
	if err != nil || res1.ConversationID != "warm-1" {
		t.Fatalf("turn 1 failed: res=%+v err=%v", res1, err)
	}

	// Turn 2 with same conversation/model/effort reuses the same process.
	res2, err := runner.Run(context.Background(), RunOptions{
		Prompt:         "second",
		ConversationID: "warm-1",
		Model:          "gemini-4-hydrogen",
		Effort:         "low",
	}, nil)
	if err != nil || res2.Response != "ok" {
		t.Fatalf("turn 2 failed: res=%+v err=%v", res2, err)
	}

	// Turn 3 with a different effort evicts the old worker and spawns a new process.
	res3, err := runner.Run(context.Background(), RunOptions{
		Prompt:         "third",
		ConversationID: "warm-1",
		Model:          "gemini-4-hydrogen",
		Effort:         "high",
	}, nil)
	if err != nil || res3.Response != "ok" {
		t.Fatalf("turn 3 failed: res=%+v err=%v", res3, err)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read pidFile: %v", err)
	}
	pids := strings.Fields(string(raw))
	if len(pids) != 2 {
		t.Fatalf("expected 2 spawned processes (reuse on turn 2, respawn on effort change), got %d: %v", len(pids), pids)
	}
	if pids[0] == pids[1] {
		t.Fatalf("expected different PID after effort change, got %v", pids)
	}
}
