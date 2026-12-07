# Solução de problemas

Comece por `faztudo doctor --repo DIR`: ele aponta a maior parte das causas abaixo antes de qualquer execução.

| Sintoma | Causa provável | O que fazer |
|---|---|---|
| "outra janela do FazTudo já está executando neste repositório" | outra janela ou console roda no mesmo repositório | espere terminar ou pare a outra execução |
| A execução não começa: "nenhum provider disponível atende às exigências" | `strict_commands` ligado e só o Codex instalado, ou nenhum CLI no PATH | instale o Claude/Gemini CLI ou desligue `strict_commands` |
| Critérios aparecem como "só código de saída" | nenhum comando declara `report` | configure o relatório por caso (veja [configuracao.md](configuracao.md)) |
| Critério "sem relatório" | o arquivo do relatório não existe, é anterior ao comando ou é ilegível | confira `report.path`, relativo à raiz do repositório |
| Bug com reprodução "inconclusiva" | os testes novos falham só por compilação ou dependência ausente na worktree | escreva o teste para falhar por comportamento; confira se as dependências existem no repositório |
| Verificação das migrations ou desempenho "inconclusivo" | faltam `migration_checks` ou `benchmarks` | configure os comandos do projeto |
| Benchmark "inconclusivo" por ruído | a máquina variou mais que `max_noise_pct` | aumente `repeat`, feche processos pesados ou suba o limite com cuidado |
| A execução para na linha de base com "ambiente indisponível" | um serviço que os comandos do projeto usam está fora do ar ou sem configuração: banco parado, banco de teste não criado, credencial errada, Docker parado | suba o serviço (ex.: `docker compose up -d`), crie o banco de teste e use *Continuar de onde parou*; a linha de base roda de novo |
| A execução para na linha de base com "N de M casos falharam antes de qualquer mudança" | quase toda a suíte falha no código da base: em geral o banco de teste ficou com as migrations de uma US que não entrou na base | recrie o banco de teste (ex.: `DROP DATABASE … ; CREATE DATABASE …`) e use *Continuar de onde parou*; uma US de correção de bug segue mesmo assim |
| Agente diz que não pode rodar um comando | só os comandos do projeto, ferramentas de teste e `git rm`/`git mv` são liberados; os que sobem a stack (e2e) ficam com o orquestrador | acrescente o comando em `agent_commands` |
| US reprovada por causa já resolvida (ambiente, comando que faltava) | a implementação está pronta na branch da US, só o julgamento ficou velho | `faztudo revalidate --story N` roda de novo comandos, migrations, revisões e QA sobre o código já feito, sem desenvolver a US outra vez |
| Uma US reprovada na revisão ou inconclusiva para todas as que dependem dela | `reservations` está em `block` | remova o campo ou use `"reservations": "stack"` (o padrão): com os comandos verdes, a US vai para a pilha de revisão e as dependentes continuam |
| "Orçamento da execução atingido" | um limite de `budget` foi alcançado | aumente o limite e use *Continuar de onde parou* |
| Integração parcial | o merge entrou num repositório aninhado e falhou no principal | resolva o conflito na base e use *Reconciliar integração* |
| PR não abre | `gh` sem login, remoto não é GitHub ou há repositórios aninhados | `gh auth status`; Bitbucket ainda não é suportado |
| Retomada refaz mais do que o esperado | o manifesto mudou (política, prompts, documento, branch) | o motivo está no log e em `resume_checks` |
| Etapa "não aplicável" que você esperava ver | o fluxo a desligou ou o arquiteto não a escolheu | `faztudo why --story N` mostra o motivo de cada etapa |

Logs da execução ficam no painel e em `faztudo logs`; o pacote de entrega em `entregas/` traz a
evidência completa de cada US.

## Conferir uma mudança de regra num caso real

`faztudo replay --file ~/.config/faztudo/runs/<id>.json` julga de novo uma execução salva com as
regras da versão instalada, sem chamar modelo nem rodar comando: mostra, por US, a validação
gravada, a que sairia agora e cada julgamento que mudou (cenário do QA, dono de um teste ausente).
`--stack` aplica a política de pilha de revisão. As respostas dos agentes e os resultados dos
comandos são os gravados: serve para conferir o julgamento do FazTudo, não o que os agentes fariam
de diferente.
