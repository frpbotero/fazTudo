package provider

import (
	"bytes"
	"encoding/json"
	"strings"
)

// EventKind says what an agent is doing at the moment, normalized across CLIs.
type EventKind string

const (
	EventRead   EventKind = "read"
	EventEdit   EventKind = "edit"
	EventRun    EventKind = "run"
	EventSearch EventKind = "search"
	EventTool   EventKind = "tool" // any other tool; Tool holds its name
	EventText   EventKind = "text" // a message from the agent while it works
)

// Event is one action an agent took while running, read from the CLI's
// streamed output. It feeds the live activity of a step: it is shown, never
// executed or parsed further.
type Event struct {
	Kind   EventKind `json:"kind"`
	Tool   string    `json:"tool,omitempty"`
	Target string    `json:"target,omitempty"` // file, command or pattern
}

// lineWriter splits a CLI's streamed output into lines as it arrives: each
// line goes to stream, which reports the events in it and whether the line
// belongs in the output kept for Parse; events reach onEvent while the agent
// is still running.
type lineWriter struct {
	dst     *bytes.Buffer
	pending []byte
	stream  func(line []byte) ([]Event, bool)
	onEvent func(Event)
	// workDir is cut from the events' paths: the repository is implied.
	workDir string
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.pending = append(w.pending, p...)
	for {
		i := bytes.IndexByte(w.pending, '\n')
		if i < 0 {
			break
		}
		w.line(w.pending[:i+1])
		w.pending = w.pending[i+1:]
	}
	return len(p), nil
}

// Close hands over a last line that did not end in a newline.
func (w *lineWriter) Close() {
	if len(w.pending) > 0 {
		w.line(w.pending)
		w.pending = nil
	}
}

func (w *lineWriter) line(l []byte) {
	evs, keep := w.stream(bytes.TrimSpace(l))
	if keep {
		w.dst.Write(l)
	}
	if w.onEvent != nil {
		for _, ev := range evs {
			if w.workDir != "" {
				ev.Target = strings.ReplaceAll(ev.Target, strings.TrimSuffix(w.workDir, "/")+"/", "")
			}
			w.onEvent(ev)
		}
	}
}

// claudeStream keeps only the result object and plain text (errors) of the
// stream: the rest is the transcript, whose tool results hold whole files.
// Kept, they would bloat memory and could match a quota keyword in the
// failover check.
func claudeStream(line []byte) ([]Event, bool) {
	if !bytes.HasPrefix(line, []byte("{")) {
		return nil, true
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil {
		return nil, true
	}
	switch head.Type {
	case "result":
		return nil, true
	case "assistant":
		return claudeEvents(line), false
	}
	return nil, false
}

// codexStream keeps every line: parseCodex reads the whole event log.
func codexStream(line []byte) ([]Event, bool) { return codexEvents(line), true }

// claudeEvents reads one line of `claude -p --output-format stream-json`.
func claudeEvents(line []byte) []Event {
	var m struct {
		Type    string `json:"type"`
		Message struct {
			Content []struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Text  string          `json:"text"`
				Input json.RawMessage `json:"input"`
			} `json:"content"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &m) != nil || m.Type != "assistant" {
		return nil
	}
	var evs []Event
	for _, c := range m.Message.Content {
		switch c.Type {
		case "tool_use":
			evs = append(evs, claudeTool(c.Name, c.Input))
		case "text":
			if t := firstLine(c.Text); t != "" {
				evs = append(evs, Event{Kind: EventText, Target: t})
			}
		}
	}
	return evs
}

func claudeTool(name string, raw json.RawMessage) Event {
	var in struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		Path         string `json:"path"`
		Pattern      string `json:"pattern"`
		Command      string `json:"command"`
	}
	_ = json.Unmarshal(raw, &in)
	file := in.FilePath
	if file == "" {
		file = in.NotebookPath
	}
	switch name {
	case "Read":
		return Event{Kind: EventRead, Tool: name, Target: file}
	case "Edit", "MultiEdit", "Write", "NotebookEdit":
		return Event{Kind: EventEdit, Tool: name, Target: file}
	case "Bash":
		return Event{Kind: EventRun, Tool: name, Target: firstLine(in.Command)}
	case "Grep", "Glob":
		return Event{Kind: EventSearch, Tool: name, Target: strings.TrimSpace(in.Pattern + " " + in.Path)}
	}
	return Event{Kind: EventTool, Tool: name}
}

// codexEvents reads one line of `codex exec --json`. Commands are shown when
// they start; file changes when they are applied.
func codexEvents(line []byte) []Event {
	var ev struct {
		Type string `json:"type"`
		Item struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Query   string `json:"query"`
			Tool    string `json:"tool"`
			Changes []struct {
				Path string `json:"path"`
			} `json:"changes"`
		} `json:"item"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return nil
	}
	it := ev.Item
	switch {
	case ev.Type == "item.started" && it.Type == "command_execution":
		return []Event{{Kind: EventRun, Target: firstLine(unwrapShell(it.Command))}}
	case ev.Type == "item.completed" && it.Type == "file_change":
		evs := make([]Event, 0, len(it.Changes))
		for _, c := range it.Changes {
			evs = append(evs, Event{Kind: EventEdit, Target: c.Path})
		}
		return evs
	case ev.Type == "item.started" && it.Type == "web_search":
		return []Event{{Kind: EventSearch, Tool: "web", Target: it.Query}}
	case ev.Type == "item.started" && it.Type == "mcp_tool_call":
		return []Event{{Kind: EventTool, Tool: it.Tool}}
	}
	return nil
}

// unwrapShell drops the `bash -lc '...'` wrapper Codex puts around commands.
func unwrapShell(cmd string) string {
	for _, p := range []string{"/bin/bash -lc ", "bash -lc ", "/bin/zsh -lc ", "zsh -lc ", "sh -c "} {
		if rest, ok := strings.CutPrefix(cmd, p); ok {
			return strings.Trim(rest, `'"`)
		}
	}
	return cmd
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}
