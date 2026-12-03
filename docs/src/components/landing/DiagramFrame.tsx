import { useCallback, useEffect, useRef, useState } from "react";

// From the flanksource-website skill (assets/DiagramFrame.tsx).
// facet renders a diagram at a fixed canvas width with its arrows baked in, so
// the page scales the whole iframe to the column rather than reflowing it.
//
// `src` is the already-resolved URL of a `facet html` render; `width` is the
// canvas width the diagram template declares.
//
// Local change: the frame also measures when its wrapper first gets a width,
// because the landing page keeps a narrow and a wide figure and hides one per
// breakpoint; a frame that loaded while hidden has no layout to measure yet.
// Frames load lazily, so the hidden one is not fetched until it is shown.
export default function DiagramFrame({ src, width, title }: { src: string; width: number; title: string }) {
  const wrapperRef = useRef<HTMLDivElement>(null);
  const frameRef = useRef<HTMLIFrameElement>(null);
  const [scale, setScale] = useState(1);
  const [height, setHeight] = useState(0);

  const measure = useCallback(() => {
    const document = frameRef.current?.contentDocument;
    if (document?.readyState !== "complete") return;
    const root = document.getElementById("facet-root");
    if (!document.body || !root) throw new Error(`diagram ${src} has no #facet-root; re-render it with facet html`);
    document.body.style.margin = "0";
    const measured = Math.ceil(root.getBoundingClientRect().height);
    if (measured > 0) setHeight(measured);
  }, [src]);

  useEffect(() => {
    const wrapper = wrapperRef.current;
    if (!wrapper) throw new Error(`diagram ${src} rendered without its wrapper`);
    const observer = new ResizeObserver(([entry]) => {
      if (!entry || entry.contentRect.width === 0) return;
      setScale(Math.min(1, entry.contentRect.width / width));
      measure();
    });
    observer.observe(wrapper);
    return () => observer.disconnect();
  }, [measure, src, width]);

  // A statically rendered page can finish loading the iframe before React
  // hydrates and attaches onLoad, so measure now if it is already complete.
  useEffect(() => {
    if (frameRef.current?.contentDocument?.body?.childElementCount) measure();
  }, [measure]);

  return (
    <div
      ref={wrapperRef}
      className="w-full overflow-hidden rounded-card border border-night-edge"
      style={{ height: height * scale || undefined }}
    >
      <iframe
        ref={frameRef}
        src={src}
        title={title}
        onLoad={measure}
        loading="lazy"
        scrolling="no"
        className="block border-0"
        style={{ width, height: height || 600, transform: `scale(${scale})`, transformOrigin: "0 0" }}
      />
    </div>
  );
}
