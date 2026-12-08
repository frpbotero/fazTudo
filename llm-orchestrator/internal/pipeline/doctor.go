// The repository diagnosis: what would make stories fail for reasons that
// are not the stories', found before any agent is called.

package pipeline

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"llm-orchestrator/internal/quality"
	"llm-orchestrator/internal/shellenv"
	"llm-orchestrator/internal/vcs"
	"llm-orchestrator/internal/workspace"
)

// Diagnosis levels.
const (
	DiagnosisOK    = "ok"
	DiagnosisWarn  = "aviso"
	DiagnosisError = "erro"
)

// DiagnosisFinding is one thing the diagnosis checked: what it found and,
// when something is wrong, how to fix it.
type DiagnosisFinding struct {
	Level  string `json:"level"`
	Title  string `json:"title"`
	Detail string `json:"detail,omitempty"`
	Fix    string `json:"fix,omitempty"`
}

// Diagnosis is the result of checking a repository before a run.
type Diagnosis struct {
	Repository string `json:"repository"`
	// Ran tells whether the commands were executed, or only the
	// configuration was read.
	Ran      bool               `json:"ran"`
	Findings []DiagnosisFinding `json:"findings"`
}

// Ready reports whether nothing found would make a story fail for a reason
// that is not its own.
func (d Diagnosis) Ready() bool {
	return !slices.ContainsFunc(d.Findings, func(f DiagnosisFinding) bool { return f.Level == DiagnosisError })
}

func (d *Diagnosis) add(level, title, detail, fix string) {
	d.Findings = append(d.Findings, DiagnosisFinding{Level: level, Title: title, Detail: detail, Fix: fix})
}

// Diagnose checks the repository's configuration and, with run, executes the
// environment commands, the project commands and the migration commands on
// the code as it is. It calls no model and changes no versioned file.
func (o *Orchestrator) Diagnose(ctx context.Context, run bool) (Diagnosis, error) {
	o.mu.RLock()
	busy := o.busyLocked()
	o.mu.RUnlock()
	if busy {
		return Diagnosis{}, ErrAlreadyRunning
	}
	repo := o.ws.Path()
	policy := o.ws.Policy()
	checks := o.ws.Checks()
	d := Diagnosis{Repository: repo, Ran: run}
	diagnoseConfig(&d, repo, policy, checks)
	if !run {
		return d, nil
	}
	unlock, err := workspace.LockRepository(repo)
	if err != nil {
		return Diagnosis{}, err
	}
	defer unlock()
	// The commands run on the base: their reports must not leave it dirty.
	ignoreReports(repo, nil)
	ss := &session{repo: repo, policy: policy, checks: checks}
	o.useSlots(policy)
	o.diagnoseCommands(ctx, &d, ss)
	return d, ctx.Err()
}

// diagnoseConfig reads the policy and the repository without running
// anything.
func diagnoseConfig(d *Diagnosis, repo string, policy workspace.Policy, checks []quality.Command) {
	if policy.Git {
		if g, err := vcs.Find(context.Background(), repo); err == nil {
			if branch := g.Branch(context.Background()); strings.HasPrefix(branch, vcs.BranchPrefix) && policy.BaseBranches["."] == "" {
				d.add(DiagnosisError, "Repositório numa branch do FazTudo", "Branch atual: "+branch+". Sem uma base, nada é integrado.",
					"Volte para a branch base (git switch main) ou configure base_branches.")
			}
			if dirty, _ := g.Dirty(context.Background()); dirty {
				d.add(DiagnosisWarn, "Há alterações não commitadas", "A execução as salva num commit antes de começar.", "Faça commit ou descarte o que não quer que entre.")
			}
		}
	}
	if len(checks) == 0 {
		d.add(DiagnosisError, "Nenhum comando de verificação", "Sem comando, nenhuma US tem evidência executada e nenhuma entra na base.",
			"Configure os comandos do projeto em Portões de qualidade (checks) ou ligue auto_checks.")
		return
	}
	for _, kind := range []string{"unit", "integration"} {
		if !commandRunsKind(checks, kind) {
			d.add(DiagnosisWarn, "Nenhum comando roda testes "+kindLabels[kind], "Casos desse tipo que a especificação pedir ficam sem evidência.",
				"Acrescente o comando que roda esses testes aos checks.")
		}
	}
	for _, c := range checks {
		if quality.Layer(c) == 0 || c.Report != nil {
			continue
		}
		d.add(DiagnosisWarn, fmt.Sprintf("%s não grava relatório por caso", c.Name),
			"Sem relatório, o FazTudo só vê o código de saída: o QA não consegue aceitar um cenário por um teste e a US fica inconclusiva.",
			reportHint(c))
	}
	if files := migrationPaths(repo); len(files) > 0 && len(policy.MigrationChecks) == 0 {
		d.add(DiagnosisWarn, "Há migrations e nenhum comando para verificá-las",
			fmt.Sprintf("Exemplo: %s. Uma US que altere migrations fica com a verificação delas inconclusiva e não é aprovada.", files[0]),
			"Configure migration_checks: recriar um banco descartável, aplicar, reverter e aplicar de novo.")
	}
	diagnoseDeps(d, repo, policy, checks)
	heavy := slices.ContainsFunc(checks, quality.Heavy)
	if heavy && len(policy.EnvSetup) == 0 {
		d.add(DiagnosisWarn, "Os testes usam serviços e o FazTudo não os prepara",
			"Há comando de e2e/integração, mas env_setup está vazio: se o banco ou outro serviço estiver parado, a execução para na linha de base.",
			"Configure env_setup com o comando que sobe os serviços (ex.: docker compose up -d --wait).")
	}
	if heavy && len(policy.EnvReset) == 0 {
		d.add(DiagnosisWarn, "O estado de teste não é limpo entre as US",
			"env_reset está vazio: uma US que fique fora da base pode deixar migrations ou dados no banco de teste, e a seguinte falha na linha de base.",
			"Configure env_reset com o comando que recria o banco de teste.")
	}
	// Stack is the default: only a block the user chose keeps a doubtful
	// story, and every story depending on it, out of the run.
	if policy.Reservations == workspace.ReservationsBlock {
		d.add(DiagnosisWarn, "Uma US reprovada só na revisão para as que dependem dela",
			"reservations está em block: com todos os comandos verdes e uma revisão aberta ou uma validação inconclusiva, a US fica fora da base e as dependentes não rodam.",
			`Remova "reservations" ou use "stack" (o padrão) para levá-la a uma pilha de revisão e seguir com as dependentes.`)
	}
}

// diagnoseDeps finds the packages the commands run in whose dependencies
// are not installed. Worktrees link the repository's installed folders, so a
// missing one is installed in each worktree, or stops the run when no
// lockfile says what to install.
func diagnoseDeps(d *Diagnosis, repo string, policy workspace.Policy, checks []quality.Command) {
	missing, installable := quality.MissingDeps(repo, checkDirs(checks, quality.PackageDirs(repo)))
	for i, m := range missing {
		switch {
		case installable[i]:
			d.add(DiagnosisWarn, "Dependências não instaladas em "+m.Dir,
				"O FazTudo as instala a partir do lockfile antes da primeira US, sem scripts de ciclo de vida.",
				"Instale-as você mesmo (ex.: npm ci) se o projeto precisar de postinstall, ou configure worktree_setup.")
		case len(policy.WorktreeSetup) > 0:
			d.add(DiagnosisWarn, "Dependências não instaladas em "+m.Dir, m.Reason+"; worktree_setup deve prepará-las.", "")
		default:
			d.add(DiagnosisError, "Dependências indisponíveis em "+m.Dir,
				m.Reason+": os comandos desse pacote saem com \"command not found\" e a execução para antes da primeira US.",
				"Instale as dependências no repositório, versione um lockfile ou configure worktree_setup.")
		}
	}
}

// reportHint suggests the per-case report of the command's runner.
func reportHint(c quality.Command) string {
	run := strings.ToLower(c.Run)
	switch {
	case strings.Contains(run, "go test"):
		return `Use "go test -json ./..." com report {"format": "go-json"}.`
	case strings.Contains(run, "playwright"):
		return `Use o reporter JSON do Playwright com report {"format": "playwright-json", "path": "…"}.`
	case strings.Contains(run, "ng test") || strings.Contains(run, "vitest") || strings.Contains(run, "pytest") || strings.Contains(run, "mvn") || strings.Contains(run, "gradle"):
		return `Grave um JUnit XML e declare report {"format": "junit", "path": "…"}.`
	case strings.Contains(run, "jest") || strings.Contains(run, "npm ") || strings.Contains(run, "pnpm ") || strings.Contains(run, "yarn "):
		return `Com Jest: acrescente "--json --outputFile=<arquivo>" e declare report {"format": "jest-json", "path": "<arquivo>"}; outros runners: JUnit XML com {"format": "junit"}.`
	}
	return `Declare report com o formato do runner: go-json, junit, jest-json ou playwright-json.`
}

// migrationPaths lists up to a few migration files of the repository.
func migrationPaths(repo string) []string {
	skip := map[string]bool{".git": true, "node_modules": true, "vendor": true, "dist": true, "build": true, ".angular": true, "target": true}
	var out []string
	seen := 0
	_ = filepath.WalkDir(repo, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if seen++; seen > 20_000 || len(out) >= 3 {
			return fs.SkipAll
		}
		if e.IsDir() {
			if skip[e.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(repo, p)
		rel = "/" + filepath.ToSlash(rel)
		if (strings.Contains(rel, "/migrations/") || strings.Contains(rel, "/migration/")) && !quality.IsTestFile(strings.TrimPrefix(rel, "/")) {
			out = append(out, strings.TrimPrefix(rel, "/"))
		}
		return nil
	})
	return out
}

// diagnoseCommands runs the environment, project and migration commands on
// the code as it is.
func (o *Orchestrator) diagnoseCommands(ctx context.Context, d *Diagnosis, ss *session) {
	diagnoseShell(d, shellenv.Get())
	timeout := time.Duration(ss.policy.CheckTimeoutS) * time.Second
	env := func(what string, commands []quality.Command) bool {
		for _, c := range commands {
			r := o.runGated(ctx, ss, ss.repo, c, timeout)
			if ctx.Err() != nil {
				return false
			}
			if !r.Passed {
				d.add(DiagnosisError, fmt.Sprintf("%s falhou: %s", what, c.Name), clipText(tail(failureText(r), 400), 300), "Corrija o comando ou o ambiente; sem ele os testes não têm onde rodar.")
				return false
			}
			d.add(DiagnosisOK, fmt.Sprintf("%s: %s", what, c.Name), "", "")
		}
		return true
	}
	if !env("Preparo do ambiente", ss.policy.EnvSetup) || !env("Limpeza do ambiente", ss.policy.EnvReset) {
		return
	}
	failedLayer := -1
	for _, c := range quality.InLayers(ss.checks) {
		if failedLayer >= 0 && quality.Layer(c) > failedLayer {
			d.add(DiagnosisWarn, c.Name+" não foi executado", "Um comando mais barato falhou antes.", "")
			continue
		}
		r := o.runGated(ctx, ss, ss.repo, c, timeout)
		if ctx.Err() != nil {
			return
		}
		if !r.Passed {
			failedLayer = quality.Layer(c)
		}
		d.Findings = append(d.Findings, commandFinding(c, r))
	}
	if failedLayer >= 0 {
		return
	}
	for _, c := range ss.policy.MigrationChecks {
		r := o.runGated(ctx, ss, ss.repo, c, timeout)
		if ctx.Err() != nil {
			return
		}
		if !r.Passed {
			d.add(DiagnosisError, "Comando de migration falhou: "+c.Name, clipText(tail(failureText(r), 400), 300),
				"As migrations da base precisam aplicar e reverter num banco descartável antes de qualquer US.")
			return
		}
		d.add(DiagnosisOK, "Migration: "+c.Name, "", "")
	}
}

// commandFinding judges one project command's result on the base.
func commandFinding(c quality.Command, r quality.Result) DiagnosisFinding {
	if r.Failures == nil && !r.Passed {
		r.Failures = quality.ParseFailures(c, failureText(r))
	}
	switch {
	case r.TimedOut:
		return DiagnosisFinding{DiagnosisError, c.Name + " excedeu o tempo limite", "", "Aumente check_timeout_s ou torne o comando mais rápido."}
	case !r.Passed:
		if why := quality.UnreachableBefore(r); why != "" {
			return DiagnosisFinding{DiagnosisError, c.Name + " falhou por causa do ambiente", why, "Suba o serviço ou crie o banco de teste (env_setup faz isso a cada execução)."}
		}
		if why := brokenSuite(r.Output); why != "" {
			return DiagnosisFinding{DiagnosisError, c.Name + " falha quase inteiro na base", why, "Recrie o banco de teste (env_reset faz isso antes de cada US)."}
		}
		return DiagnosisFinding{DiagnosisError, c.Name + " já falha na base", clipText(tail(failureText(r), 400), 300),
			"Falha anterior às US continua bloqueando cada uma delas: corrija na base antes de rodar."}
	case r.Report != nil && !r.Report.Read():
		return DiagnosisFinding{DiagnosisError, c.Name + " passou, mas o relatório por caso não foi lido",
			fmt.Sprintf("%s (%s): %s", r.Report.Path, r.Report.Status, r.Report.Detail), "Confira o caminho e o formato em report; sem ele o QA não aceita cenários por teste."}
	case r.Report != nil:
		return DiagnosisFinding{DiagnosisOK, c.Name + " passou", fmt.Sprintf("%d caso(s) lidos do relatório.", r.Report.Passed+r.Report.Failed+r.Report.Skipped), ""}
	}
	return DiagnosisFinding{DiagnosisOK, c.Name + " passou", "", ""}
}

// diagnoseShell tells whether the commands get the login shell's PATH:
// without it, an app launched from Finder misses what nvm or Homebrew
// installed, and every command calling pnpm or tsc fails.
func diagnoseShell(d *Diagnosis, e shellenv.Env) {
	switch {
	case e.Disabled:
	case e.Err != nil:
		d.add(DiagnosisWarn, "PATH do shell de login não carregado",
			e.Err.Error()+". Os comandos rodam com o PATH atual e podem não encontrar pnpm, node ou tsc.",
			"Confira se `"+e.Shell+" -ilc 'echo $PATH'` termina sem pedir nada, ou abra o FazTudo a partir de um terminal.")
	default:
		d.add(DiagnosisOK, fmt.Sprintf("PATH do shell de login carregado (%d entradas novas)", e.Added), "Shell: "+e.Shell+".", "")
	}
}
