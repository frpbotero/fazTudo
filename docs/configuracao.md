# Configuração da política

A política fica por repositório no `config.json` do FazTudo (painel → *Portões de qualidade*,
`faztudo policy show | apply --file politica.json`, ou `PUT /api/workspace/policy`). Todo campo é
opcional: o que faltar usa o padrão. Exemplos prontos em [exemplos/](exemplos/).

## Verificação

| Campo | Padrão | O que faz |
|---|---|---|
| `auto_checks` | `true` | usa os comandos detectados nos manifestos |
| `checks` | `[]` | comandos `{name, run, report?, resource?}` quando `auto_checks` é `false` |
| `checks[].report` | — | relatório por caso: `{"format": "go-json"}`, `{"format": "junit", "path": "…"}`, `{"format": "playwright-json", "path": "…"}` ou `{"format": "jest-json", "path": "…"}` (Jest com `--json --outputFile=…`, sem pacote extra) |
| `checks[].resource` | — | recurso compartilhado (`postgres`): comandos com o mesmo nunca rodam juntos |
| `check_timeout_s` | `600` | tempo limite de cada comando |
| `max_line_length` | `160` | limite de linha das checagens estáticas |
| `protected` | `US*.md`, `EDD*.md`… | arquivos de entrada que nenhum agente altera |
| `skip_baseline` | `false` | não roda a linha de base antes da US |
| `decisions` | `ask` | o que o Passo 0 faz com as decisões de produto em aberto: `ask` para a US até você responder; `assume` nunca para: adota a opção recomendada de cada decisão, segue e lista o que assumiu nas pendências. Com `reservations: stack`, a US com decisão assumida vai para a pilha de revisão, não direto para a base |
| `fast_path` | `auto` | via rápida para US trivial: quando o Passo 0 diz `change_type: trivial`, lista até 3 arquivos em `files` e as regras de risco dão nível baixo sem etapa obrigatória, a US roda só Passo 0, o implementador, a verificação executável e um code review (sem especificação, arquiteto, segurança, E2E, aceitação, documentação nem lentes paralelas). Se o diff real passar de 3 arquivos ou o risco subir, a via rápida é desfeita e as etapas seguintes rodam como no fluxo completo. `off` desliga |
| `sessions` | `auto` | uma conversa de agente por US: Passo 0, especificação, arquiteto, implementador e as correções dele retomam a mesma sessão do CLI (Claude `--resume`, Codex `exec resume`) e recebem só o que ela ainda não tem, com o cache do prompt aproveitado. Revisões, portões, lentes, candidatos e frentes paralelas começam sempre do zero. Troca de provider por cota ou sessão perdida recomeça com o prompt completo. Gemini não mantém sessão. `off` desliga |
| `decisions_first` | `false` | roda o Passo 0 de todas as US antes de desenvolver qualquer uma e reúne as decisões de produto em aberto; `faztudo decisions --json` gera o formulário e `faztudo answer --file` responde todas de uma vez. As US sem pergunta seguem; pergunta que surgir depois é assumida (opção recomendada) e listada para revisão |
| `env_setup` | — | comandos `{name, run}` que sobem o que os testes precisam (ex.: `docker compose up -d --wait`); rodam uma vez, antes da primeira US |
| `env_reset` | — | comandos que devolvem o estado de teste ao limpo (ex.: recriar o banco de teste); rodam antes de cada US, para que uma US fora da base não deixe nada para a seguinte |
| `migration_checks` | — | comandos de migration em banco descartável |
| `benchmark_checks` | — | saída bruta lida pelo especialista de desempenho |
| `benchmarks` | — | linha de base × candidato; veja o README do orquestrador |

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
| `reservations` | `block` | o que fazer com a US **aprovada com ressalvas** (todos os comandos passaram, só uma revisão ficou aberta): `block` a deixa fora da base; `stack` a leva para uma pilha de revisão (`faztudo/pilha-…`), sobre a qual as US seguintes são construídas. Com a pilha aberta, a base não recebe mais nada na execução; revise a pilha e faça o merge dela |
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
ambiente que o FazTudo não prepara nem limpa. Em seguida roda `env_setup`, `env_reset`, os comandos
do projeto e os de migration no código atual, e separa falha de ambiente de falha do código.
Sai com código 1 quando há erro. `--static` só lê a configuração; `--json` dá o resultado estruturado.
