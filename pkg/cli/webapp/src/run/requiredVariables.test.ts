import type { RuntimePreset } from "@flanksource/clicky-ui/ai";
import { describe, expect, it } from "vitest";
import type { PromptDetail } from "../promptData";
import { PROMPT } from "./fixtures";
import { fillInMessage, missingVariables } from "./requiredVariables";

const prompt = (properties: Record<string, unknown>, extra: Partial<PromptDetail> = {}): PromptDetail => ({
  ...PROMPT,
  inputSchema: { type: "object", required: Object.keys(properties), properties },
  ...extra,
});

const names = (...args: Parameters<typeof missingVariables>) => missingVariables(...args).map((field) => field.title);

describe("missingVariables", () => {
  it("names a required variable by the title the form shows, else its name", () => {
    const detail = prompt({ patch: { type: "string", title: "Patch file" }, maxBodyLines: { type: "integer" } });
    expect(names(detail, {})).toEqual(["Patch file", "maxBodyLines"]);
  });

  it.each([undefined, null, "", [], {}])("counts %j as missing", (empty) => {
    expect(names(prompt({ patch: {} }), { variables: { patch: empty } })).toEqual(["patch"]);
  });

  it.each([0, false, "a.patch", ["a"]])("counts %j as filled", (value) => {
    expect(names(prompt({ patch: {} }), { variables: { patch: value } })).toEqual([]);
  });

  it("asks for nothing the server fills in for itself", () => {
    const preset = { id: "ci", name: "CI", scope: "user", spec: { variables: { fromPreset: "x" } } } as unknown as RuntimePreset;
    const detail = prompt(
      { fromSchema: { default: false }, fromInput: {}, fromSpec: {}, fromPreset: {} },
      { inputDefault: { fromInput: "y" } },
    );
    expect(names(detail, { presets: ["ci"], spec: { variables: { fromSpec: 1 } } as never }, [preset])).toEqual([]);
  });

  it("lets an emptied value override a default, as the server does", () => {
    expect(names(prompt({ patch: { default: "a.patch" } }), { variables: { patch: "" } })).toEqual(["patch"]);
  });

  it("requires nothing of a prompt without an input schema", () => {
    expect(names({ ...PROMPT, inputSchema: undefined }, {})).toEqual([]);
  });
});

describe("fillInMessage", () => {
  it.each([
    [["patch"], "Fill in patch"],
    [["patch", "maxBodyLines"], "Fill in patch and maxBodyLines"],
    [["a", "b", "c"], "Fill in a, b and c"],
  ])("joins %j", (titles, message) => {
    expect(fillInMessage(titles.map((title) => ({ name: title, title })))).toBe(message);
  });
});
