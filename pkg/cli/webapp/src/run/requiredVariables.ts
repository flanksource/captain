import type { AIPromptRunValue, RuntimePreset } from "@flanksource/clicky-ui/ai";
import type { PromptDetail } from "../promptData";

export type MissingVariable = {
  name: string;
  /** What the variables form labels it. */
  title: string;
};

type Variables = Record<string, unknown>;

/**
 * The required inputs a run would be refused for. A value on the form wins, even
 * an empty one; without one the server fills in a default from the input schema,
 * the prompt's input defaults, or the variables of the spec or a selected preset.
 */
export function missingVariables(prompt: PromptDetail, value: AIPromptRunValue, presets: RuntimePreset[] = []): MissingVariable[] {
  const schema = prompt.inputSchema as
    | { required?: string[]; properties?: Record<string, { title?: string; default?: unknown }> }
    | undefined;
  if (!schema?.required) return [];
  const selected = value.presets ?? prompt.run.presets ?? [];
  const inherited: Variables[] = [
    prompt.inputDefault,
    specVariables(value.spec),
    ...presets.filter((preset) => selected.includes(preset.id) || selected.includes(preset.name)).map((preset) => specVariables(preset.spec)),
  ].filter((variables) => variables !== undefined);

  return schema.required.flatMap((name) => {
    const property = schema.properties?.[name];
    const supplied = value.variables?.[name];
    const filled =
      supplied === undefined
        ? property?.default !== undefined || inherited.some((variables) => variables[name] !== undefined)
        : !isEmpty(supplied);
    return filled ? [] : [{ name, title: property?.title ?? name }];
  });
}

export function fillInMessage(missing: MissingVariable[]) {
  const titles = missing.map((field) => field.title);
  const last = titles.pop();
  return `Fill in ${titles.length ? `${titles.join(", ")} and ${last}` : last}`;
}

// The server accepts `spec.variables`, which clicky-ui's spec type does not list.
function specVariables(spec: object | undefined): Variables | undefined {
  return (spec as { variables?: Variables } | undefined)?.variables;
}

/** As the variables form decides what is still empty: 0 and false are values. */
function isEmpty(value: unknown): boolean {
  if (value === null || value === "") return true;
  return typeof value === "object" && Object.values(value).every(isEmpty);
}
