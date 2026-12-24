// Ported from Magic UI (MIT): https://magicui.design/docs/components/animated-grid-pattern
// The static grid renders on the server; the fading squares are added after hydration
// and only when the visitor has not asked for reduced motion (MotionConfig does not
// stop opacity animations).
import { useCallback, useEffect, useId, useRef, useState, type ComponentPropsWithoutRef } from "react";
import { motion } from "motion/react";
import { useAllowMotion } from "./use-allow-motion";
import { cn } from "./utils";

export interface AnimatedGridPatternProps extends ComponentPropsWithoutRef<"svg"> {
  width?: number;
  height?: number;
  x?: number;
  y?: number;
  strokeDasharray?: number;
  numSquares?: number;
  maxOpacity?: number;
  duration?: number;
  repeatDelay?: number;
}

type Square = { id: number; pos: [number, number]; iteration: number };

export function AnimatedGridPattern({
  width = 40,
  height = 40,
  x = -1,
  y = -1,
  strokeDasharray = 0,
  numSquares = 36,
  className,
  maxOpacity = 0.18,
  duration = 3,
  repeatDelay = 0.5,
  ...props
}: AnimatedGridPatternProps) {
  const id = useId();
  const allowMotion = useAllowMotion();
  const containerRef = useRef<SVGSVGElement | null>(null);
  const [dimensions, setDimensions] = useState({ width: 0, height: 0 });
  const [squares, setSquares] = useState<Square[]>([]);

  const getPos = useCallback(
    (): [number, number] => [
      Math.floor((Math.random() * dimensions.width) / width),
      Math.floor((Math.random() * dimensions.height) / height),
    ],
    [dimensions.height, dimensions.width, height, width],
  );

  const updateSquarePosition = useCallback(
    (squareId: number) => {
      setSquares((current) => {
        const square = current[squareId];
        if (!square) throw new Error(`animated grid square ${squareId} does not exist`);
        const next = current.slice();
        next[squareId] = { ...square, pos: getPos(), iteration: square.iteration + 1 };
        return next;
      });
    },
    [getPos],
  );

  useEffect(() => {
    if (!allowMotion || !dimensions.width || !dimensions.height) {
      setSquares([]);
      return;
    }
    setSquares(Array.from({ length: numSquares }, (_, i) => ({ id: i, pos: getPos(), iteration: 0 })));
  }, [allowMotion, dimensions.width, dimensions.height, getPos, numSquares]);

  useEffect(() => {
    const element = containerRef.current;
    if (!element) throw new Error("animated grid pattern rendered without its svg element");
    const observer = new ResizeObserver(([entry]) => {
      if (!entry) return;
      const { width: nextWidth, height: nextHeight } = entry.contentRect;
      setDimensions((current) =>
        current.width === nextWidth && current.height === nextHeight ? current : { width: nextWidth, height: nextHeight },
      );
    });
    observer.observe(element);
    return () => observer.disconnect();
  }, []);

  return (
    <svg
      ref={containerRef}
      aria-hidden="true"
      className={cn("pointer-events-none absolute inset-0 h-full w-full fill-night-edge/30 stroke-night-edge/60", className)}
      {...props}
    >
      <defs>
        <pattern id={id} width={width} height={height} patternUnits="userSpaceOnUse" x={x} y={y}>
          <path d={`M.5 ${height}V.5H${width}`} fill="none" strokeDasharray={strokeDasharray} />
        </pattern>
      </defs>
      <rect width="100%" height="100%" fill={`url(#${id})`} />
      <svg x={x} y={y} className="overflow-visible">
        {squares.map(({ pos: [squareX, squareY], id: squareId, iteration }, index) => (
          <motion.rect
            initial={{ opacity: 0 }}
            animate={{ opacity: maxOpacity }}
            transition={{ duration, repeat: 1, delay: index * 0.1, repeatType: "reverse", repeatDelay }}
            onAnimationComplete={() => updateSquarePosition(squareId)}
            key={`${squareId}-${iteration}`}
            width={width - 1}
            height={height - 1}
            x={squareX * width + 1}
            y={squareY * height + 1}
            fill="currentColor"
            strokeWidth="0"
          />
        ))}
      </svg>
    </svg>
  );
}
