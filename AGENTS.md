# Instructions for agents

You will implement one task of this project in parallel with other agents. Follow these rules.

## Before you start

1. Read `README.md`, `docs/architecture.md`, `docs/conventions.md` and **all** files in `docs/contracts/` that your task cites.
2. Open `TODO.md`, pick a task with `status: todo` whose dependencies are all `done`.
3. In the task file (`tasks/<ID>-*.md`), change the frontmatter to `status: in_progress` and `assignee: <your session name>`. That is the only place where the status lives; do not edit the status in `TODO.md`.
4. Create the branch `task/<ID>-<slug>`.

## During

- The contracts in `docs/contracts/` are the source of truth. Do not invent topic names, keys, fields, Updates, tables or environment variables.
- If a contract is wrong or incomplete for your task: stop, describe the problem in the "Implementer notes" section of the task file and propose the contract change in the same PR, in a separate commit. Do not change contracts silently.
- Touch only the files listed in "Files" of the task. Shared files (`go.mod`, `go.sum`, `Makefile`, `deploy/kind/**`) may receive minimal additions; describe them in the PR.
- Use the packages from `internal/platform` and `internal/contracts`. If something is missing there, add it in a backward-compatible way and mention it in the PR.
- Automated tests are out of scope: do not write tests. Verify the work with build, lint and the manual checks in "How to test".

## When you finish

1. Check off each item of "Acceptance criteria" in the task file.
2. Fill in "Implementer notes": decisions made, deviations, open items.
3. Change to `status: review`. Whoever reviews it changes it to `done`.
4. Open the PR following `docs/conventions.md#git`.

## If you are blocked

Change to `status: blocked`, explain in "Implementer notes" what is missing and which task it depends on, and pick another task.
