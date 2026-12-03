import { useEffect, useId, useState } from "react";
import { UiCheck, UiCopy } from "@flanksource/clicky-ui/icons";
import { cn } from "../magicui/utils";
import { INSTALL_TARGETS, LINKS, installCommand } from "./content";

const COPIED_MS = 2000;

// The default target renders on the server, so the command is readable and
// selectable before hydration; the platform toggle and copy button need JS.
export default function InstallCommand() {
  const [targetId, setTargetId] = useState(INSTALL_TARGETS[0]!.id);
  const [copied, setCopied] = useState(false);
  const labelId = useId();
  const target = INSTALL_TARGETS.find((candidate) => candidate.id === targetId);
  if (!target) throw new Error(`unknown install target ${targetId}`);
  const command = installCommand(target);

  useEffect(() => {
    if (!copied) return;
    const timer = window.setTimeout(() => setCopied(false), COPIED_MS);
    return () => window.clearTimeout(timer);
  }, [copied]);

  const copy = async () => {
    await navigator.clipboard.writeText(command);
    setCopied(true);
  };

  return (
    <div className="w-full max-w-2xl">
      <div className="mb-2 flex flex-wrap items-center gap-x-3 gap-y-2">
        <span id={labelId} className="font-mono text-eyebrow text-night-subtle uppercase">
          Install
        </span>
        <div role="radiogroup" aria-labelledby={labelId} className="flex flex-wrap gap-1">
          {INSTALL_TARGETS.map((candidate) => (
            <button
              key={candidate.id}
              type="button"
              role="radio"
              aria-checked={candidate.id === targetId}
              onClick={() => setTargetId(candidate.id)}
              className={cn(
                "min-h-10 cursor-pointer rounded-full sm:min-h-8 border px-3 font-mono text-xs transition-colors",
                candidate.id === targetId
                  ? "border-night-control bg-night-raised text-night-text"
                  : "border-transparent text-night-muted hover:text-night-text",
              )}
            >
              {candidate.label}
            </button>
          ))}
        </div>
      </div>
      <div className="flex items-stretch overflow-hidden rounded-control border border-night-edge bg-night-card">
        <pre className="m-0 min-w-0 flex-1 overflow-x-auto px-4 py-3 font-mono text-[13px] leading-6 text-night-text">
          <span className="mr-2 text-night-subtle select-none" aria-hidden="true">
            $
          </span>
          {command}
        </pre>
        <button
          type="button"
          onClick={copy}
          aria-label={copied ? "Copied install command" : "Copy install command"}
          className="flex w-12 shrink-0 cursor-pointer items-center justify-center border-l border-night-edge text-night-muted transition-colors hover:bg-night-raised hover:text-night-text"
        >
          {copied ? <UiCheck className="h-5 w-5 text-night-green" /> : <UiCopy className="h-5 w-5" />}
        </button>
      </div>
      <p className="mt-2 mb-0 text-sm text-night-subtle">
        Extracts the <code className="font-mono text-night-muted">captain</code> binary into the current directory.{" "}
        <a href={LINKS.releases} className="text-night-purple underline-offset-4 hover:underline">
          All releases
        </a>
      </p>
      <span className="sr-only" aria-live="polite">
        {copied ? "Install command copied" : ""}
      </span>
    </div>
  );
}
