import type { ComboboxOption } from "@flanksource/clicky-ui/components";
import type { ChatModel } from "@flanksource/clicky-ui/chat";
import type { PromptSelectionSummary, PromptSummary } from "./promptData";
import { SCRATCH_PROMPT_ID } from "./promptDetailState";
import { namedPromptSummary, type NamedPrompt } from "./promptNames";

const SOURCE_GROUP_ORDER = ["embedded", "local", "executed"];

export function resolveProvider(
  models: ChatModel[],
  model?: string,
): string | undefined {
  if (!model) return undefined;
  return models.find(
    (candidate) =>
      candidate.runtime?.model === model ||
      candidate.runtime?.id === model ||
      candidate.id === model,
  )?.provider;
}

export function promptOptions(
  prompts: PromptSummary[],
  selected?: PromptSelectionSummary,
  executed: NamedPrompt[] = [],
): ComboboxOption[] {
  const all: PromptSelectionSummary[] = [
    ...prompts,
    ...executed.map(namedPromptSummary),
  ];
  if (selected && !all.some((prompt) => prompt.id === selected.id)) {
    all.push(selected);
  }
  return [...all]
    .sort(
      (a, b) =>
        sourceRank(a) - sourceRank(b) || a.name.localeCompare(b.name),
    )
    .map((prompt) => ({
      value: prompt.id,
      label: prompt.name,
      // The scratch prompt leads the list on its own, with no source to name.
      ...(prompt.id === SCRATCH_PROMPT_ID ? {} : { group: prompt.sourceKind }),
      title: prompt.description || prompt.relPath,
    }));
}

function sourceRank({ id, sourceKind }: PromptSelectionSummary) {
  if (id === SCRATCH_PROMPT_ID) return -1;
  const rank = SOURCE_GROUP_ORDER.indexOf(sourceKind);
  return rank === -1 ? SOURCE_GROUP_ORDER.length : rank;
}
