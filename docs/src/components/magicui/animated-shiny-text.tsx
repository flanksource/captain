// Ported from Magic UI (MIT): https://magicui.design/docs/components/animated-shiny-text
// CSS-only, so it renders without hydration; the shine stops under prefers-reduced-motion (landing.css).
import type { ComponentPropsWithoutRef, CSSProperties } from "react";
import { cn } from "./utils";

export interface AnimatedShinyTextProps extends ComponentPropsWithoutRef<"span"> {
  shimmerWidth?: number;
}

export function AnimatedShinyText({ children, className, shimmerWidth = 100, ...props }: AnimatedShinyTextProps) {
  return (
    <span
      style={{ "--shiny-width": `${shimmerWidth}px` } as CSSProperties}
      className={cn(
        "mx-auto max-w-md text-night-muted",
        "animate-shiny-text bg-size-[var(--shiny-width)_100%] bg-clip-text bg-position-[0_0] bg-no-repeat [transition:background-position_1s_cubic-bezier(.6,.6,0,1)_infinite]",
        "bg-linear-to-r from-transparent via-white/80 via-50% to-transparent",
        className,
      )}
      {...props}
    >
      {children}
    </span>
  );
}
