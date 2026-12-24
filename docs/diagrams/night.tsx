// Night palette and building blocks shared by the how-it-works figures.
// Surfaces match docs/src/styles/landing.css (night theme); the rail is captain's
// accent swap (signal orange to warm signal), so the figure sits on the page without a seam.
import type { ComponentType, CSSProperties, ReactNode } from 'react';

export const NIGHT = {
  bg: '#0b1023',
  grid: 'rgba(148,163,184,0.07)',
  card: '#151b33',
  hub: '#1a1730',
  edge: '#2a3354',
  text: '#f8fafc',
  muted: '#94a3b8',
  subtle: '#7c8aa5',
  rail: '#c45125',
  railEnd: '#f2a477',
  violet: '#a78bfa',
  green: '#4ade80',
};

export const MONO = '"Fira Code", "JetBrains Mono", ui-monospace, monospace';
export const SANS = 'Inter, ui-sans-serif, system-ui, sans-serif';

export type Glyph = ComponentType<{ className?: string; style?: CSSProperties }>;

export const row = (gap: number): CSSProperties => ({ display: 'flex', alignItems: 'center', gap });
export const column = (gap: number): CSSProperties => ({ display: 'flex', flexDirection: 'column', gap });

export function Canvas({ width, children }: { width: number; children: ReactNode }) {
  return (
    <div
      style={{
        width,
        padding: '48px 40px',
        boxSizing: 'border-box',
        backgroundColor: NIGHT.bg,
        backgroundImage: `linear-gradient(${NIGHT.grid} 1px, transparent 1px), linear-gradient(90deg, ${NIGHT.grid} 1px, transparent 1px)`,
        backgroundSize: '28px 28px',
        fontFamily: SANS,
      }}
    >
      {children}
    </div>
  );
}

export function Card({ id, label, color, width, children }: { id: string; label: string; color: string; width: number; children: ReactNode }) {
  return (
    <div
      id={id}
      style={{ position: 'relative', width, boxSizing: 'border-box', padding: '24px 18px 18px', borderRadius: 12, border: `1px solid ${NIGHT.edge}`, backgroundColor: NIGHT.card }}
    >
      <span
        style={{
          position: 'absolute',
          top: -9,
          left: 12,
          padding: '0 6px',
          borderRadius: 4,
          backgroundColor: NIGHT.bg,
          color,
          fontFamily: MONO,
          fontSize: 11,
          fontWeight: 600,
          letterSpacing: '0.14em',
          textTransform: 'uppercase',
        }}
      >
        {label}
      </span>
      {children}
    </div>
  );
}

export function Title({ children }: { children: ReactNode }) {
  return <div style={{ marginBottom: 10, fontSize: 17, fontWeight: 600, color: NIGHT.text }}>{children}</div>;
}

export function Line({ children }: { children: ReactNode }) {
  return <div style={{ fontSize: 14, lineHeight: 1.45, color: NIGHT.muted }}>{children}</div>;
}

export function Chip({ children, color = NIGHT.text }: { children: ReactNode; color?: string }) {
  return (
    <span style={{ padding: '3px 9px', borderRadius: 999, border: `1px solid ${NIGHT.edge}`, fontFamily: MONO, fontSize: 12, color, whiteSpace: 'nowrap' }}>
      {children}
    </span>
  );
}

export function Chips({ children }: { children: ReactNode }) {
  return <div style={{ display: 'flex', flexWrap: 'wrap', gap: 6 }}>{children}</div>;
}

// Monochrome logos sit on a night-text tile; generic glyphs on a role-colour tile.
export function Tile({ icon: Icon, label, color }: { icon: Glyph; label: string; color: string }) {
  return (
    <div style={{ ...column(6), alignItems: 'center', minWidth: 56 }}>
      <span style={{ display: 'flex', alignItems: 'center', justifyContent: 'center', width: 42, height: 42, borderRadius: 9, backgroundColor: color, color: NIGHT.bg }}>
        <Icon style={{ width: 24, height: 24 }} />
      </span>
      <span style={{ fontFamily: MONO, fontSize: 11, letterSpacing: '0.04em', color: NIGHT.muted }}>{label}</span>
    </div>
  );
}

export function PromptFile() {
  const key = { color: NIGHT.text };
  const value = { color: NIGHT.railEnd };
  return (
    <pre style={{ margin: 0, padding: '10px 12px', borderRadius: 8, backgroundColor: NIGHT.bg, border: `1px solid ${NIGHT.edge}`, fontFamily: MONO, fontSize: 13, lineHeight: 1.6, color: NIGHT.subtle }}>
      <div>---</div>
      <div>
        <span style={key}>model:</span> <span style={value}>agent:sonnet</span>
      </div>
      <div>
        <span style={key}>permissions:</span> <span style={value}>read-only</span>
      </div>
      <div>
        <span style={key}>budget:</span> <span style={value}>10m</span>
      </div>
      <div>
        <span style={key}>input:</span> <span style={value}>target</span>
      </div>
      <div>---</div>
    </pre>
  );
}

// The captain symbol from gtm/products/captain/brand (warm signal on dark is an approved pair).
export function CaptainSymbol({ size }: { size: number }) {
  return (
    <svg viewBox="0 0 256 256" width={size} height={size} aria-hidden="true">
      <path fill={NIGHT.railEnd} d="M64 34 H156 L208 86 H116 Z M36 110 H200 L218 128 L200 146 H36 Z M116 170 H208 L156 222 H64 Z" />
    </svg>
  );
}

export function Hub({ id, width }: { id: string; width: number }) {
  return (
    <div
      id={id}
      style={{
        ...column(14),
        alignItems: 'center',
        width,
        boxSizing: 'border-box',
        padding: '24px 20px',
        borderRadius: 18,
        border: `2px solid ${NIGHT.rail}`,
        backgroundColor: NIGHT.hub,
        boxShadow: `0 0 56px ${NIGHT.rail}55`,
      }}
    >
      <CaptainSymbol size={56} />
      <div style={{ fontSize: 24, fontWeight: 700, color: NIGHT.text, letterSpacing: '-0.01em' }}>captain</div>
      <div style={{ ...row(6), fontFamily: MONO, fontSize: 13, color: NIGHT.text }}>
        <span>render</span>
        <span style={{ color: NIGHT.subtle }}>→</span>
        <span>run</span>
        <span style={{ color: NIGHT.subtle }}>→</span>
        <span>verify</span>
      </div>
      <div style={{ fontSize: 13, lineHeight: 1.45, color: NIGHT.muted, textAlign: 'center' }}>
        In a workflow prompt, a failed check feeds the next iteration, up to <span style={{ fontFamily: MONO, color: NIGHT.text }}>maxIterations</span>
      </div>
    </div>
  );
}

export const flow = (color: string, strokeWidth = 2) => ({ color, strokeWidth, headSize: 4, dashness: { strokeLen: 6, nonStrokeLen: 4 } });
