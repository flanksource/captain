import { useEffect, useState, type ReactNode } from "react";

/** Narrower than this, a run's transcript and approval buttons get cramped. */
const COLUMN_PX = 860;

/** Whether `count` runs fit side by side; follows the window as it is resized. */
export function useSideBySide(count: number) {
  const query = `(min-width: ${count * COLUMN_PX}px)`;
  const [fits, setFits] = useState(() => window.matchMedia(query).matches);
  useEffect(() => {
    const media = window.matchMedia(query);
    const update = () => setFits(media.matches);
    update();
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, [query]);
  return count > 1 && fits;
}

/** The runs of a comparison as columns, in the order they were chosen. */
export function CompareColumns({ ids, children }: { ids: string[]; children: (id: string, index: number) => ReactNode }) {
  return (
    <div className="mx-auto flex h-dvh divide-x divide-border" style={{ maxWidth: `${ids.length * 69}rem` }}>
      {ids.map((id, index) => (
        <section key={id} aria-label={`Run ${index + 1} of ${ids.length}`} className="min-w-0 flex-1">
          {children(id, index)}
        </section>
      ))}
    </div>
  );
}
