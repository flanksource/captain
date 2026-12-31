import { useState } from "react";
import { familiesFromRuntimeCatalog, type AIPromptRunValue } from "@flanksource/clicky-ui/ai";
import type { PromptDetail } from "../promptData";
import { SCRATCH_PROMPT } from "../promptDetailState";
import {
  BRANCHES,
  MODELS,
  MONITOR_FIXTURES,
  PLACE,
  PLACE_WITHOUT_GIT,
  PROMPT,
  PROMPTS,
  RUNTIMES,
  RUN_VALUE,
} from "./fixtures";
import { CompareColumns, useSideBySide } from "./CompareLayout";
import { RunMonitor } from "./RunMonitor";
import { RunSetup } from "./RunSetup";
import { withNewWorktree } from "./worktree";

const SETUP_FIXTURES = ["setup", "setup-worktree", "setup-one-off", "setup-missing-variables", "setup-error", "setup-no-git"];

/** Design states of the run page, at `/run?fixture=<name>` under the dev server. */
export default function RunFixturePage({ search }: { search: string }) {
  const name = new URLSearchParams(search).get("fixture");
  const monitor = name ? MONITOR_FIXTURES[name] : undefined;
  const members = monitor?.members ?? [];
  const sideBySide = useSideBySide(members.length);
  if (name && SETUP_FIXTURES.includes(name)) return <SetupFixture key={name} name={name} />;
  if (monitor && sideBySide) {
    const { members: _, ...run } = monitor;
    return (
      <CompareColumns ids={members.map((member) => member.id)}>
        {(id, index) => (
          <RunMonitor
            {...run}
            run={{ ...run.run, title: members[index]!.label, phase: members[index]!.phase }}
            activeMember={id}
            showTheme={index === members.length - 1}
          />
        )}
      </CompareColumns>
    );
  }
  if (monitor) return <RunMonitor key={name} {...monitor} />;
  return (
    <main className="mx-auto max-w-xl space-y-density-3 p-density-6 text-sm">
      <h1 className="font-semibold">Run page states</h1>
      <ul className="space-y-density-1">
        {[...SETUP_FIXTURES, ...Object.keys(MONITOR_FIXTURES)].map((fixture) => (
          <li key={fixture}>
            <a className="text-primary underline" href={`/run?fixture=${fixture}`}>{fixture}</a>
          </li>
        ))}
      </ul>
    </main>
  );
}

function SetupFixture({ name }: { name: string }) {
  const place = name === "setup-no-git" ? PLACE_WITHOUT_GIT : PLACE;
  const [prompt, setPrompt] = useState<PromptDetail>(name === "setup-one-off" ? SCRATCH_PROMPT : PROMPT);
  const [value, setValue] = useState<AIPromptRunValue>(() =>
    name === "setup-worktree"
      ? { ...RUN_VALUE, spec: withNewWorktree(RUN_VALUE.spec, place.directory, { base: "main", prefix: "captain", carryUncommitted: false }) }
      : name === "setup-missing-variables"
        ? { ...RUN_VALUE, variables: {} }
        : RUN_VALUE,
  );
  const [preview, setPreview] = useState<string>();
  return (
    <RunSetup
      place={place}
      prompts={PROMPTS}
      prompt={prompt}
      onSelectPrompt={(id) => setPrompt(PROMPTS.find((item) => item.id === id) ?? SCRATCH_PROMPT)}
      value={value}
      onChange={setValue}
      editor={{ models: MODELS, families: familiesFromRuntimeCatalog(RUNTIMES) }}
      branches={BRANCHES}
      {...(preview === undefined ? {} : { preview })}
      {...(name === "setup-error" ? { error: "prompt variables: target: value is required" } : {})}
      onPreview={() => setPreview("Review pkg/cli for correctness bugs of high severity and fix them.")}
      onRun={() => window.location.assign("/run?fixture=running")}
    />
  );
}
