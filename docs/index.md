# Afon

**Plan, apply, render, and roll back Kubernetes changes from one flow file.**
Local-first CLI with release records.

Afon is a local CLI: one `flow.yaml` declares your pipeline, `plan` shows
the diff without mutating anything, `apply` executes with readiness waits
and release records, and `rollback` replays what actually landed.

> [!NOTE]
> **Early, learning project.** `inspect`, the flow engine, the Kubernetes
> driver, release records with rollback, and the `git-source` /
> `image-build` pipeline nodes exist today. The plugin runtime and web UI
> do not — see the [README status table](../README.md#status).

## 60 seconds, no cluster

```bash
afon validate -f examples/fake-driver/flow.yaml   # parse + compile
afon plan    -f examples/fake-driver/flow.yaml    # cold: will-run + known-after-apply
afon apply   -f examples/fake-driver/flow.yaml    # runs against local fake state
afon plan    -f examples/fake-driver/flow.yaml    # warm: cached + none
```

## Where to go next

| I want to… | Go to |
|---|---|
| Understand what Afon is and when to use it | [Overview](getting-started/overview.md) |
| Install it and run "Hello World" | [Installation](getting-started/installation.md) → [Quickstart](getting-started/quickstart.md) |
| Learn the mental model (actions, plans, cache, releases) | [Concepts](concepts/actions-and-resources.md) |
| Write my own flow | [Write a flow](guides/write-a-flow.md) |
| Copy a working example | [Recipes](guides/recipes.md) |
| Look up a command, flag, node or schema field | [CLI reference](reference/cli.md) |
| Fix an error I hit | [Troubleshooting](guides/troubleshooting.md) |

## Documentation map

```
getting-started/   onboarding: requirements, install, quickstart, project tour
concepts/          the mental model: how Afon thinks about delivery
guides/            how-to: author flows, recipes, local dev, troubleshooting
reference/         lookup: CLI, schema, node types, release records, glossary
design.md          design decisions and their history (kaniko pivot, PSA, …)
```

## Viewing these docs locally

The site is plain markdown served by [docsify](https://docsify.js.org/) —
no build step:

```bash
npx docsify-cli serve docs     # then open http://localhost:3000
```

or read the `.md` files directly on GitHub.
