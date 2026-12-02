import { useEffect, useId, useRef, useState, type PointerEvent } from 'react'

export interface TrendDatum {
  label: string
  value: number
  title: string
}

export interface TrendSeries {
  label: string
  color: string
  values: readonly (number | null)[]
}

type DashboardTrendChartProps = {
  formatValue: (value: number) => string
  ariaLabel: string
  integerTicks?: boolean
} & (
  | { data: TrendDatum[]; color: string }
  | {
      labels: readonly string[]
      series: readonly TrendSeries[]
      kind?: 'line' | 'stacked-bar'
      formatPointValue?: (value: number) => string
      maxValue?: number
    }
)

const HEIGHT = 232
const TOP = 12
const BASELINE = HEIGHT - 30

type Scale = (value: number) => number

function SeriesLine({
  series,
  x,
  y,
  last,
  selected,
  areaFill,
}: {
  series: TrendSeries
  x: Scale
  y: Scale
  last: number
  selected: number | null
  areaFill?: string
}) {
  const { color, values } = series
  const segments: string[] = []
  const isolated: number[] = []
  for (let i = 0; i <= last; i++) {
    const value = values[i]
    if (value == null) continue
    const startsLine = values[i - 1] == null
    segments.push(`${startsLine ? 'M' : 'L'}${x(i)},${y(value)}`)
    if (startsLine && (i === last || values[i + 1] == null)) isolated.push(i)
  }
  const path = segments.join(' ')
  const active = selected === null ? null : values[selected]
  return (
    <g>
      {areaFill && last > 0 && (
        <path d={`${path} L${x(last)},${BASELINE} L${x(0)},${BASELINE} Z`} fill={areaFill} />
      )}
      <path
        d={path}
        fill="none"
        stroke={color}
        strokeWidth={2.5}
        strokeLinejoin="round"
        strokeLinecap="round"
      />
      {isolated.map((i) => (
        <circle key={i} cx={x(i)} cy={y(values[i]!)} r={3.5} fill={color} />
      ))}
      {active != null && selected !== null && (
        <circle
          cx={x(selected)}
          cy={y(active)}
          r={4.5}
          fill={color}
          stroke="var(--color-card)"
          strokeWidth={2}
        />
      )}
    </g>
  )
}

function StackedBars({
  series,
  count,
  width,
  x,
  y,
}: {
  series: readonly TrendSeries[]
  count: number
  width: number
  x: Scale
  y: Scale
}) {
  return Array.from({ length: count }, (_, i) => {
    let total = 0
    return (
      <g key={i}>
        {series.map(({ label, color, values }) => {
          const value = values[i]
          if (value == null || value <= 0) return null
          const bottom = y(total)
          total += value
          const top = y(total)
          return (
            <rect
              key={label}
              x={x(i) - width / 2}
              y={top}
              width={width}
              height={bottom - top}
              fill={color}
            />
          )
        })}
      </g>
    )
  })
}

function axisTicks(peak: number, integerTicks: boolean) {
  if (peak === 0) return [0, 1]
  const target = Math.max(peak / 4, integerTicks ? 1 : Number.MIN_VALUE)
  const magnitude = 10 ** Math.floor(Math.log10(target))
  const step =
    [1, 2, 2.5, 5, 10]
      .map((factor) => factor * magnitude)
      .find((n) => n >= target && (!integerTicks || Number.isInteger(n))) ?? target
  const intervals = Math.ceil(peak / step)
  return Array.from({ length: intervals + 1 }, (_, i) => Number((i * step).toPrecision(12)))
}

export default function DashboardTrendChart(props: DashboardTrendChartProps) {
  const { formatValue, ariaLabel, integerTicks = false } = props
  const container = useRef<HTMLDivElement>(null)
  const gradient = useId()
  const [width, setWidth] = useState(320)
  const [selected, setSelected] = useState(0)
  const [pointed, setPointed] = useState(false)
  const [focused, setFocused] = useState(false)

  useEffect(() => {
    const node = container.current
    if (!node) return
    const measure = () => setWidth(Math.max(1, node.clientWidth))
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(node)
    return () => observer.disconnect()
  }, [])

  const labels = 'labels' in props ? props.labels : props.data.map((point) => point.label)
  const series =
    'series' in props
      ? props.series
      : [{ label: ariaLabel, color: props.color, values: props.data.map((point) => point.value) }]
  const last = labels.length - 1
  const index = Math.min(selected, last)
  const stacked = 'kind' in props && props.kind === 'stacked-bar'
  const extents = labels.map((_, i) => {
    const available = series.map(({ values }) => values[i]).filter((value) => value != null)
    if (!available.length) return null
    return stacked
      ? available.reduce((sum, value) => sum + Math.max(0, value), 0)
      : Math.max(0, ...available)
  })
  if (!extents.some((extent) => extent != null)) {
    return (
      <div
        ref={container}
        className="grid w-full place-items-center text-sm text-muted-foreground"
        style={{ height: HEIGHT }}
      >
        暂无数据
      </div>
    )
  }

  const peak = Math.max(...extents.map((value) => value ?? 0))
  const ceiling = 'series' in props ? props.maxValue : undefined
  const ticks =
    ceiling !== undefined && ceiling > 0 && ceiling >= peak
      ? [0, 0.25, 0.5, 0.75, 1].map((ratio) => ratio * ceiling)
      : axisTicks(peak, integerTicks)
  const maximum = ticks[ticks.length - 1]!
  const left = Math.max(28, ...ticks.map((v) => formatValue(v).length * 7.5 + 10))
  const plotWidth = Math.max(1, width - left - 8)
  const bandWidth = plotWidth / labels.length
  const x = (i: number) =>
    stacked ? left + (i + 0.5) * bandWidth : left + plotWidth * (last ? i / last : 0.5)
  const y = (v: number) => BASELINE - (v / maximum) * (BASELINE - TOP)
  const tickSpacing = Math.max(68, ...labels.map((label) => label.length * 7.5 + 24))
  const intervals = Math.max(1, Math.min(11, Math.floor(plotWidth / tickSpacing)))
  const stride = Math.max(1, Math.ceil(last / intervals))
  const tickIndices = labels.flatMap((_, i) =>
    i === 0 || i === last || (i % stride === 0 && last - i >= stride) ? [i] : [],
  )
  const formatPointValue = 'series' in props ? (props.formatPointValue ?? formatValue) : formatValue
  const readings = series.map(({ label, color, values }) => {
    const current = values[index]
    return { label, color, text: current == null ? '暂无数据' : formatPointValue(current) }
  })
  const total = extents[index]
  const totalLabel =
    total != null && series.some(({ values }) => values[index] == null) ? '合计（已知项）' : '合计'
  const totalText = total == null ? '暂无数据' : formatPointValue(total)
  const currentTitle =
    'data' in props
      ? props.data[index]!.title
      : [
          labels[index],
          ...readings.map(({ label, text }) => `${label} ${text}`),
          ...(stacked ? [`${totalLabel} ${totalText}`] : []),
        ].join(' · ')
  const inspecting = pointed || focused

  function selectPoint(event: PointerEvent<SVGSVGElement>) {
    const offset = event.clientX - event.currentTarget.getBoundingClientRect().left
    const nearest = stacked
      ? Math.floor((offset - left) / bandWidth)
      : Math.round(((offset - left) / plotWidth) * last)
    setSelected(Math.max(0, Math.min(last, nearest)))
    setPointed(true)
  }

  return (
    <div
      ref={container}
      className="relative w-full min-w-0 rounded-md focus-within:ring-2 focus-within:ring-ring"
    >
      <svg
        role="img"
        aria-label={last ? ariaLabel : `${ariaLabel}，${currentTitle}`}
        className="block w-full touch-pan-y text-muted-foreground"
        height={HEIGHT}
        fill="currentColor"
        fontSize={12}
        onPointerDown={selectPoint}
        onPointerMove={selectPoint}
        onPointerLeave={(event) => {
          if (event.pointerType === 'mouse') setPointed(false)
        }}
        onPointerCancel={() => setPointed(false)}
      >
        {'data' in props && (
          <defs>
            <linearGradient id={gradient} x1="0" x2="0" y1="0" y2="1">
              <stop offset="0%" stopColor={props.color} stopOpacity={0.23} />
              <stop offset="100%" stopColor={props.color} stopOpacity={0.025} />
            </linearGradient>
          </defs>
        )}
        {ticks.map((v) => (
          <g key={v}>
            <line
              x1={left}
              x2={left + plotWidth}
              y1={y(v)}
              y2={y(v)}
              stroke="var(--color-border)"
              strokeDasharray={v ? '3 4' : undefined}
            />
            <text x={left - 9} y={y(v)} textAnchor="end" dominantBaseline="middle">
              {formatValue(v)}
            </text>
          </g>
        ))}
        {tickIndices.map((i) => {
          const halfLabelWidth = labels[i]!.length * 3.75
          const anchor =
            x(i) - halfLabelWidth < left
              ? 'start'
              : x(i) + halfLabelWidth > left + plotWidth
                ? 'end'
                : 'middle'
          return (
            <text key={i} x={x(i)} y={HEIGHT - 6} textAnchor={anchor}>
              {labels[i]}
            </text>
          )
        })}
        {inspecting && (
          <line
            x1={x(index)}
            x2={x(index)}
            y1={TOP}
            y2={BASELINE}
            stroke="currentColor"
            strokeOpacity={0.55}
            strokeDasharray="3 3"
          />
        )}
        {stacked ? (
          <StackedBars
            series={series}
            count={labels.length}
            width={Math.min(48, bandWidth * 0.72)}
            x={x}
            y={y}
          />
        ) : (
          series.map((item) => (
            <SeriesLine
              key={item.label}
              series={item}
              x={x}
              y={y}
              last={last}
              selected={inspecting ? index : null}
              areaFill={'data' in props ? `url(#${gradient})` : undefined}
            />
          ))
        )}
      </svg>
      {last > 0 && (
        <input
          className="sr-only"
          type="range"
          min={0}
          max={last}
          step={1}
          value={index}
          aria-label={`${ariaLabel}时间点`}
          aria-valuetext={currentTitle}
          onFocus={() => setFocused(true)}
          onBlur={() => setFocused(false)}
          onChange={(event) => setSelected(event.currentTarget.valueAsNumber)}
        />
      )}
      {(inspecting || last === 0) && (
        <div
          aria-hidden
          className="pointer-events-none absolute top-1 max-w-[calc(100%_-_1rem)] rounded-md border bg-popover px-2.5 py-1.5 text-xs tabular-nums text-popover-foreground shadow-sm [overflow-wrap:anywhere]"
          style={x(index) < width / 2 ? { right: 8 } : { left: 8 }}
        >
          {'series' in props ? (
            <>
              <p className="mb-1 font-medium">{labels[index]}</p>
              {readings.map(({ label, color, text }) => (
                <div key={label} className="flex items-center justify-between gap-3 py-0.5">
                  <span className="flex items-center gap-1.5 text-muted-foreground">
                    <span
                      className="size-2 shrink-0 rounded-full"
                      style={{ backgroundColor: color }}
                    />
                    {label}
                  </span>
                  <span>{text}</span>
                </div>
              ))}
              {stacked && (
                <div className="mt-1 flex justify-between gap-3 border-t pt-1 font-medium">
                  <span>{totalLabel}</span>
                  <span>{totalText}</span>
                </div>
              )}
            </>
          ) : (
            currentTitle
          )}
        </div>
      )}
    </div>
  )
}
