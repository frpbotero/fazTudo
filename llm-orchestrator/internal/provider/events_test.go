package provider

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

const claudeStreamFixture = `{"type":"system","subtype":"init","tools":["Read","Edit"]}
{"type":"assistant","message":{"content":[{"type":"text","text":"Vou ler o handler.\nDepois edito."},{"type":"tool_use","name":"Read","input":{"file_path":"internal/x.go"}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","content":"package x // rate limit reached in a comment"}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Edit","input":{"file_path":"internal/y.go","old_string":"a","new_string":"b"}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Bash","input":{"command":"go test ./...\necho done"}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"Grep","input":{"pattern":"TODO","path":"internal"}}]}}
{"type":"assistant","message":{"content":[{"type":"tool_use","name":"TodoWrite","input":{}}]}}
{"type":"result","subtype":"success","result":"Pronto.","num_turns":5,"total_cost_usd":0.1,"usage":{"input_tokens":10,"cache_read_input_tokens":90,"output_tokens":7}}`

func stream(t *testing.T, fn func([]byte) ([]Event, bool), out string) (string, []Event) {
	t.Helper()
	var kept bytes.Buffer
	var evs []Event
	w := &lineWriter{dst: &kept, stream: fn, onEvent: func(e Event) { evs = append(evs, e) }}
	// Arbitrary chunking: lines arrive split across writes.
	for i := 0; i < len(out); i += 7 {
		w.Write([]byte(out[i:min(i+7, len(out))]))
	}
	w.Close()
	return kept.String(), evs
}

func TestClaudeStreamEventsAndKeepsOnlyTheResult(t *testing.T) {
	kept, evs := stream(t, claudeStream, claudeStreamFixture)
	want := []Event{
		{Kind: EventText, Target: "Vou ler o handler."},
		{Kind: EventRead, Tool: "Read", Target: "internal/x.go"},
		{Kind: EventEdit, Tool: "Edit", Target: "internal/y.go"},
		{Kind: EventRun, Tool: "Bash", Target: "go test ./..."},
		{Kind: EventSearch, Tool: "Grep", Target: "TODO internal"},
		{Kind: EventTool, Tool: "TodoWrite"},
	}
	if !slices.Equal(evs, want) {
		t.Errorf("events = %+v\nwant %+v", evs, want)
	}
	// The tool result quoting a quota keyword must not reach the failover check.
	if strings.Contains(kept, "rate limit") || strings.Contains(kept, `"system"`) {
		t.Errorf("transcript kept: %q", kept)
	}
	p, ok := parseClaude(kept)
	if !ok || p.Text != "Pronto." || p.Usage.InputTokens != 100 || p.Usage.CachedTokens != 90 {
		t.Errorf("parse = %+v, %v", p, ok)
	}
}

func TestClaudeStreamKeepsPlainErrors(t *testing.T) {
	kept, _ := stream(t, claudeStream, "Error: Claude AI usage limit reached|1767225600")
	if !strings.Contains(kept, "usage limit") {
		t.Errorf("error text dropped: %q", kept)
	}
}

// Paths inside the repository are shown relative to it.
func TestEventsShowPathsRelativeToTheRepository(t *testing.T) {
	var got []Event
	var kept bytes.Buffer
	w := &lineWriter{dst: &kept, stream: codexStream, workDir: "/repo/", onEvent: func(e Event) { got = append(got, e) }}
	w.Write([]byte(`{"type":"item.completed","item":{"type":"file_change","changes":[{"path":"/repo/src/a.go"},{"path":"/elsewhere/b.go"}]}}` + "\n"))
	if len(got) != 2 || got[0].Target != "src/a.go" || got[1].Target != "/elsewhere/b.go" {
		t.Errorf("events = %+v", got)
	}
}

func TestCodexStreamEvents(t *testing.T) {
	out := `{"type":"thread.started","thread_id":"t1"}
{"type":"item.started","item":{"id":"1","type":"command_execution","command":"bash -lc 'rg -n Foo internal'","status":"in_progress"}}
{"type":"item.completed","item":{"id":"1","type":"command_execution","command":"bash -lc 'rg -n Foo internal'","aggregated_output":"x"}}
{"type":"item.completed","item":{"id":"2","type":"file_change","changes":[{"path":"a.go","kind":"update"},{"path":"b.go","kind":"add"}]}}
{"type":"item.completed","item":{"id":"3","type":"agent_message","text":"Feito."}}
{"type":"turn.completed","usage":{"input_tokens":5,"output_tokens":2}}`
	kept, evs := stream(t, codexStream, out)
	want := []Event{{Kind: EventRun, Target: "rg -n Foo internal"}, {Kind: EventEdit, Target: "a.go"}, {Kind: EventEdit, Target: "b.go"}}
	if !slices.Equal(evs, want) {
		t.Errorf("events = %+v\nwant %+v", evs, want)
	}
	if p, ok := parseCodex(kept); !ok || p.Text != "Feito." {
		t.Errorf("parse = %+v, %v", p, ok)
	}
}
