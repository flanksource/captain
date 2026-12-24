// @live
// How captain works — phone layout (440px canvas) of how-it-works.tsx, read top to bottom:
// the prompt file, captain, the runtime it runs on, the verifiers, the session record.
// A 1200px figure would scale below 30% on a 390px screen; this one stays near 80%.
// Render with: task docs:diagrams
import { Arrow, Diagram } from '@flanksource/facet';
import { UiLogoClaude, UiLogoGemini, UiLogoOpenai, UiTerminal } from '@flanksource/clicky-ui/icons';
import { Canvas, Card, Chip, Chips, Hub, Line, NIGHT, PromptFile, Tile, Title, column, flow, row } from './night';

const WIDTH = 360;

export default function HowItWorksNarrow() {
  return (
    <Canvas width={440}>
      <Diagram className="relative">
        {(id) => (
          <>
            <div style={{ ...column(56), alignItems: 'center' }}>
              <Card id={id('prompt')} label="Input" color={NIGHT.violet} width={WIDTH}>
                <Title>review.prompt</Title>
                <PromptFile />
              </Card>

              <Hub id={id('hub')} width={WIDTH} />

              <Card id={id('runtimes')} label="Runtimes" color={NIGHT.violet} width={WIDTH}>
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

              <Card id={id('verify')} label="Checks" color={NIGHT.green} width={WIDTH}>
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

              <Card id={id('record')} label="Record" color={NIGHT.railEnd} width={WIDTH}>
                <Title>Session record</Title>
                <Chips>
                  <Chip>history</Chip>
                  <Chip>cost</Chip>
                  <Chip>changes</Chip>
                </Chips>
              </Card>
            </div>

            <Arrow from={id('prompt')} to={id('hub')} startAnchor="bottom" endAnchor="top" path="straight" color={NIGHT.rail} strokeWidth={3} headSize={4} dashness={false} />
            <Arrow from={id('hub')} to={id('runtimes')} startAnchor="bottom" endAnchor="top" path="straight" {...flow(NIGHT.violet)} />
            <Arrow from={id('runtimes')} to={id('verify')} startAnchor="bottom" endAnchor="top" path="straight" {...flow(NIGHT.green)} />
            <Arrow from={id('verify')} to={id('record')} startAnchor="bottom" endAnchor="top" path="straight" {...flow(NIGHT.railEnd)} />
          </>
        )}
      </Diagram>
    </Canvas>
  );
}
