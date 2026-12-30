import { create } from 'zustand';

export interface ResourceSample {
  ts: number;
  label: string;
  cpu: number;
  mem: number | null;
}

const MAX_SAMPLES = 36;

interface StatsHistoryState {
  samples: ResourceSample[];
  record: (cpu: number, mem: number | null, ts?: number) => void;
}

function formatClock(ts: number): string {
  const d = new Date(ts);
  return `${String(d.getHours()).padStart(2, '0')}:${String(d.getMinutes()).padStart(2, '0')}:${String(d.getSeconds()).padStart(2, '0')}`;
}

export const useStatsHistory = create<StatsHistoryState>()((set) => ({
  samples: [],
  record(cpu, mem, ts = Date.now()) {
    set((state) => {
      const last = state.samples[state.samples.length - 1];
      // Avoid duplicating the exact same poll response on re-mounts.
      if (last && ts - last.ts < 5_000) return state;
      const next: ResourceSample[] = [
        ...state.samples,
        {
          ts,
          label: formatClock(ts),
          cpu: Number(Math.max(0, Math.min(100, cpu)).toFixed(1)),
          mem: mem === null ? null : Number(Math.max(0, Math.min(100, mem)).toFixed(1)),
        },
      ];
      return {
        samples: next.length > MAX_SAMPLES ? next.slice(next.length - MAX_SAMPLES) : next,
      };
    });
  },
}));
