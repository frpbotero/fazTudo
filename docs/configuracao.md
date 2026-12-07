# Configuração da política

A política fica por repositório no `config.json` do FazTudo (painel → *Portões de qualidade*,
`faztudo policy show | apply --file politica.json`, ou `PUT /api/workspace/policy`). Todo campo é
opcional: o que faltar usa o padrão. Exemplos prontos em [exemplos/](exemplos/).

## Verificação

| Campo | Padrão | O que faz |
|---|---|---|
| `auto_checks` | `true` | usa os comandos detectados nos manifestos. Quando reconhece o runner, o comando já grava relatório por caso em `.faztudo/reports/` do pacote (fora do git e dos commits): Jest (`jest-json`), Vitest e `ng test` com `@angular/build:unit-test` no Vitest (`junit`), `go test -json` (`go-json`) e pytest (`junit`). Scripts que não reconhece (cadeias com `&&`, outros runners, Karma) ficam como estão, só com o código de saída |
| `checks` | `[]` | comandos `{name, run, report?, resource?}` quando `auto_checks` é `false` |
| `checks[].report` | — | relatório por caso: `{"format": "go-json"}`, `{"format": "junit", "path": "…"}`, `{"format": "playwright-json", "path": "…"}` ou `{"format": "jest-json", "path": "…"}` (Jest com `--json --outputFile=…`, sem pacote extra) |
| `checks[].resource` | — | recurso compartilhado (`postgres`): comandos com o mesmo nunca rodam juntos |
| `check_timeout_s` | `600` | tempo limite de cada comando |
| `max_line_length` | `160` | limite de linha das checagens estáticas |
| `protected` | `US*.md`, `EDD*.md`… | arquivos de entrada que nenhum agente altera |
| `skip_baseline` | `false` | não roda a linha de base antes da US |
| `decisions` | `ask` | o que o Passo 0 faz com as decisões de produto em aberto: `ask` para a US até você responder; `assume` nunca para: adota a opção recomendada de cada decisão, segue e lista o que assumiu nas pendências. Com `reservations: stack` (o padrão), a US com decisão assumida vai para a pilha de revisão, não direto para a base |
| `fast_path` | `auto` | via rápida para US trivial: quando o Passo 0 diz `change_type: trivial`, lista até 3 arquivos em `files` e as regras de risco dão nível baixo sem etapa obrigatória, a US roda só Passo 0, o implementador, a verificação executável e um code review (sem especificação, arquiteto, segurança, E2E, aceitação, documentação nem lentes paralelas). Se o diff real passar de 3 arquivos ou o risco subir, a via rápida é desfeita e as etapas seguintes rodam como no fluxo completo. `off` desliga |
| `sessions` | `auto` | uma conversa de agente por US: Passo 0, especificação, arquiteto, implementador e as correções dele retomam a mesma sessão do CLI (Claude `--resume`, Codex `exec resume`) e recebem só o que ela ainda não tem, com o cache do prompt aproveitado. Revisões, portões, lentes, candidatos e frentes paralelas começam sempre do zero. Troca de provider por cota ou sessão perdida recomeça com o prompt completo. Gemini não mantém sessão. `off` desliga |
| `decisions_first` | `false` | roda o Passo 0 de todas as US antes de desenvolver qualquer uma e reúne as decisões de produto em aberto; `faztudo decisions --json` gera o formulário e `faztudo answer --file` responde todas de uma vez. As US sem pergunta seguem; pergunta que surgir depois é assumida (opção recomendada) e listada para revisão |
| `env_setup` | — | comandos `{name, run}` que sobem o que os testes precisam (ex.: `docker compose up -d --wait`); rodam uma vez, antes da primeira US |
| `env_reset` | — | comandos que devolvem o estado de teste ao limpo (ex.: recriar o banco de teste); rodam antes de cada US, para que uma US fora da base não deixe nada para a seguinte |
| `worktree_setup` | — | comandos que preparam cada worktree nova depois que o FazTudo liga ou instala as dependências (ex.: `npx prisma generate`). Use quando o projeto precisa de scripts de ciclo de vida, cliente gerado ou um gerenciador de pacotes que o FazTudo não conhece. Com ele, a falta de dependências na base não para a execução |
| `migration_checks` | — | comandos de migration em banco descartável |
| `benchmark_checks` | — | saída bruta lida pelo especialista de desempenho |
| `benchmarks` | — | linha de base × candidato; veja o README do orquestrador |

As checagens estáticas (legibilidade, sintaxe e gofmt) julgam só o código escrito à mão pelo
projeto, e na legibilidade só as linhas que a US acrescentou. Ficam de fora: arquivos em pastas de
dependência, build ou terceiros (`vendor/`, `vendors/`, `third_party/`, `third-party/`,
`external/`, `node_modules/`, `dist/`, `build/`…), pacotes empacotados (`*.min.*`, `*.bundle.*`,
`*-bundle.*`), arquivos marcados com `linguist-vendored` ou `linguist-generated` no
`.gitattributes` da raiz (padrões no estilo do git, com `**`) e arquivos com marcador de geração nas
primeiras 5 linhas (`Code generated … DO NOT EDIT`, `@generated`, `auto-generated`,
`This file is generated`). Linha longa sozinha não basta: código minificado num arquivo do projeto
continua apontado. Para uma cópia de biblioteca fora dessas pastas, declare-a no `.gitattributes`
(ex.: `libs/sdk/** linguist-vendored`).

Na aceitação funcional, só os cenários do plano decidem a validação. Cenário que o QA acrescenta
fora do plano é informativo: aparece na entrega e no painel com o status dele, mas sem evidência não
deixa a validação inconclusiva. Cenário fora do plano recusado (caso citado que falhou) ainda pede
correção.

## Fluxo e risco

| Campo | Padrão | O que faz |
|---|---|---|
| `flow` | `full` | `full`, `balanced`, `fast`, `audit` ou `custom` |
| `disabled_stages` | — | etapas desligadas no fluxo `custom` |
| `risk_rules` | regras padrão | caminhos, palavras-chave, nível e etapas obrigatórias; `[]` desliga |
| `profiles` | — | perfis de stack: `go`, `angular-nestjs-postgres` |
| `style_blocking` | `false` | estilo apontado na revisão bloqueia a entrega |
| `max_fix_rounds` | `0` (2) | rodadas de correção por portão |
| `max_turns` | `0` | limite de turnos por chamada (Claude) |
| `stop_on_turn_limit` | `false` | turno esgotado para a execução |

## Paralelismo, orçamento e custo

| Campo | Padrão | O que faz |
|---|---|---|
| `sequential` | `false` | US e frentes uma de cada vez |
| `parallel_lenses` | `false` | revisores em paralelo |
| `max_parallel_reviews` | `0` (3) | revisores ao mesmo tempo |
| `max_parallel_agents` | `0` (4) | chamadas de agente ao mesmo tempo, na execução inteira |
| `candidates` | `1` | best-of-N; só com avaliação mostrando ganho |
| `budget` | — | `{max_minutes, max_calls, max_tokens, max_retries, max_retry_wait_s}` |
| `prices`, `prices_version` | — | US$ por milhão de tokens por modelo (`input`, `cached_input`, `output`), para estimar custo; sem `cached_input`, a entrada lida do cache custa o preço de `input` |
| `context_bytes` | `0` (4000) | tamanho de cada artefato repassado entre etapas; o que passar disso é cortado e o prompt aponta o arquivo com a íntegra (pasta do journal, só leitura) |
| `log_limit` | `0` (500) | mensagens de log guardadas por execução |

## Integração e entrega

| Campo | Padrão | O que faz |
|---|---|---|
| `git` | `true` | branch por US, commit por etapa |
| `base_branches` | branch atual | base por repositório (`.` e aninhados) |
| `promote_unverified` | `false` | integra US sem comando executado |
| `reservations` | `stack` | o que fazer com a US **aprovada com ressalvas** (todos os comandos passaram, só uma revisão ficou aberta) ou com **validação inconclusiva** (nada reprovou, mas faltou veredito ou evidência, como um cenário sem caso executado, e algum comando passou): `stack` (o padrão, também quando o campo não existe) a leva para uma pilha de revisão (`faztudo/pilha-…`), sobre a qual as US seguintes e as dependentes são construídas; `block` a deixa fora da base e as dependentes não rodam. US reprovada nunca vai para a pilha. Com a pilha aberta, a base não recebe mais nada na execução; revise a pilha e faça o merge dela. No modo `pr` não há pilha |
| `strict_commands` | `false` | agente que escreve só em provider que restringe comandos |
| `agent_commands` | Playwright | comandos extras liberados aos agentes; `git rm` e `git mv` já são liberados a quem edita |
| `ephemeral_stacks` | `*-e2e-*` | stacks Docker de teste removidas no início e no fim |
| `scm` | local | `{"mode": "pr", "review_from": "alto", "draft": true}` abre PR em vez de integrar |
| `review_provider` | — | provider preferido para as revisões |
| `delivery_retention` | `0` (10) | pacotes de entrega guardados por repositório |

Valores fora do intervalo são recusados com a mensagem do campo; nada é aplicado pela metade.

## Antes de rodar: `faztudo doctor`

`faztudo doctor --repo DIR` confere, sem chamar nenhum modelo, o que faria uma US falhar por motivo
que não é dela: comandos ausentes, testes sem relatório por caso, migrations sem verificação,
ambiente que o FazTudo não prepara nem limpa, pacotes sem dependências instaladas. Em seguida roda `env_setup`, `env_reset`, os comandos
do projeto e os de migration no código atual, e separa falha de ambiente de falha do código.
Sai com código 1 quando há erro. `--static` só lê a configuração; `--json` dá o resultado estruturado.

## Dependências nas worktrees

O git deixa `node_modules`, `.venv` e `venv` fora de cada worktree. Para cada pacote (a raiz, as
pastas de primeiro nível e os repositórios aninhados, as mesmas em que os comandos rodam), o
FazTudo:

1. mantém a pasta, se ela já existe;
2. liga a pasta do repositório, se o lockfile é idêntico ao dele, o que não custa nada;
3. senão, instala a partir do lockfile, sem scripts de ciclo de vida: `npm ci --ignore-scripts`,
   `pnpm`/`yarn`/`bun install --frozen-lockfile --ignore-scripts` ou `uv sync --frozen`;
4. senão, avisa.

Um pacote sem dependências declaradas não precisa de nada. Um pacote sem lockfile próprio é coberto
pelo `node_modules` da raiz (workspaces). Antes de cada verificação, se a US mudou o lockfile, o
link é trocado por uma instalação.

Antes da primeira US, o FazTudo instala no repositório o que falta e tem lockfile. Se um pacote em
que os comandos rodam ficar sem dependências, a execução para antes de chamar qualquer agente. Um
comando que sai com "command not found" (código 127) conta como falha de ambiente: na linha de base
para a US, e na verificação encerra o portão sem rodada de correção.
