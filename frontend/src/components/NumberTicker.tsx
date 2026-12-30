import { useEffect, useRef, useState } from 'react';

/** Lightweight animated integer counter inspired by Magic UI NumberTicker (zero extra bundle). */
export function NumberTicker({ value, className }: { value: number; className?: string }) {
  const safeValue = Number.isFinite(value) ? Math.round(value) : 0;
  const [display, setDisplay] = useState(safeValue);
  const prevRef = useRef(safeValue);

  useEffect(() => {
    const from = prevRef.current;
    const to = safeValue;
    prevRef.current = to;
    if (from === to) {
      setDisplay(to);
      return;
    }
    if (typeof window !== 'undefined' && window.matchMedia('(prefers-reduced-motion: reduce)').matches) {
      setDisplay(to);
      return;
    }
    const duration = 420;
    const start = performance.now();
    let raf = 0;
    const tick = (now: number) => {
      const t = Math.min(1, (now - start) / duration);
      const eased = 1 - (1 - t) ** 3;
      setDisplay(Math.round(from + (to - from) * eased));
      if (t < 1) {
        raf = requestAnimationFrame(tick);
      }
    };
    raf = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(raf);
  }, [safeValue]);

  return <span className={className}>{display}</span>;
}
