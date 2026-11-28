//go:build !desktop

package main

import (
	"flag"
	"fmt"
	"io"

	"llm-orchestrator/internal/pipeline"
)

// consoleReplay judges a saved run again with the current rules: no model is
// called and no command runs. The journals are in the runs folder beside
// the configuration file.
func consoleReplay(args []string, input io.Reader, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(errOut)
	file := fs.String("file", "", "journal de uma execução (runs/<id>.json); - lê da entrada padrão")
	stack := fs.Bool("stack", false, "aplica a política de pilha de revisão (reservations: stack)")
	jsonOutput := fs.Bool("json", false, "exibe JSON")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	data, err := readConsoleFile(*file, input)
	if err != nil {
		fmt.Fprintln(errOut, "erro:", err)
		return 2
	}
	run, err := pipeline.ReadJournal(data)
	if err != nil {
		fmt.Fprintln(errOut, "erro:", err)
		return 1
	}
	replays := pipeline.ReplayRun(run, pipeline.DefaultStages, *stack)
	if *jsonOutput {
		return writeJSON(out, errOut, replays)
	}
	if len(replays) == 0 {
		fmt.Fprintln(out, "Nenhuma US desenvolvida neste journal.")
		return 0
	}
	fmt.Fprintln(out, "Julgamento refeito com as regras atuais (respostas dos agentes e resultados dos comandos como gravados):")
	for _, r := range replays {
		verdict := "sem mudança"
		if r.Recorded != r.Replayed {
			verdict = fmt.Sprintf("%s → %s", r.Recorded.Label(), r.Replayed.Label())
		}
		fmt.Fprintf(out, "\n%s: validação %s (%s)\n", r.Title, r.Replayed.Label(), verdict)
		for _, c := range r.Changes {
			fmt.Fprintf(out, "  - %s\n", c)
		}
	}
	return 0
}
