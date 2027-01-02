import { useEffect, useMemo, useState } from 'react';
import type { EChartsCoreOption } from 'echarts/core';
import { EChart, readCssVar } from '@/lib/echarts-core';
import type { ResourceSample } from '@/lib/stats-history';
import { cn } from '@/lib/utils';
import { formatBytes } from '../api';
import { isDark, usePreferences } from '../preferences';

function useChartTheme() {
  const theme = usePreferences((state) => state.theme);
  const [domDark, setDomDark] = useState(() =>
    typeof document !== 'undefined' ? document.documentElement.classList.contains('dark') : isDark(theme),
  );

  useEffect(() => {
    const root = document.documentElement;
    const sync = () => setDomDark(root.classList.contains('dark'));
    sync();
    const observer = new MutationObserver(sync);
    observer.observe(root, { attributes: true, attributeFilter: ['class'] });
    return () => observer.disconnect();
  }, [theme]);

  const dark = domDark;
  return useMemo(
    () => ({
      dark,
      chart1: readCssVar('--chart-1', dark ? '#ff6b47' : '#ff5a36'),
      chart2: readCssVar('--chart-2', dark ? '#38bdf8' : '#0ea5e9'),
      chart3: readCssVar('--chart-3', dark ? '#34d399' : '#10b981'),
      chart4: readCssVar('--chart-4', dark ? '#fbbf24' : '#f59e0b'),
      foreground: readCssVar('--foreground', dark ? '#f5f5f5' : '#171717'),
      mutedForeground: readCssVar('--muted-foreground', dark ? '#a3a3a3' : '#737373'),
      border: dark ? 'rgba(255,255,255,0.10)' : 'rgba(0,0,0,0.08)',
      popover: readCssVar('--popover', dark ? '#262626' : '#ffffff'),
      popoverBorder: dark ? 'rgba(255,255,255,0.12)' : 'rgba(0,0,0,0.10)',
    }),
    [dark],
  );
}

export function ResourceTrendChart({
  samples,
  showMemory,
  className,
}: {
  samples: ResourceSample[];
  showMemory: boolean;
  className?: string;
}) {
  const t = useChartTheme();

  const option = useMemo<EChartsCoreOption>(() => {
    const labels = samples.map((s) => s.label);
    const series: Record<string, unknown>[] = [
      {
        name: 'CPU',
        type: 'line',
        smooth: 0.35,
        showSymbol: samples.length <= 2,
        symbolSize: 5,
        data: samples.map((s) => s.cpu),
        lineStyle: { width: 2, color: t.chart1 },
        itemStyle: { color: t.chart1 },
        areaStyle: {
          color: {
            type: 'linear',
            x: 0,
            y: 0,
            x2: 0,
            y2: 1,
            colorStops: [
              { offset: 0, color: t.dark ? 'rgba(255,107,71,0.28)' : 'rgba(255,90,54,0.22)' },
              { offset: 1, color: 'rgba(255,90,54,0)' },
            ],
          },
        },
      },
    ];

    if (showMemory) {
      series.push({
        name: '内存',
        type: 'line',
        smooth: 0.35,
        showSymbol: samples.length <= 2,
        symbolSize: 5,
        data: samples.map((s) => s.mem),
        lineStyle: { width: 2, color: t.chart2 },
        itemStyle: { color: t.chart2 },
        areaStyle: {
          color: {
            type: 'linear',
            x: 0,
            y: 0,
            x2: 0,
            y2: 1,
            colorStops: [
              { offset: 0, color: t.dark ? 'rgba(56,189,248,0.24)' : 'rgba(14,165,233,0.18)' },
              { offset: 1, color: 'rgba(14,165,233,0)' },
            ],
          },
        },
      });
    }

    return {
      animationDuration: 300,
      animationDurationUpdate: 250,
      grid: { top: 10, right: 10, bottom: 22, left: 34 },
      tooltip: {
        trigger: 'axis',
        backgroundColor: t.popover,
        borderColor: t.popoverBorder,
        borderWidth: 1,
        textStyle: { color: t.foreground, fontSize: 12 },
        axisPointer: { lineStyle: { color: t.mutedForeground, opacity: 0.35 } },
        valueFormatter: (val: unknown) => (typeof val === 'number' ? `${val.toFixed(1)}%` : '—'),
      },
      xAxis: {
        type: 'category',
        boundaryGap: false,
        data: labels,
        axisLine: { lineStyle: { color: t.border } },
        axisTick: { show: false },
        axisLabel: {
          color: t.mutedForeground,
          fontSize: 10,
          hideOverlap: true,
          margin: 6,
        },
      },
      yAxis: {
        type: 'value',
        min: 0,
        max: (val: { max: number }) => Math.max(20, Math.min(100, Math.ceil(val.max / 10) * 10 + 10)),
        splitNumber: 3,
        splitLine: { lineStyle: { color: t.border, type: 'dashed' } },
        axisLabel: {
          color: t.mutedForeground,
          fontSize: 10,
          formatter: '{value}%',
        },
      },
      series,
    };
  }, [samples, showMemory, t]);

  return (
    <div className={cn('rounded-lg border p-2.5 sm:p-3', className)}>
      <div className="mb-1.5 flex items-center justify-between gap-2 text-xs">
        <span className="font-medium">资源趋势</span>
        <div className="flex items-center gap-3 text-[11px] text-muted-foreground">
          <span className="flex items-center gap-1">
            <span className="size-2 rounded-full bg-chart-1" aria-hidden="true" />
            CPU
          </span>
          {showMemory && (
            <span className="flex items-center gap-1">
              <span className="size-2 rounded-full bg-chart-2" aria-hidden="true" />
              内存
            </span>
          )}
          <span className="tabular-nums">
            {samples.length < 3 ? '采样中 · 10s/点' : `近 ${samples.length * 10}s`}
          </span>
        </div>
      </div>
      <EChart option={option} className="h-36 w-full" ariaLabel="CPU 与内存实时占用趋势折线图" />
    </div>
  );
}

export interface DonutSlice {
  name: string;
  value: number;
  bytes?: number;
  colorKey: 'chart-1' | 'chart-2' | 'chart-3' | 'chart-4';
}

const dotBgClass: Record<DonutSlice['colorKey'], string> = {
  'chart-1': 'bg-chart-1',
  'chart-2': 'bg-chart-2',
  'chart-3': 'bg-chart-3',
  'chart-4': 'bg-chart-4',
};

export function BreakdownDonutCard({
  title,
  centerValue,
  centerLabel,
  slices,
  className,
}: {
  title: string;
  centerValue: string;
  centerLabel: string;
  slices: DonutSlice[];
  className?: string;
}) {
  const t = useChartTheme();
  const total = slices.reduce((sum, s) => sum + s.value, 0);

  const option = useMemo<EChartsCoreOption>(() => {
    const colorMap: Record<DonutSlice['colorKey'], string> = {
      'chart-1': t.chart1,
      'chart-2': t.chart2,
      'chart-3': t.chart3,
      'chart-4': t.chart4,
    };

    const data =
      total > 0
        ? slices.map((s) => ({
            name: s.name,
            value: s.value,
            itemStyle: { color: colorMap[s.colorKey] },
          }))
        : [{ name: '暂无数据', value: 1, itemStyle: { color: t.border } }];

    return {
      animationDuration: 350,
      tooltip:
        total > 0
          ? {
              trigger: 'item',
              backgroundColor: t.popover,
              borderColor: t.popoverBorder,
              borderWidth: 1,
              textStyle: { color: t.foreground, fontSize: 12 },
              formatter: (params: { name: string; value: number; percent: number }) =>
                `${params.name}：${params.value}（${params.percent}%）`,
            }
          : { show: false },
      series: [
        {
          type: 'pie',
          radius: ['62%', '86%'],
          center: ['50%', '50%'],
          avoidLabelOverlap: false,
          label: { show: false },
          emphasis: { scale: total > 0, scaleSize: 4 },
          itemStyle: {
            borderColor: t.popover,
            borderWidth: total > 0 ? 2 : 0,
            borderRadius: total > 0 ? 4 : 0,
          },
          data,
        },
      ],
    };
  }, [slices, total, t]);

  return (
    <div className={cn('flex min-w-0 flex-col rounded-lg border p-2.5 sm:p-3', className)}>
      <div className="mb-1 text-xs font-medium">{title}</div>
      <div className="flex flex-1 flex-wrap items-center justify-center gap-x-2 gap-y-1">
        <div className="relative size-24 shrink-0">
          <EChart option={option} className="size-full" ariaLabel={title} />
          <div className="pointer-events-none absolute inset-0 flex flex-col items-center justify-center text-center leading-tight">
            <span className={cn('font-mono font-semibold tabular-nums', centerValue.length > 6 ? 'text-[10px]' : 'text-sm')}>
              {centerValue}
            </span>
            <span className="text-[10px] text-muted-foreground">{centerLabel}</span>
          </div>
        </div>
        <div className="flex min-w-0 grow basis-[7.5rem] flex-col gap-1.5 text-xs">
          {slices.map((s) => {
            const pct = total > 0 ? Math.round((s.value / total) * 100) : 0;
            return (
              <div key={s.name}>
                <div className="flex flex-wrap items-center justify-between gap-x-1.5">
                  <span className="flex items-center gap-1.5 text-muted-foreground">
                    <span className={cn('size-2 shrink-0 rounded-full', dotBgClass[s.colorKey])} aria-hidden="true" />
                    {s.name}
                  </span>
                  <span className="ml-auto font-mono text-[11px] tabular-nums">
                    {s.value}
                    {total > 0 && <span className="ml-1 text-muted-foreground">{pct}%</span>}
                  </span>
                </div>
                {s.bytes != null && (
                  <div className="text-right text-[11px] text-muted-foreground tabular-nums">{formatBytes(s.bytes)}</div>
                )}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
