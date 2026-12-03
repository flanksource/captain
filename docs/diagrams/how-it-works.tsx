// @live
// How captain works — fan-out on the night theme, for the landing page (wide, 1200px canvas).
// A .prompt file goes into captain, which renders it, runs it on a runtime, checks the
// result with verifiers and records the session. how-it-works-narrow.tsx is the phone
// layout of the same figure.
//
// Layout is inline styles, as in recon's template: a facet template's own Tailwind
// utility classes are not reliably generated. Render with: task docs:diagrams
import { Arrow, Diagram } from '@flanksource/facet';
import { UiLogoClaude, UiLogoGemini, UiLogoOpenai, UiTerminal } from '@flanksource/clicky-ui/icons';
import { Canvas, Card, Chip, Chips, Hub, Line, NIGHT, PromptFile, Tile, Title, column, flow, row } from './night';

export default function HowItWorks() {
  return (
    <Canvas width={1200}>
      <Diagram className="relative">
        {(id) => (
          <>
            <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between' }}>
              <Card id={id('prompt')} label="Input" color={NIGHT.violet} width={250}>
                <Title>review.prompt</Title>
                <PromptFile />
                <div style={{ marginTop: 10 }}>
                  <Line>Frontmatter fixes the model, permissions, budget and inputs</Line>
                </div>
              </Card>

              <Hub id={id('hub')} width={290} />

              <div style={column(40)}>
                <Card id={id('runtimes')} label="Runtimes" color={NIGHT.violet} width={330}>
                  <Title>The agents and models you have</Title>
                  <div style={{ ...row(10), marginBottom: 12 }}>
                    <Tile icon={UiLogoClaude} label="claude" color={NIGHT.text} />
                    <Tile icon={UiLogoOpenai} label="codex" color={NIGHT.text} />
                    <Tile icon={UiLogoGemini} label="gemini" color={NIGHT.text} />
                    <Tile icon={UiTerminal} label="cmux" color={NIGHT.violet} />
                  </div>
                  <Chips>
                    <Chip>api</Chip>
                    <Chip>agent</Chip>
                    <Chip>cli</Chip>
                    <Chip>cmux</Chip>
                  </Chips>
                </Card>
                <Card id={id('verify')} label="Checks" color={NIGHT.green} width={330}>
                  <Title>Verifiers</Title>
                  <Chips>
                    <Chip>shell command</Chip>
                    <Chip>LLM judge</Chip>
                    <Chip>fixture</Chip>
                  </Chips>
                  <div style={{ marginTop: 10 }}>
                    <Line>Each returns a pass or fail verdict</Line>
                  </div>
                </Card>
                <Card id={id('record')} label="Record" color={NIGHT.railEnd} width={330}>
                  <Title>Session record</Title>
                  <Chips>
                    <Chip>history</Chip>
                    <Chip>cost</Chip>
                    <Chip>changes</Chip>
                  </Chips>
                  <div style={{ marginTop: 10 }}>
                    <Line>Searchable and costed per session</Line>
                  </div>
                </Card>
              </div>
            </div>

            <Arrow from={id('prompt')} to={id('hub')} startAnchor="right" endAnchor="left" path="straight" color={NIGHT.rail} strokeWidth={3} headSize={4} dashness={false} />
            <Arrow from={id('hub')} to={id('runtimes')} startAnchor={{ position: 'right', offset: { y: -30 } }} endAnchor="left" {...flow(NIGHT.violet)} />
            <Arrow from={id('hub')} to={id('verify')} startAnchor="right" endAnchor="left" {...flow(NIGHT.green)} />
            <Arrow from={id('hub')} to={id('record')} startAnchor={{ position: 'right', offset: { y: 30 } }} endAnchor="left" {...flow(NIGHT.railEnd)} />
          </>
        )}
      </Diagram>
    </Canvas>
  );
}
