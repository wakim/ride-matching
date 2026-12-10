# Instruções para agentes

Você vai implementar uma tarefa deste projeto em paralelo com outros agentes. Siga estas regras.

## Antes de começar

1. Leia `README.md`, `docs/architecture.md`, `docs/conventions.md` e **todos** os arquivos de `docs/contracts/` que a sua tarefa cita.
2. Abra `TODO.md`, escolha uma tarefa com `status: todo` cujas dependências estejam todas `done`.
3. No arquivo da tarefa (`tasks/<ID>-*.md`), mude o frontmatter para `status: in_progress` e `assignee: <seu nome de sessão>`. Esse é o único lugar onde o status vive; não edite o status no `TODO.md`.
4. Crie a branch `task/<ID>-<slug>`.

## Durante

- Os contratos em `docs/contracts/` são a fonte da verdade. Não invente nomes de tópicos, chaves, campos, Updates, tabelas ou variáveis de ambiente.
- Se um contrato estiver errado ou incompleto para a sua tarefa: pare, descreva o problema na seção "Notas do implementador" do arquivo da tarefa e proponha a mudança no contrato no mesmo PR, em commit separado. Não altere contratos silenciosamente.
- Toque só nos arquivos listados em "Arquivos" da tarefa. Arquivos compartilhados (`go.mod`, `go.sum`, `Makefile`, `Tiltfile`) podem receber acréscimos mínimos; descreva-os no PR.
- Use os pacotes de `internal/platform` e `internal/contracts`. Se faltar algo neles, adicione de forma retrocompatível e mencione no PR.
- Escreva os testes pedidos nos critérios de aceite. Uma tarefa sem testes não está pronta.

## Ao terminar

1. Marque cada item de "Critérios de aceite" no arquivo da tarefa.
2. Preencha "Notas do implementador": decisões tomadas, desvios, pendências.
3. Mude para `status: review`. Quem revisar muda para `done`.
4. Abra o PR seguindo `docs/conventions.md#git`.

## Se estiver bloqueado

Mude para `status: blocked`, explique em "Notas do implementador" o que falta e de qual tarefa depende, e escolha outra tarefa.
