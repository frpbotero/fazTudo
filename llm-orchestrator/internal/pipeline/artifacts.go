package pipeline

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
)

// Each step's full output is kept on disk, beside the journal and outside the
// repository (a commit would take it otherwise). A prompt that has to cut an
// earlier output points at its file: the agent reads the rest only if needed,
// instead of losing it to the cut.

// artifactRootLocked is the run's artifacts folder; "" when the journal is off.
func (o *Orchestrator) artifactRootLocked() string {
	if o.journalDir == "" || o.run.Repository == "" {
		return ""
	}
	sum := sha1.Sum([]byte(o.run.Repository))
	return filepath.Join(o.journalDir, "artifacts", hex.EncodeToString(sum[:]))
}

// storyArtifactDir is where story si keeps its steps' outputs.
func storyArtifactDir(root string, si int) string {
	if root == "" || si < 0 {
		return ""
	}
	return filepath.Join(root, fmt.Sprintf("us%02d", si+1))
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

func artifactFile(dir, stepID string) string {
	return filepath.Join(dir, unsafeName.ReplaceAllString(stepID, "_")+".md")
}

// saveArtifact writes a finished step's output; failing to is not worth
// stopping the story for, the prompt then clips as before.
func (o *Orchestrator) saveArtifact(ref stepRef, output string) {
	o.mu.RLock()
	dir := storyArtifactDir(o.artifactRootLocked(), ref.story)
	o.mu.RUnlock()
	if dir == "" || output == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err == nil {
		err = os.WriteFile(artifactFile(dir, ref.id), []byte(output), 0o600)
		if err == nil {
			return
		}
	}
	o.logger.Warn("artefato da etapa não gravado", "step", ref.id)
}

// artifactLookup finds the file of a step's output in dir, if it was saved.
func artifactLookup(dir string) func(stepID string) string {
	if dir == "" {
		return nil
	}
	return func(stepID string) string {
		p := artifactFile(dir, stepID)
		if _, err := os.Stat(p); err != nil {
			return ""
		}
		return p
	}
}

// clearArtifacts starts a new run without the files of the previous one.
func clearArtifacts(root string) {
	if root != "" {
		_ = os.RemoveAll(root)
	}
}
