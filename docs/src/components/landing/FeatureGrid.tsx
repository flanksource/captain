import type { ComponentType, ReactNode } from "react";
import {
  UiArrowRight,
  UiBrowser,
  UiColumns,
  UiCurrencyDollar,
  UiFileCode,
  UiLogoGo,
  UiSealCheck,
} from "@flanksource/clicky-ui/icons";
import { MagicCard } from "../magicui/magic-card";
import { cn } from "../magicui/utils";
import { LINKS } from "./content";

type Glyph = ComponentType<{ className?: string }>;

type Feature = { title: string; body: ReactNode; href: string; cta: string; icon: Glyph; wide?: boolean };

const Code = ({ children }: { children: ReactNode }) => (
  <code className="rounded bg-night-raised px-1.5 py-0.5 font-mono text-[0.85em] text-night-text">{children}</code>
);

// Value pillars from gtm/products/captain/messaging.md, plus the Go embedding seam from the README.
const FEATURES: Feature[] = [
  {
    title: "Prompts are files you can review",
    body: (
      <>
        A <Code>.prompt</Code> file's frontmatter sets the model, permissions, budget and inputs. <Code>captain prompt render</Code> shows
        the effective request before anything runs, and the file is versioned and reviewed with the rest of the repository.
      </>
    ),
    href: LINKS.promptFormat,
    cta: "Prompt format",
    icon: UiFileCode,
    wide: true,
  },
  {
    title: "Verify the work",
    body: (
      <>
        <Code>captain verify</Code> runs shell commands, LLM-judge prompts or fixtures as pass/fail checks.
      </>
    ),
    href: LINKS.verification,
    cta: "Verification",
    icon: UiSealCheck,
  },
  {
    title: "Compare models",
    body: (
      <>
        <Code>-M</Code> runs one prompt once per runtime in parallel, e.g. <Code>agent:sonnet</Code> beside <Code>agent:gpt-6.2-sol</Code>.
      </>
    ),
    href: LINKS.promptCli,
    cta: "Prompt CLI",
    icon: UiColumns,
  },
  {
    title: "History and cost per session",
    body: (
      <>
        Search Claude and Codex tool history, group token cost by session, model, day or tool, and list what a session changed with{" "}
        <Code>captain changes</Code>.
      </>
    ),
    href: LINKS.sessions,
    cta: "Sessions",
    icon: UiCurrencyDollar,
    wide: true,
  },
  {
    title: "Local workbench",
    body: (
      <>
        <Code>captain serve --open</Code> starts the embedded API and prompt workbench in your browser.
      </>
    ),
    href: LINKS.serve,
    cta: "Serve",
    icon: UiBrowser,
  },
  {
    title: "Embed the runtime in Go",
    body: (
      <>
        Go hosts call <Code>promptrun.Preflight</Code> and <Code>promptrun.Run</Code> with a resolved spec, timeout and recording settings.
        Gavel runs its TODOs through the same seam.
      </>
    ),
    href: LINKS.embedding,
    cta: "Embedding a run",
    icon: UiLogoGo,
    wide: true,
  },
];

export default function FeatureGrid() {
  return (
    <ul className="m-0 grid list-none gap-4 p-0 md:grid-cols-3">
      {FEATURES.map(({ title, body, href, cta, icon: Icon, wide }) => (
        <li key={title} className={cn("flex", wide && "md:col-span-2")}>
          <a href={href} className="group block w-full rounded-card no-underline">
            <MagicCard className="h-full rounded-card" gradientColor="#1b2350" gradientFrom="#c45125" gradientTo="#f2a477">
              <div className="flex h-full flex-col gap-3 p-6">
                <span className="flex h-10 w-10 items-center justify-center rounded-xl bg-night-rail/15 text-night-purple">
                  <Icon className="h-5 w-5" />
                </span>
                <h3 className="m-0 text-heading text-night-text">{title}</h3>
                <p className="m-0 leading-relaxed text-night-muted">{body}</p>
                <span className="mt-auto inline-flex items-center gap-1.5 pt-2 text-sm font-medium text-night-purple">
                  {cta}
                  <UiArrowRight className="h-4 w-4 transition-transform group-hover:translate-x-1" />
                </span>
              </div>
            </MagicCard>
          </a>
        </li>
      ))}
    </ul>
  );
}
