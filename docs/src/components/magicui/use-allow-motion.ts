import { useEffect, useState } from "react";

const QUERY = "(prefers-reduced-motion: no-preference)";

// False on the server and on the first client render, so hydration matches the
// static markup; true after mount only when the visitor has not asked for less
// motion. Follows the preference live if it changes.
export function useAllowMotion() {
  const [allowed, setAllowed] = useState(false);
  useEffect(() => {
    const query = window.matchMedia(QUERY);
    const update = () => setAllowed(query.matches);
    update();
    query.addEventListener("change", update);
    return () => query.removeEventListener("change", update);
  }, []);
  return allowed;
}
