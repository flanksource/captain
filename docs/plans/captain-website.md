# captain website storyboard

Draft for review · Existing Astro homepage at `/` and its handoff to `/quickstart/`

Help an engineer who already uses Claude Code or Codex repeat a package review in their own repository. The primary action is **Run your first prompt**. It opens the quick start. The public page never sends a request to a model.

## What changes

The current hero lists commands without showing their results. Its file uses `{{target}}` without supplying a value. The last panel switches to explaining a repository. Keep the approved headline, night palette, runtime strip and architecture diagram. Carry one file through the page and let the reader see what changes at each step.

## Opening frame

```text
captain          Docs    Prompts    Verification    Sessions       GitHub
─────────────────────────────────────────────────────────────────────────
                  Open source · Go CLI and runtime
              Run, record and verify AI agent prompts.

       Save a code review in your repo. Preview the request, run it
        with Claude Code or Codex, and see what each run cost.

                [ Run your first prompt ]   Read the docs ↗

┌─ review.prompt ─────────────────┬─ Request preview ────────────────────┐
│ model: agent:sonnet             │ Review pkg/promptrun for correctness.│
│ permissions:                    │ Report findings with file paths and  │
│   access: read-only             │ lines.                               │
│ …                               │                                      │
│ Review {{target}} …             │ Preview only · No model call         │
└─────────────────────────────────┴──────────────────────────────────────┘
```

This sketch abbreviates the file. Render the complete quick-start example in selectable text. Pair the variable and resolved path with the same underline. Show the command beneath the preview. Keep the install picker in the closing section.

## Scroll sequence

| Frame | On-page copy | What the reader sees and can do |
| --- | --- | --- |
| 1 · Preview | **See what the agent will receive.** | The opening panel shows the user message from the rendered request. A disclosure reveals the exact command and sanitized JSON. Link to [Prompt format](/prompts/format/). |
| 2 · Choose | **Use the agents you already have.** | Keep local agents and API providers in separate rows. Explain that local agents use their CLI login and APIs require credentials. Show `captain whoami --models=false` and [Configure a runtime](/configuration/). |
| 3 · Compare | **One review, two runs.** | Keep the file and target fixed. Highlight the two `-M` flags. Show two recorded answers side by side with runtime labels and the first cited file and line from each, where available. Link to [Prompt CLI](/prompts/cli/). |
| 4 · Check | **Does the package pass its tests?** | Show the local test command, its exit status and a short output excerpt. Explain that this checks the working tree. A passing test cannot establish whether a review finding is correct. Link to [Verification](/agents/verification/). |
| 5 · Inspect | **What did each run cost?** | Pair a cropped local session view with its history and cost commands. Show the selected runtime, tools and recorded usage. Label estimates and unavailable data. Link to [Sessions](/sessions/) and [Open the workbench](/serve/). |
| 6 · Explain | **How captain runs a prompt.** | Reuse the wide and narrow diagrams. Caption the optional verification step. Reduce the feature grid to secondary paths for Go embedding, sandboxes and hooks. |
| 7 · Start | **Review a package in your repository.** | Show the platform selector and copyable install command. Explain that extraction leaves the binary in the current directory. Repeat **Run your first prompt** to [Quick start](/quickstart/). |

## Source material for the frames

Use the full `review.prompt` from `docs/src/pages/quickstart.mdx`. Keep its read-only permission, timeout and input default. Use the same explicit override in each command. The example assumes the captain repository root.

```sh
captain prompt render review.prompt -V target=pkg/promptrun --json
captain prompt run review.prompt -V target=pkg/promptrun -M agent:sonnet -M agent:gpt-6.2-sol
captain verify --command 'go test ./pkg/promptrun'
captain history --summary
captain cost --group-by model
```

- Check the render result for validation errors before extracting the user message. Keep versioned model IDs in commands only and check both selectors against the catalog at capture time.
- Use authorized public-repo recordings. Remove private paths, identifiers and credentials. Record the repository revision and capture date alongside the examples.
- Cost grouped by model can include unrelated sessions. Use an isolated recording or label the total's scope. Omit any result without evidence and show the corresponding command alone.
- The workbench capture comes from local `captain serve --open` with PostgreSQL configured. Link to the guide from the public site. Keep local app routes out of public navigation.

## Implementation order

1. Share the complete file and command strings between `docs/src/components/landing/content.ts` and the quick start. In the guide, lead with preview, then a single configured runtime, then the optional comparison. Tell readers to substitute a package in their repository.
2. Recompose `Hero.astro` and `docs/src/pages/index.astro`. Move `InstallCommand` below the story, remove the unrelated closing command and retain `SiteHeader`, `SiteFooter` and the existing docs routes.
3. Add the recorded comparison and check output as static HTML. Use native disclosures for longer excerpts. Edit `FeatureGrid.tsx` to remove duplicate claims and keep `RuntimeStrip.astro` aligned with provider registrations.
4. Use existing night tokens and hairline borders. Keep one subtle grid effect in the hero. Remove competing shine and beam effects. No autoplay, scroll locking or animated typing.

## Acceptance for implementation

- At 1440 × 900 and 390 × 844 the headline, lead and primary action fit in the first viewport. On phones stack file, preview and labelled run results in reading order.
- The page works with JavaScript disabled for reading and navigation. Keyboard users can open every disclosure. Reduced motion leaves every result visible. Long commands scroll inside their panels.
- The same target appears in the file preview, both run requests and the test command. No sample implies a guaranteed finding, price or winner.
- Check the quick-start handoff from a fresh install through preview without requiring two providers. Run `pnpm --dir docs check` and `pnpm --dir docs build`, then inspect desktop and mobile with agent-browser during implementation.
