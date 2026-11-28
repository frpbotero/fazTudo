// Package stories splits a Markdown document into individual user stories.
package stories

import (
	"fmt"
	"regexp"
	"strings"
)

// MaxStories caps how many stories a single document may yield.
const MaxStories = 100

// How a document's stories were found.
const (
	MethodHeadings = "headings" // story headings matched by pattern
	MethodModel    = "model"    // story starts identified by an LLM
	MethodWhole    = "whole"    // no story found: the whole document is one story
)

// Story is one user story extracted from a document.
type Story struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Content string `json:"content"`
}

// Document is the result of parsing a Markdown file.
type Document struct {
	// Preamble is the context every story shares: the text before the first
	// story (epic, shared context) and the document-level sections after the
	// last one (planning, assumptions, points of attention).
	Preamble string  `json:"preamble,omitempty"`
	Stories  []Story `json:"stories"`
	Method   string  `json:"method,omitempty"`
}

var (
	reHeading = regexp.MustCompile(`^(#{1,6})\s+(.+?)\s*#*\s*$`)
	reFence   = regexp.MustCompile("^\\s*(```|~~~)")
	// IDs may carry an epic prefix, glued or separated ("US-A01", "HU B3",
	// "US-PLT-01"). reStoryID is the strong signal; the singular words
	// "user story" / "história" count only when no heading has an ID, since
	// section titles such as "5. Template de User Story" also contain them
	// ("User Stories" / "Histórias" are container headings).
	reStoryID = regexp.MustCompile(`(?i)\b(?:US|HU)[-_ ]?(?:[A-Z]{1,6}[-_ ]?)?\d+\b`)
	reStory   = regexp.MustCompile(`(?i)\buser story\b|\bhist[óo]ria\b`)
	reID      = regexp.MustCompile(`(?i)\b(US|HU)[-_ ]?((?:[A-Z]{1,6}[-_ ]?)?\d+)\b`)
	// reDocSection names a section about the whole document, not one story:
	// after the last story it is shared context, not part of that story.
	reDocSection = regexp.MustCompile(`(?i)\b(planejamento|premissas|pontos de aten[çc][ãa]o|riscos|cronograma|gloss[áa]rio|` +
		`considera[çc][õo]es finais|observa[çc][õo]es gerais|ordem de implementa[çc][ãa]o|roadmap|assumptions|planning)\b`)
)

type heading struct {
	line  int
	level int // 0 for a story start that is not a Markdown heading
	title string
}

// Parse splits md into stories. Story headings are Markdown headings that
// look like "US-101", "US-A01", "HU 3", "User Story" or "História". When none
// is found the whole document is treated as a single story.
func Parse(md string) Document {
	lines := splitLines(md)
	all := headings(lines)

	candidates := storyHeadings(all)
	if len(candidates) == 0 {
		content := strings.TrimSpace(strings.Join(lines, "\n"))
		if content == "" {
			return Document{}
		}
		return Document{
			Stories: []Story{{ID: "US 1", Title: cleanTitle(firstTitle(all, lines)), Content: content}},
			Method:  MethodWhole,
		}
	}

	// Stories live at the shallowest level used by a story heading; deeper
	// matches (e.g. "### Histórico") stay inside their story.
	level := candidates[0].level
	for _, c := range candidates {
		level = min(level, c.level)
	}

	var starts []heading
	for _, c := range candidates {
		if c.level == level {
			starts = append(starts, c)
		}
	}
	doc := split(lines, all, starts)
	doc.Method = MethodHeadings
	return doc
}

// storyHeadings picks the headings that open a story: those carrying an ID,
// or, when none does, those naming a "user story" or "história".
func storyHeadings(all []heading) []heading {
	var withID, named []heading
	for _, h := range all {
		switch {
		case reStoryID.MatchString(h.title):
			withID = append(withID, h)
		case reStory.MatchString(h.title):
			named = append(named, h)
		}
	}
	if len(withID) > 0 {
		return withID
	}
	return named
}

// split cuts lines into one story per start. A story ends at the next start
// or at a heading shallower than its own (a new epic/section).
func split(lines []string, all, starts []heading) Document {
	doc := Document{Preamble: strings.TrimSpace(strings.Join(lines[:starts[0].line], "\n"))}
	for i, s := range starts {
		end := len(lines)
		if i+1 < len(starts) {
			end = starts[i+1].line
		}
		for _, h := range all {
			if h.line > s.line && h.line < end && h.level < s.level {
				end = h.line
				break
			}
		}
		if i == len(starts)-1 {
			// The planning and assumptions that close a document concern
			// every story: they join the shared context.
			if at := docSectionAt(lines, all, s, end); at < end {
				doc.Preamble = joinText(doc.Preamble, strings.Join(lines[at:end], "\n"))
				end = at
			}
		}
		doc.Stories = append(doc.Stories, Story{
			ID:      storyID(s.title, i),
			Title:   cleanTitle(s.title),
			Content: strings.TrimSpace(strings.Join(lines[s.line:end], "\n")),
		})
		if len(doc.Stories) == MaxStories {
			break
		}
	}
	return doc
}

// docSectionAt is the line where the document-level sections after story s
// begin, or end when there are none: a heading below the story's own whose
// title names the whole document, or that cites three or more stories.
func docSectionAt(lines []string, all []heading, s heading, end int) int {
	for i, h := range all {
		if h.line <= s.line || h.line >= end {
			continue
		}
		next := end
		if i+1 < len(all) && all[i+1].line < end {
			next = all[i+1].line
		}
		body := strings.Join(lines[h.line:next], "\n")
		if reDocSection.MatchString(h.title) || distinctIDs(body) >= 3 {
			return h.line
		}
	}
	return end
}

func distinctIDs(text string) int {
	seen := map[string]bool{}
	for _, m := range reID.FindAllStringSubmatch(text, -1) {
		seen[strings.ToUpper(m[1]+m[2])] = true
	}
	return len(seen)
}

func joinText(a, b string) string {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	if a == "" || b == "" {
		return a + b
	}
	return a + "\n\n" + b
}

// cleanTitle drops the Markdown emphasis around a heading ("**US-1: X**").
func cleanTitle(t string) string {
	t = strings.NewReplacer("**", "", "__", "").Replace(t)
	return strings.TrimSpace(strings.Trim(strings.TrimSpace(t), "*_`"))
}

func splitLines(md string) []string {
	return strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
}

// headings lists the Markdown headings outside fenced code blocks.
func headings(lines []string) []heading {
	var all []heading
	inFence := false
	for i, l := range lines {
		if reFence.MatchString(l) {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := reHeading.FindStringSubmatch(l); m != nil {
			all = append(all, heading{line: i, level: len(m[1]), title: strings.TrimSpace(m[2])})
		}
	}
	return all
}

func storyID(title string, index int) string {
	if m := reID.FindStringSubmatch(title); m != nil {
		return strings.ToUpper(m[1]) + "-" + strings.ToUpper(strings.NewReplacer(" ", "-", "_", "-").Replace(strings.TrimRight(m[2], "-_ ")))
	}
	return fmt.Sprintf("US %d", index+1)
}

func firstTitle(all []heading, lines []string) string {
	if len(all) > 0 {
		return all[0].title
	}
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			if len([]rune(t)) > 80 {
				return string([]rune(t)[:80]) + "…"
			}
			return t
		}
	}
	return "User Story"
}
