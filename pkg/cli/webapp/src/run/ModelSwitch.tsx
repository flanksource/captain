import { Combobox } from "@flanksource/clicky-ui/components";
import type { ChatModel } from "@flanksource/clicky-ui/chat";

/** The models a live run can move to: its own provider's, in the mode it runs in. */
export function switchableModels(models: ChatModel[], provider?: string, mode?: string) {
  const options = new Map<string, string>();
  for (const model of models) {
    const value = model.runtime?.model ?? model.id;
    if (model.provider !== provider || model.configured === false) continue;
    if (model.runtime?.mode && model.runtime.mode !== mode) continue;
    if (!options.has(value)) options.set(value, model.label);
  }
  return Array.from(options, ([value, label]) => ({ value, label }));
}

/** Changes the model a live run answers with from its next response. */
export function ModelSwitch({
  model,
  options,
  disabled,
  onChange,
}: {
  model: string;
  options: { value: string; label: string }[];
  disabled: boolean;
  onChange: (model: string) => void;
}) {
  const listed = options.some((option) => option.value === model) ? options : [{ value: model, label: model }, ...options];
  return (
    <Combobox
      ariaLabel="Model"
      value={model}
      options={listed}
      onChange={(next) => {
        if (next && next !== model) onChange(next);
      }}
      allowCustomValue={false}
      clearable={false}
      disabled={disabled}
      className="w-44"
    />
  );
}
