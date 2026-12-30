import { useId } from 'react';
import * as m from 'motion/react-m';
import { cn } from '@/lib/utils';

/** Smooth sun/moon morph icon powered by Motion (respects prefers-reduced-motion via global CSS). */
export function ThemeToggleIcon({ dark, className }: { dark: boolean; className?: string }) {
  const maskId = `theme-moon-mask-${useId().replace(/:/g, '')}`;
  const rays = [
    [12, 1.5, 12, 3.5],
    [12, 20.5, 12, 22.5],
    [4.22, 4.22, 5.64, 5.64],
    [18.36, 18.36, 19.78, 19.78],
    [1.5, 12, 3.5, 12],
    [20.5, 12, 22.5, 12],
    [4.22, 19.78, 5.64, 18.36],
    [18.36, 5.64, 19.78, 4.22],
  ] as const;

  return (
    <m.svg
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      className={cn('size-4', className)}
      initial={false}
      animate={{ rotate: dark ? 40 : 90 }}
      transition={{ type: 'spring', stiffness: 320, damping: 24 }}
    >
      <mask id={maskId}>
        <rect x="0" y="0" width="24" height="24" fill="white" />
        <m.circle
          cx={12}
          cy={12}
          r={9}
          fill="black"
          initial={false}
          animate={{ cx: dark ? 15 : 26, cy: dark ? 7.5 : 0 }}
          transition={{ type: 'spring', stiffness: 280, damping: 24 }}
        />
      </mask>
      <m.circle
        cx="12"
        cy="12"
        fill="currentColor"
        stroke="none"
        mask={`url(#${maskId})`}
        initial={false}
        animate={{ r: dark ? 8.5 : 5 }}
        transition={{ type: 'spring', stiffness: 280, damping: 24 }}
      />
      <m.g
        initial={false}
        animate={{ opacity: dark ? 0 : 1, scale: dark ? 0.4 : 1 }}
        style={{ transformOrigin: '12px 12px' }}
        transition={{ duration: 0.2, ease: 'easeOut' }}
      >
        {rays.map(([x1, y1, x2, y2], idx) => (
          <line key={idx} x1={x1} y1={y1} x2={x2} y2={y2} />
        ))}
      </m.g>
    </m.svg>
  );
}
