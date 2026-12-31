import { describe, expect, it } from "vitest";
import type { ChatModel } from "@flanksource/clicky-ui/chat";
import { switchableModels } from "./ModelSwitch";

const model = (id: string, provider: string, extra: Partial<ChatModel> = {}): ChatModel => ({ id, provider, label: id.toUpperCase(), reasoning: true, ...extra });

describe("switchableModels", () => {
  it("offers each of the provider's models that can run in the run's mode, once", () => {
    const models = [
      model("sol", "openai"),
      model("agent:sol", "openai", { runtime: { model: "sol", mode: "agent" } }),
      model("api:nano", "openai", { runtime: { model: "nano", mode: "api" } }),
      model("old", "openai", { configured: false }),
      model("sonnet", "anthropic"),
    ];
    expect(switchableModels(models, "openai", "agent")).toEqual([{ value: "sol", label: "SOL" }]);
  });
});
