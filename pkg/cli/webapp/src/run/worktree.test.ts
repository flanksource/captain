import { describe, expect, it } from "vitest";
import { withNewWorktree, withoutWorktree, worktreeChoice } from "./worktree";

const CHOICE = { base: "main", prefix: "captain", carryUncommitted: true };

describe("run worktree", () => {
  it("asks for a kept worktree of the directory's repository", () => {
    expect(withNewWorktree({ model: "claude-opus-5-6" }, "/repo", CHOICE)).toEqual({
      model: "claude-opus-5-6",
      setup: {
        checkout: {
          mode: "local",
          path: "/repo",
          worktree: { mode: "new", keep: true, uncommitted: "clone", base: "main", prefix: "captain" },
        },
      },
    });
  });

  it("reads back the choice it wrote", () => {
    expect(worktreeChoice(withNewWorktree({}, "/repo", CHOICE))).toEqual(CHOICE);
  });

  it("returns to the checkout without dropping other setup", () => {
    const spec = withNewWorktree({ setup: { dotenv: [".env"] } }, "/repo", CHOICE);
    expect(withoutWorktree(spec)).toEqual({ setup: { dotenv: [".env"] } });
    expect(withoutWorktree(withNewWorktree({}, "/repo", CHOICE))).toEqual({});
    expect(worktreeChoice(undefined)).toBeUndefined();
  });
});
