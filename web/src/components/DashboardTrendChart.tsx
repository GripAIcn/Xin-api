import { useEffect, useId, useRef, useState, type PointerEvent } from 'react'

export interface TrendDatum {
  label: string
  value: number
  title: string
}

interface DashboardTrendChartProps {
  data: TrendDatum[]
  color: string
  formatValue: (value: number) => string
  ariaLabel: string
  integerTicks?: boolean
}

const HEIGHT = 232
const TOP = 12
const BASELINE = HEIGHT - 30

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

export default function DashboardTrendChart({
  data,
  color,
  formatValue,
  ariaLabel,
  integerTicks = false,
}: DashboardTrendChartProps) {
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

  const last = data.length - 1
  const index = Math.min(selected, last)
  const current = data[index]
  if (!current) {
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

  const ticks = axisTicks(
    data.reduce((max, point) => Math.max(max, point.value), 0),
    integerTicks,
  )
  const maximum = ticks[ticks.length - 1]!
  const left = Math.max(28, ...ticks.map((v) => formatValue(v).length * 7.5 + 10))
  const plotWidth = Math.max(1, width - left - 8)
  const x = (i: number) => left + plotWidth * (last ? i / last : 0.5)
  const y = (v: number) => BASELINE - (v / maximum) * (BASELINE - TOP)
  const tickSpacing = Math.max(68, ...data.map((point) => point.label.length * 7.5 + 24))
  const intervals = Math.max(1, Math.min(11, Math.floor(plotWidth / tickSpacing)))
  const stride = Math.max(1, Math.ceil(last / intervals))
  const tickIndices = data.flatMap((_, i) =>
    i === 0 || i === last || (i % stride === 0 && last - i >= stride) ? [i] : [],
  )
  const line = data.map((point, i) => `${i ? 'L' : 'M'}${x(i)},${y(point.value)}`).join(' ')
  const inspecting = pointed || focused

  function selectPoint(event: PointerEvent<SVGSVGElement>) {
    const offset = event.clientX - event.currentTarget.getBoundingClientRect().left
    setSelected(Math.max(0, Math.min(last, Math.round(((offset - left) / plotWidth) * last))))
    setPointed(true)
  }

  return (
    <div
      ref={container}
      className="relative w-full min-w-0 rounded-md focus-within:ring-2 focus-within:ring-ring"
    >
      <svg
        role="img"
        aria-label={last ? ariaLabel : `${ariaLabel}，${current.title}`}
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
        <defs>
          <linearGradient id={gradient} x1="0" x2="0" y1="0" y2="1">
            <stop offset="0%" stopColor={color} stopOpacity={0.23} />
            <stop offset="100%" stopColor={color} stopOpacity={0.025} />
          </linearGradient>
        </defs>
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
        {last > 0 && (
          <>
            <path
              d={`${line} L${x(last)},${BASELINE} L${x(0)},${BASELINE} Z`}
              fill={`url(#${gradient})`}
            />
            <path
              d={line}
              fill="none"
              stroke={color}
              strokeWidth={2.5}
              strokeLinejoin="round"
              strokeLinecap="round"
            />
          </>
        )}
        {tickIndices.map((i) => {
          const anchor = last && i === 0 ? 'start' : last && i === last ? 'end' : 'middle'
          return (
            <text key={i} x={x(i)} y={HEIGHT - 6} textAnchor={anchor}>
              {data[i]?.label}
            </text>
          )
        })}
        {inspecting && (
          <line
            x1={x(index)}
            x2={x(index)}
            y1={TOP}
            y2={BASELINE}
            stroke={color}
            strokeOpacity={0.55}
            strokeDasharray="3 3"
          />
        )}
        {(inspecting || last === 0) && (
          <circle
            cx={x(index)}
            cy={y(current.value)}
            r={4.5}
            fill={color}
            stroke="var(--color-card)"
            strokeWidth={2}
          />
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
          aria-valuetext={current.title}
          onFocus={() => setFocused(true)}
          onBlur={() => setFocused(false)}
          onChange={(event) => setSelected(event.currentTarget.valueAsNumber)}
        />
      )}
      {(inspecting || last === 0) && (
        <div
          aria-hidden
          className="pointer-events-none absolute top-1 max-w-[90%] rounded-md border bg-popover px-2.5 py-1.5 text-xs tabular-nums text-popover-foreground shadow-sm"
          style={x(index) < width / 2 ? { right: 8 } : { left }}
        >
          {current.title}
        </div>
      )}
    </div>
  )
}
